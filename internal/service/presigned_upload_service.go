package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/infra"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/model/entity"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/model/res"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/log"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/repo"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/util/file"
	"github.com/aws/smithy-go"
)

func isNoSuchUploadErr(err error) bool {
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		return apiErr.ErrorCode() == "NoSuchUpload"
	}
	return false
}

func isConditionalCheckFailedErr(err error) bool {
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		return apiErr.ErrorCode() == "ConditionalCheckFailedException"
	}
	return false
}

// Errors caused by the request whose code for the client stays 4600 (they are not *xerror.Error); the controller
// logs them at DEBUG (IsPresignedClientError).
var (
	errFileAlreadyExists = errors.New("file already exists, use /check endpoint")
	errPartsMissing      = errors.New("not all parts uploaded")
)

// IsPresignedClientError reports whether err, returned by Check / Init / Complete, was caused by the request: a refusal
// with a 47xx code, a file the requester already completed, an upload with missing parts, or a client that went away.
// Everything else (DynamoDB / S3 failures, unexpected states) is a server-side failure.
func IsPresignedClientError(err error) bool {
	var xe *xerror.Error
	if errors.As(err, &xe) {
		return xe.Code >= 4700 && xe.Code < 4800
	}
	return errors.Is(err, errFileAlreadyExists) || errors.Is(err, errPartsMissing) || errors.Is(err, context.Canceled)
}

type PresignedUploadService struct {
	s3Client *infra.PresignedS3Client
	repo     *repo.FileMetadataRepo
	cfg      config.Env
}

func NewPresignedUploadService(s3Client *infra.PresignedS3Client, repo *repo.FileMetadataRepo, cfg config.Env) *PresignedUploadService {
	return &PresignedUploadService{
		s3Client: s3Client,
		repo:     repo,
		cfg:      cfg,
	}
}

// sharedPathFor reports whether the completed shared registration meta, which is not the requester's own, is handed to
// the requester (deduplication across uploaders). Only with CrossUserDedup; with CheckOwnerOnly as well, only a record
// without an uploader (uploaded before the uploader was recorded) is still handed out.
func (s *PresignedUploadService) sharedPathFor(meta *entity.FileMetadata) bool {
	pCfg := s.cfg.PresignedUpload
	if !pCfg.CrossUserDedup {
		return false
	}
	return !pCfg.CheckOwnerOnly || meta.UploaderPubkey == ""
}

// mayContinue reports whether requester is the uploader a registration is bound to: only that uploader may resume
// (get part URLs for) or complete it. A registration without an uploader belongs to nobody.
func (s *PresignedUploadService) mayContinue(meta *entity.FileMetadata, requester string) bool {
	requester = normalizeUploader(requester)
	return meta.UploaderPubkey != "" && requester != "" && strings.EqualFold(requester, meta.UploaderPubkey)
}

// normalizeUploader is the form an uploader (the Pubkey header the gateway verified) is stored and compared in.
func normalizeUploader(uploader string) string {
	return strings.ToLower(strings.TrimSpace(uploader))
}

// Registrations.
//
// Every registration (DynamoDB record) is bound to the uploader that created it: only that uploader can see, resume
// and complete it, and nobody can take it over.
//
// The private registration of an uploader is the record privateRecordID, stored at privateS3Key. By default
// (CrossUserDedup off) every new upload goes to the uploader's private registration, so uploads are deduplicated per
// uploader only and nobody ever receives another uploader's bytes.
//
// The shared registration of a file_id is the record keyed by the file_id itself, stored at files/<file_id><ext>.
// New ones are created only with CrossUserDedup: the first uploader of a file_id creates it, and once it is completed
// its path is returned to everyone else who checks the file_id. Another uploader whose file_id has a shared
// registration (unfinished or completed) that it does not get from /check uploads into its private registration
// instead; it is never refused. A shared registration of the requester itself (also one created before
// CrossUserDedup was turned off) stays the requester's own.
//
// The requester's own registration always comes first: /check, /init and /complete use it before looking at
// anybody else's.

// fileIDPattern is the form of every file_id the Mosavi clients send: the 64 lower-case hex characters of a SHA-256
// digest (the plain file's hash, or the id derived from it for an encrypted file), optionally followed by "_thumb"
// for the thumbnail uploaded with a photo or video.
var fileIDPattern = regexp.MustCompile(`^[0-9a-f]{64}(_thumb)?$`)

// invalidFileID reports file ids that are not of the client form fileIDPattern (refused with 4700). This also keeps
// "#" and "/" out of file ids, so a file_id never addresses a private registration or another key layout.
func invalidFileID(fileID string) bool {
	return !fileIDPattern.MatchString(fileID)
}

// uploaderTag is a fixed-length, non-reversible label of an uploader for record ids and object keys.
func uploaderTag(uploader string) string {
	sum := sha256.Sum256([]byte(normalizeUploader(uploader)))
	return hex.EncodeToString(sum[:16])
}

func privateRecordID(fileID, uploader string) string {
	return fileID + "#" + uploaderTag(uploader)
}

func sharedS3Key(fileID, fileName string) string {
	return "files/" + fileID + strings.ToLower(filepath.Ext(fileName))
}

func privateS3Key(fileID, fileName, uploader string) string {
	return "files/" + uploaderTag(uploader) + "/" + fileID + strings.ToLower(filepath.Ext(fileName))
}

// ownRegistration returns the requester's own registration of fileID: the shared registration shared (already read)
// when it is bound to the requester, otherwise the requester's private registration; nil when it has neither.
func (s *PresignedUploadService) ownRegistration(ctx context.Context, fileID string, shared *entity.FileMetadata, requester string) (*entity.FileMetadata, error) {
	if shared != nil && s.mayContinue(shared, requester) {
		return shared, nil
	}
	if normalizeUploader(requester) == "" {
		return nil, nil
	}
	meta, err := s.repo.GetByFileID(ctx, privateRecordID(fileID, requester))
	if err != nil {
		return nil, err
	}
	if meta == nil || !s.mayContinue(meta, requester) {
		return nil, nil
	}
	return meta, nil
}

func (s *PresignedUploadService) Check(ctx context.Context, fileID, requester string) (*res.PresignedCheckResponse, error) {
	// Failures are returned with the failed step and logged once by the controller.
	if invalidFileID(fileID) {
		log.Debugf("[PresignedUploadService.Check] file_id is not of the client form, refusing: fileID=%s", log.FileID(fileID))
		return nil, xerror.PresignedBadRequest
	}

	log.Debugf("[PresignedUploadService.Check] querying DynamoDB: fileID=%s", log.FileID(fileID))
	shared, err := s.repo.GetByFileID(ctx, fileID)
	if err != nil {
		return nil, fmt.Errorf("get the shared registration: %w", err)
	}

	// The requester's own file first
	own, err := s.ownRegistration(ctx, fileID, shared, requester)
	if err != nil {
		return nil, fmt.Errorf("get the private registration: %w", err)
	}
	if own != nil && own.Status == entity.StatusCompleted {
		log.Debugf("[PresignedUploadService.Check] found own file: fileID=%s, s3Key=%s", log.FileID(fileID), log.RedactKey(own.S3Key))
		return &res.PresignedCheckResponse{Exists: true, S3Key: own.S3Key, Path: "/api/v2/download/" + own.S3Key}, nil
	}

	// Another uploader's completed shared file: handed out only with CrossUserDedup
	if s.crossUserDedup() && shared != nil && shared != own && shared.Status == entity.StatusCompleted {
		if !s.sharedPathFor(shared) {
			// CheckOwnerOnly: the requester learns that the file exists; /upload/init gives it a private registration
			log.Debugf("[PresignedUploadService.Check] found completed shared file, path withheld (not uploader): fileID=%s", log.FileID(fileID))
			return &res.PresignedCheckResponse{Exists: true}, nil
		}
		log.Debugf("[PresignedUploadService.Check] found completed shared file: fileID=%s, s3Key=%s", log.FileID(fileID), log.RedactKey(shared.S3Key))
		return &res.PresignedCheckResponse{
			Exists: true,
			S3Key:  shared.S3Key,
			Path:   "/api/v2/download/" + shared.S3Key,
		}, nil
	}
	log.Debugf("[PresignedUploadService.Check] no completed file for the requester: fileID=%s", log.FileID(fileID))
	return &res.PresignedCheckResponse{Exists: false}, nil
}

// crossUserDedup reports whether completed uploads are deduplicated across uploaders (CrossUserDedup).
func (s *PresignedUploadService) crossUserDedup() bool {
	return s.cfg.PresignedUpload.CrossUserDedup
}

func (s *PresignedUploadService) Init(ctx context.Context, fileID, fileName string, fileSize int64, contentType string, partSize int64, uploader string) (*res.PresignedInitResponse, error) {
	// Failures are returned with the failed step and logged once by the controller.
	log.Debugf("[PresignedUploadService.Init] start: fileID=%s, fileName=%s, fileSize=%d, partSize=%d",
		log.FileID(fileID), log.RedactKey(fileName), fileSize, partSize)

	if invalidFileID(fileID) {
		log.Debugf("[PresignedUploadService.Init] file_id is not of the client form, refusing: fileID=%s", log.FileID(fileID))
		return nil, xerror.PresignedBadRequest
	}
	uploader = normalizeUploader(uploader)
	if uploader == "" {
		// A registration is bound to its uploader: without the Pubkey header there is nobody to bind it to.
		log.Debugf("[PresignedUploadService.Init] missing Pubkey header, refusing: fileID=%s", log.FileID(fileID))
		return nil, xerror.PresignedBadRequest
	}

	pCfg := s.cfg.PresignedUpload
	if fileSize > pCfg.MaxFileSize {
		log.Debugf("[PresignedUploadService.Init] file too large: fileID=%s, fileSize=%d, maxFileSize=%d", log.FileID(fileID), fileSize, pCfg.MaxFileSize)
		return nil, xerror.PresignedFileTooLarge
	}
	if partSize == 0 {
		partSize = pCfg.MinPartSize
		log.Debugf("[PresignedUploadService.Init] partSize defaulted to MinPartSize=%d", partSize)
	}
	if partSize < pCfg.MinPartSize {
		log.Debugf("[PresignedUploadService.Init] partSize too small: fileID=%s, partSize=%d, minPartSize=%d", log.FileID(fileID), partSize, pCfg.MinPartSize)
		return nil, xerror.PresignedPartTooSmall
	}

	log.Debugf("[PresignedUploadService.Init] querying DynamoDB for existing metadata: fileID=%s", log.FileID(fileID))
	shared, err := s.repo.GetByFileID(ctx, fileID)
	if err != nil {
		return nil, fmt.Errorf("get the shared registration: %w", err)
	}
	existing, err := s.ownRegistration(ctx, fileID, shared, uploader)
	if err != nil {
		return nil, fmt.Errorf("get the private registration: %w", err)
	}
	if existing != nil && existing.Status == entity.StatusCompleted {
		// /upload/check returns the requester's own completed file
		log.Debugf("[PresignedUploadService.Init] own file already completed, refusing init: fileID=%s, s3Key=%s", log.FileID(fileID), log.RedactKey(existing.S3Key))
		return nil, errFileAlreadyExists
	}

	// The requester's own registration when it has one. Otherwise a new shared registration only with CrossUserDedup
	// when the file_id has none yet, else (by default, or when the shared registration is another uploader's,
	// unfinished or completed) the requester's private one: another uploader's registration is never resumed,
	// completed or replaced, and the requester is not refused because of it.
	reg := registration{recordID: privateRecordID(fileID, uploader), s3Key: privateS3Key(fileID, fileName, uploader), private: true}
	if (existing != nil && existing.FileID == fileID) || (existing == nil && shared == nil && s.crossUserDedup()) {
		reg = registration{recordID: fileID, s3Key: sharedS3Key(fileID, fileName)}
	}
	log.Debugf("[PresignedUploadService.Init] registration chosen: fileID=%s, private=%v, own=%v, crossUserDedup=%v", log.FileID(fileID), reg.private, existing != nil, s.crossUserDedup())
	if existing != nil {
		log.Debugf("[PresignedUploadService.Init] resuming existing upload: fileID=%s, uploadID=%s, totalParts=%d", log.FileID(fileID), existing.UploadID, existing.TotalParts)
		resumed, err := s.resumeExisting(ctx, existing, partSize)
		if err == nil {
			// Uploader activity: refresh updated_at (a failure is only logged and does not affect resuming).
			if terr := s.repo.TouchUploading(ctx, existing.FileID, existing.UploadID); terr != nil {
				if isConditionalCheckFailedErr(terr) {
					// The record was completed or restarted in the meantime.
					log.Debugf("[PresignedUploadService.Init] touch updated_at skipped, record changed: fileID=%s", log.FileID(fileID))
				} else {
					log.Warnf("[PresignedUploadService.Init] touch updated_at failed: fileID=%s, err=%s", log.FileID(fileID), log.SafeErr(terr))
				}
			}
			return resumed, nil
		}
		if !isNoSuchUploadErr(err) {
			return nil, err
		}
		log.Infof("[PresignedUploadService.Init] stale upload in DynamoDB, S3 reports NoSuchUpload, restarting: fileID=%s, staleUploadID=%s", log.FileID(fileID), existing.UploadID)
	}

	return s.startFresh(ctx, reg, fileID, fileName, fileSize, contentType, partSize, existing != nil, uploader)
}

// registration is where one upload of a file_id is recorded (DynamoDB record id) and stored (S3 key).
type registration struct {
	recordID string
	s3Key    string
	private  bool
}

// startFresh creates a new multipart upload and writes its record (overwrite: replace the requester's own stale record).
func (s *PresignedUploadService) startFresh(ctx context.Context, reg registration, fileID, fileName string, fileSize int64, contentType string, partSize int64, overwrite bool, uploader string) (*res.PresignedInitResponse, error) {
	pCfg := s.cfg.PresignedUpload
	s3Key := reg.s3Key

	totalParts := int(math.Ceil(float64(fileSize) / float64(partSize)))
	log.Debugf("[PresignedUploadService.startFresh] computed totalParts=%d: fileID=%s, partSize=%d", totalParts, log.FileID(fileID), partSize)
	if totalParts > pCfg.MaxTotalParts {
		log.Debugf("[PresignedUploadService.startFresh] too many parts: fileID=%s, totalParts=%d, maxTotalParts=%d", log.FileID(fileID), totalParts, pCfg.MaxTotalParts)
		return nil, xerror.PresignedTooManyParts
	}

	// The stored Content-Type is what downloads return; streaming players (AVPlayer on iOS) need a real media type.
	// Only allowed media types are stored (declared type first, then the extension), anything else as application/octet-stream.
	storedType := file.UploadContentType(contentType, fileName)

	log.Debugf("[PresignedUploadService.startFresh] calling S3 CreateMultipartUpload: s3Key=%s, private=%v", log.RedactKey(s3Key), reg.private)
	uploadID, err := s.s3Client.CreateMultipartUpload(ctx, s3Key, storedType)
	if err != nil {
		return nil, fmt.Errorf("failed to create multipart upload: %w", err)
	}
	log.Debugf("[PresignedUploadService.startFresh] S3 multipart upload created: fileID=%s, uploadID=%s", log.FileID(fileID), uploadID)

	presignedURLs, err := s.generatePresignedURLs(ctx, s3Key, uploadID, 1, int32(totalParts))
	if err != nil {
		return nil, err
	}

	meta := &entity.FileMetadata{
		FileID:      reg.recordID,
		S3Key:       s3Key,
		Bucket:      pCfg.Bucket,
		FileName:    fileName,
		FileSize:    fileSize,
		ContentType: contentType,
		UploadID:    uploadID,
		Status:      entity.StatusUploading,
		TotalParts:  totalParts,
		// The uploader this registration is bound to: only it can resume / complete (see mayContinue).
		UploaderPubkey: normalizeUploader(uploader),
	}
	if overwrite {
		// Only the requester's own stale record (its multipart upload no longer exists in S3) is overwritten.
		log.Debugf("[PresignedUploadService.startFresh] upserting metadata to DynamoDB (overwrite own stale record): fileID=%s", log.FileID(fileID))
		if err := s.repo.Upsert(ctx, meta); err != nil {
			return nil, fmt.Errorf("failed to upsert metadata: %w", err)
		}
	} else {
		log.Debugf("[PresignedUploadService.startFresh] persisting metadata to DynamoDB: fileID=%s", log.FileID(fileID))
		if err := s.repo.Create(ctx, meta); err != nil {
			if isConditionalCheckFailedErr(err) {
				// Another Init won the race for this record. Converge onto the
				// winner's upload instead of leaving the client on an untracked
				// uploadID that Complete would never use.
				log.Infof("[PresignedUploadService.startFresh] concurrent init detected, converging to existing record: fileID=%s, myUploadID=%s", log.FileID(fileID), uploadID)
				winner, gerr := s.repo.GetByFileID(ctx, reg.recordID)
				if gerr != nil {
					return nil, fmt.Errorf("reload the concurrent registration: %w", gerr)
				}
				if winner != nil {
					// Best-effort cleanup of our orphan multipart upload to avoid lingering S3 cost.
					if aerr := s.s3Client.AbortMultipartUpload(ctx, s3Key, uploadID); aerr != nil {
						log.Warnf("[PresignedUploadService.startFresh] failed to abort orphan upload: fileID=%s, uploadID=%s, err=%s", log.FileID(fileID), uploadID, log.SafeErr(aerr))
					} else {
						log.Infof("[PresignedUploadService.startFresh] aborted orphan upload: fileID=%s, uploadID=%s", log.FileID(fileID), uploadID)
					}
					if !s.mayContinue(winner, uploader) {
						if reg.private {
							// A private record id is derived from the uploader, so another uploader's record there is
							// not expected; the request is refused (4705).
							log.Warnf("[PresignedUploadService.startFresh] private registration of another uploader: fileID=%s", log.FileID(fileID))
							return nil, xerror.PresignedUploadInProgress
						}
						// Another uploader created the shared registration first (unfinished or already completed): upload
						// into the requester's private one.
						log.Infof("[PresignedUploadService.startFresh] shared registration won by another uploader, using a private one: fileID=%s", log.FileID(fileID))
						return s.Init(ctx, fileID, fileName, fileSize, contentType, partSize, uploader)
					}
					if winner.Status == entity.StatusCompleted {
						log.Infof("[PresignedUploadService.startFresh] own winner already completed: fileID=%s, s3Key=%s", log.FileID(fileID), log.RedactKey(winner.S3Key))
						return nil, errFileAlreadyExists
					}
					log.Infof("[PresignedUploadService.startFresh] resuming winner upload: fileID=%s, winnerUploadID=%s", log.FileID(fileID), winner.UploadID)
					return s.resumeExisting(ctx, winner, partSize)
				}
				// Winner record vanished (unlikely); keep our own upload as a fallback.
				log.Warnf("[PresignedUploadService.startFresh] winner record vanished after conflict, keeping own upload: fileID=%s", log.FileID(fileID))
			} else {
				// The part URLs are still returned, but /upload/complete will not find this upload.
				log.Errorf("[PresignedUploadService.startFresh] failed to save metadata, the upload has no record: fileID=%s, uploadID=%s, err=%s", log.FileID(fileID), uploadID, log.SafeErr(err))
			}
		}
	}

	log.Infof("[PresignedUploadService] upload created: fileID=%s, uploadID=%s, s3Key=%s, totalParts=%d, private=%v", log.FileID(fileID), uploadID, log.RedactKey(s3Key), totalParts, reg.private)
	return &res.PresignedInitResponse{
		UploadID:      uploadID,
		S3Key:         s3Key,
		TotalParts:    totalParts,
		PartSize:      partSize,
		PresignedURLs: presignedURLs,
	}, nil
}

func (s *PresignedUploadService) Complete(ctx context.Context, fileID, requester string) (*res.PresignedCompleteResponse, error) {
	// Failures are returned with the failed step and logged once by the controller.
	if invalidFileID(fileID) {
		log.Debugf("[PresignedUploadService.Complete] file_id is not of the client form, refusing: fileID=%s", log.FileID(fileID))
		return nil, xerror.PresignedBadRequest
	}

	log.Debugf("[PresignedUploadService.Complete] querying DynamoDB: fileID=%s", log.FileID(fileID))
	shared, err := s.repo.GetByFileID(ctx, fileID)
	if err != nil {
		return nil, fmt.Errorf("get the shared registration: %w", err)
	}

	// The requester's own registration first
	own, err := s.ownRegistration(ctx, fileID, shared, requester)
	if err != nil {
		return nil, fmt.Errorf("get the private registration: %w", err)
	}
	if own != nil {
		if own.Status == entity.StatusCompleted {
			log.Debugf("[PresignedUploadService.Complete] own file already completed (idempotent return): fileID=%s, s3Key=%s", log.FileID(fileID), log.RedactKey(own.S3Key))
			return &res.PresignedCompleteResponse{S3Key: own.S3Key, Path: "/api/v2/download/" + own.S3Key}, nil
		}
		return s.completeUpload(ctx, fileID, own)
	}

	if s.crossUserDedup() && shared != nil && shared.Status == entity.StatusCompleted {
		// The idempotent return for another uploader's completed file carries the path exactly when /upload/check
		// hands it out (otherwise Check could be bypassed).
		if !s.sharedPathFor(shared) {
			log.Debugf("[PresignedUploadService.Complete] already completed, path withheld (not uploader): fileID=%s", log.FileID(fileID))
			return nil, xerror.PresignedUploadNotFound
		}
		log.Debugf("[PresignedUploadService.Complete] already completed (idempotent return): fileID=%s, s3Key=%s", log.FileID(fileID), log.RedactKey(shared.S3Key))
		return &res.PresignedCompleteResponse{
			S3Key: shared.S3Key,
			Path:  "/api/v2/download/" + shared.S3Key,
		}, nil
	}

	// Not found, or an upload of another uploader that the requester does not get: never completed or returned for
	// someone else (to the outside this is the same as not found, and does not reveal upload progress).
	log.Debugf("[PresignedUploadService.Complete] no upload of the requester: fileID=%s", log.FileID(fileID))
	return nil, xerror.PresignedUploadNotFound
}

// completeUpload completes the requester's own unfinished upload meta (of file fileID).
func (s *PresignedUploadService) completeUpload(ctx context.Context, fileID string, meta *entity.FileMetadata) (*res.PresignedCompleteResponse, error) {
	log.Debugf("[PresignedUploadService.Complete] calling S3 ListParts: fileID=%s, s3Key=%s, uploadID=%s", log.FileID(fileID), log.RedactKey(meta.S3Key), meta.UploadID)
	parts, err := s.s3Client.ListParts(ctx, meta.S3Key, meta.UploadID)
	if err != nil {
		return nil, fmt.Errorf("failed to list parts: %w", err)
	}
	log.Debugf("[PresignedUploadService.Complete] S3 reports %d/%d parts uploaded: fileID=%s", len(parts), meta.TotalParts, log.FileID(fileID))
	if len(parts) != meta.TotalParts {
		return nil, fmt.Errorf("%w: %d/%d completed", errPartsMissing, len(parts), meta.TotalParts)
	}

	// The presigned part URLs do not bind the length of a part, so the size declared at init (checked against
	// MaxFileSize) is enforced here on what was really stored: an oversized upload is aborted, which deletes its parts.
	stored, unsized := partsTotalSize(parts)
	if unsized != 0 {
		// A part without a size is not counted as empty: the stored size cannot be checked, so the upload is not
		// completed (it is not aborted either; unfinished uploads are cleaned up by the bucket's lifecycle rule).
		// Returned (and logged once at ERROR by the controller): the stored size cannot be checked.
		return nil, fmt.Errorf("cannot check the stored size: part %d was listed without a size", unsized)
	}
	if limit := s.maxStoredSize(meta); stored > limit {
		// The client stored more than it declared at init: worth noticing, refused with 4701.
		log.Infof("[PresignedUploadService.Complete] stored size exceeds the declared / maximum size, aborting: fileID=%s, stored=%d, limit=%d", log.FileID(fileID), stored, limit)
		if aerr := s.s3Client.AbortMultipartUpload(ctx, meta.S3Key, meta.UploadID); aerr != nil && !isNoSuchUploadErr(aerr) {
			// The bucket's lifecycle rule removes unfinished uploads later.
			log.Warnf("[PresignedUploadService.Complete] failed to abort oversized upload: fileID=%s, uploadID=%s, err=%s", log.FileID(fileID), meta.UploadID, log.SafeErr(aerr))
		}
		return nil, xerror.PresignedFileTooLarge
	}

	log.Debugf("[PresignedUploadService.Complete] calling S3 CompleteMultipartUpload: fileID=%s, s3Key=%s", log.FileID(fileID), log.RedactKey(meta.S3Key))
	if err := s.s3Client.CompleteMultipartUpload(ctx, meta.S3Key, meta.UploadID, parts); err != nil {
		return nil, fmt.Errorf("failed to complete multipart upload: %w", err)
	}

	log.Debugf("[PresignedUploadService.Complete] marking metadata as completed in DynamoDB: fileID=%s", log.FileID(fileID))
	if err := s.repo.MarkCompleted(ctx, meta.FileID, meta.UploadID, meta.UploaderPubkey); err != nil {
		if isConditionalCheckFailedErr(err) {
			// The record changed after it was read (a newer upload of the same uploader): do not mark it completed, and do not return the path.
			log.Infof("[PresignedUploadService.Complete] record changed during complete, not marking: fileID=%s, uploadID=%s", log.FileID(fileID), meta.UploadID)
			return nil, xerror.PresignedUploadNotFound
		}
		// The object is complete in S3, but the record still says uploading.
		log.Errorf("[PresignedUploadService.Complete] failed to mark the record completed: fileID=%s, uploadID=%s, err=%s", log.FileID(fileID), meta.UploadID, log.SafeErr(err))
	}

	log.Infof("[PresignedUploadService] upload completed: fileID=%s, uploadID=%s, s3Key=%s, parts=%d, bytes=%d", log.FileID(fileID), meta.UploadID, log.RedactKey(meta.S3Key), len(parts), stored)
	return &res.PresignedCompleteResponse{
		S3Key: meta.S3Key,
		Path:  "/api/v2/download/" + meta.S3Key,
	}, nil
}

// partsTotalSize is the number of bytes stored in the listed parts. unsized is the number of the first part listed
// without a (valid) size, 0 when every part has one; total is meaningless then.
func partsTotalSize(parts []infra.PartInfo) (total int64, unsized int32) {
	for _, p := range parts {
		if !p.HasSize || p.Size < 0 {
			return 0, max(p.PartNumber, 1)
		}
		total += p.Size
	}
	return total, 0
}

// maxStoredSize is the largest size an upload may complete with: the size declared at init, and never more than
// MaxFileSize (which may have been lowered since).
func (s *PresignedUploadService) maxStoredSize(meta *entity.FileMetadata) int64 {
	limit := meta.FileSize
	if maxSize := s.cfg.PresignedUpload.MaxFileSize; maxSize > 0 && (limit <= 0 || limit > maxSize) {
		limit = maxSize
	}
	return limit
}

func (s *PresignedUploadService) resumeExisting(ctx context.Context, meta *entity.FileMetadata, partSize int64) (*res.PresignedInitResponse, error) {
	log.Debugf("[PresignedUploadService.resumeExisting] calling S3 ListParts: fileID=%s, s3Key=%s, uploadID=%s, totalParts=%d",
		log.FileID(meta.FileID), log.RedactKey(meta.S3Key), meta.UploadID, meta.TotalParts)
	completedParts, err := s.s3Client.ListParts(ctx, meta.S3Key, meta.UploadID)
	if err != nil {
		return nil, fmt.Errorf("failed to list parts: %w", err)
	}

	completedSet := make(map[int32]bool, len(completedParts))
	var completedPartNumbers []int32
	for _, p := range completedParts {
		completedSet[p.PartNumber] = true
		completedPartNumbers = append(completedPartNumbers, p.PartNumber)
	}

	pCfg := s.cfg.PresignedUpload
	var presignedURLs []res.PresignedURLInfo
	for i := int32(1); i <= int32(meta.TotalParts); i++ {
		if completedSet[i] {
			continue
		}
		url, err := s.s3Client.GeneratePresignedUploadPart(ctx, meta.S3Key, meta.UploadID, i, int64(pCfg.PresignExpiry))
		if err != nil {
			return nil, fmt.Errorf("failed to generate presigned URL for part %d: %w", i, err)
		}
		presignedURLs = append(presignedURLs, res.PresignedURLInfo{
			PartNumber: i,
			URL:        url,
			ExpiresIn:  pCfg.PresignExpiry,
		})
	}
	log.Debugf("[PresignedUploadService.resumeExisting] done: fileID=%s, remainingURLs=%d, alreadyCompleted=%d", log.FileID(meta.FileID), len(presignedURLs), len(completedPartNumbers))

	return &res.PresignedInitResponse{
		UploadID:       meta.UploadID,
		S3Key:          meta.S3Key,
		TotalParts:     meta.TotalParts,
		PartSize:       partSize,
		CompletedParts: completedPartNumbers,
		PresignedURLs:  presignedURLs,
	}, nil
}

func (s *PresignedUploadService) generatePresignedURLs(ctx context.Context, s3Key, uploadID string, from, to int32) ([]res.PresignedURLInfo, error) {
	log.Debugf("[PresignedUploadService.generatePresignedURLs] start: s3Key=%s, uploadID=%s, range=%d..%d", log.RedactKey(s3Key), uploadID, from, to)
	pCfg := s.cfg.PresignedUpload
	var urls []res.PresignedURLInfo
	for i := from; i <= to; i++ {
		url, err := s.s3Client.GeneratePresignedUploadPart(ctx, s3Key, uploadID, i, int64(pCfg.PresignExpiry))
		if err != nil {
			return nil, fmt.Errorf("failed to generate presigned URL for part %d: %w", i, err)
		}
		urls = append(urls, res.PresignedURLInfo{
			PartNumber: i,
			URL:        url,
			ExpiresIn:  pCfg.PresignExpiry,
		})
	}
	log.Debugf("[PresignedUploadService.generatePresignedURLs] generated %d URLs for s3Key=%s", len(urls), log.RedactKey(s3Key))
	return urls, nil
}
