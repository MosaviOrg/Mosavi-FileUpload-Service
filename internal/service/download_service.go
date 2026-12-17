package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/infra"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/model/res"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/apicontext"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/log"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/repo"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/util/file"
	"github.com/aws/aws-sdk-go-v2/aws"
)

var (
	// storeErrLog limits the ERROR lines of database / S3 failures on the download path to one per minute (the others
	// at DEBUG), so that an outage does not write one ERROR per request.
	storeErrLog = log.NewLimiter(time.Minute)
	// notConfiguredLog limits the reminder that v2 downloads are not configured.
	notConfiguredLog = log.NewLimiter(time.Minute)
)

type DownloadService struct {
	awsS3Service      *AwsS3Service
	presignedS3Client *infra.PresignedS3Client
	downloadFileRepo  *repo.DownloadFileRepo
	config            config.Env
}

func NewDownloadService(
	awsS3Service *AwsS3Service,
	presignedS3Client *infra.PresignedS3Client,
	downloadFileRepo *repo.DownloadFileRepo,
	config config.Env,
) *DownloadService {
	return &DownloadService{
		awsS3Service:      awsS3Service,
		presignedS3Client: presignedS3Client,
		downloadFileRepo:  downloadFileRepo,
		config:            config,
	}
}

// DownloadObject is a stored file ready to be served: its metadata (read without the body) and a way to stream all or
// part of it. Downloads never hold a whole object in memory.
type DownloadObject struct {
	FileName    string
	ContentType string
	Size        int64
	// LogRef identifies the object in log lines without revealing a download credential: "v1 fileHash=<hash>" or
	// "v2 key=<KeyTag of the s3Key>".
	LogRef string
	etag   string
	get    func(ctx context.Context, rangeHeader, ifMatch string) (io.ReadCloser, error)
}

// Open streams the bytes start..end (both inclusive) of the object; the caller closes the body. The read fails instead
// of returning other bytes when the object changed since it was inspected (If-Match on its ETag).
func (o *DownloadObject) Open(ctx context.Context, start, end int64) (io.ReadCloser, error) {
	return o.get(ctx, fmt.Sprintf("bytes=%d-%d", start, end), o.etag)
}

// StatFile resolves a legacy (v1) file by hash and reads its size, without reading its body.
func (s *DownloadService) StatFile(
	ctx *apicontext.ApiContext,
	fileHash string,
) (*DownloadObject, error) {
	ctx.Trace()

	awsFile, err := s.downloadFileRepo.QueryFileInfoByHash(ctx, fileHash)
	if err != nil {
		if isFileHashNotFound(err) {
			// A client asking for an unknown file (or a scanner): not a server fault.
			log.Debugf("[Download] no storage record: fileHash=%s", fileHash)
			// The response is the same as FileHashQueryFailure; only used by the controller to detect a miss; DB / remote failures are not misses.
			return nil, ErrFileHashNotFound
		}
		storeErrLog.Errorf("[Download] storage record lookup failed: fileHash=%s, err=%s", fileHash, log.SafeErr(err))
		return nil, xerror.FileHashQueryFailure
	}
	if awsFile == nil {
		log.Warnf("[Download] storage record lookup returned no record and no error: fileHash=%s", fileHash)
		return nil, xerror.DownloadFileFailure
	}

	bucket := awsFile.BucketName
	if s.config.Remote.IsAPIMode() {
		bucket = s.config.Remote.RemoteAwsS3BucketNm
	}
	key := awsFile.FileKey

	log.Debugf("[Download] v1 file resolved: fileHash=%s, key=%s, bucket=%s", fileHash, log.RedactKey(key), bucket)

	head, err := s.awsS3Service.HeadObject(ctx, bucket, key)
	if err != nil {
		if IsClientSideS3Error(err) {
			// The record exists but the object does not (deleted or never stored).
			log.Warnf("[Download] storage record without an object: fileHash=%s, err=%s", fileHash, log.SafeErr(err))
		} else {
			storeErrLog.Errorf("[Download] reading object metadata failed: fileHash=%s, err=%s", fileHash, log.SafeErr(err))
		}
		return nil, xerror.DownloadFileFailure
	}

	return &DownloadObject{
		FileName:    key,
		ContentType: file.GetContentType(awsFile.Ext),
		Size:        aws.ToInt64(head.ContentLength),
		LogRef:      "v1 fileHash=" + fileHash,
		etag:        aws.ToString(head.ETag),
		get: func(ctx context.Context, rangeHeader, ifMatch string) (io.ReadCloser, error) {
			return s.awsS3Service.GetObjectRange(ctx, bucket, key, rangeHeader, ifMatch)
		},
	}, nil
}

func (s *DownloadService) GetFileInfo(
	ctx *apicontext.ApiContext,
	fileHash string,
) (res.FileInfoResponse, error) {
	ctx.Trace()

	if s.config.Remote.IsAPIMode() {
		return res.FileInfoResponse{}, xerror.FileHashQueryFailure
	}

	awsFile, err := s.downloadFileRepo.QueryFileInfoByHashFromDB(ctx, fileHash)
	if err != nil {
		if isFileHashNotFound(err) {
			log.Debugf("[FileInfo] no storage record: fileHash=%s", fileHash)
		} else {
			storeErrLog.Errorf("[FileInfo] storage record lookup failed: fileHash=%s, err=%s", fileHash, log.SafeErr(err))
		}
		return res.FileInfoResponse{}, xerror.FileHashQueryFailure
	}

	resp := res.FileInfoResponse{}
	if awsFile != nil {
		resp.Aws = newStorageFileInfo(
			awsFile.FileHash,
			awsFile.FileHashBeforeConvert,
			awsFile.FileKey,
			awsFile.BucketName,
			awsFile.Ext,
			awsFile.Size,
		)
	}

	if resp.Aws == nil {
		log.Debugf("[FileInfo] no storage record: fileHash=%s", fileHash)
		return res.FileInfoResponse{}, xerror.FileHashQueryFailure
	}

	return resp, nil
}

// StatPresignedFile reads the size and type of an object of the presigned-upload bucket, without reading its body.
func (s *DownloadService) StatPresignedFile(ctx context.Context, s3Key string) (*DownloadObject, error) {
	if s.presignedS3Client == nil || s.presignedS3Client.Client == nil {
		// Start-up already warned that [PresignedUpload] is not configured; one reminder per minute.
		notConfiguredLog.Warnf("[DownloadPresignedFile] v2 download refused: the presigned S3 client is not configured ([PresignedUpload] Bucket)")
		return nil, xerror.DownloadFileFailure
	}

	keyRef := log.KeyTag(s3Key)
	head, err := s.presignedS3Client.HeadObject(ctx, s3Key)
	if err != nil {
		switch {
		case IsClientSideS3Error(err):
			// An unknown key (or a scanner guessing keys): not a server fault.
			log.Debugf("[DownloadPresignedFile] no object: key=%s, err=%s", keyRef, log.SafeErr(err))
			// The response is the same as DownloadFileFailure (same code / msg); only used by the controller to detect a miss.
			return nil, ErrPresignedObjectMissing
		case errors.Is(err, context.Canceled):
			log.Debugf("[DownloadPresignedFile] client went away while reading object metadata: key=%s", keyRef)
		default:
			storeErrLog.Errorf("[DownloadPresignedFile] reading object metadata failed: key=%s, err=%s", keyRef, log.SafeErr(err))
		}
		return nil, xerror.DownloadFileFailure
	}

	contentType := "application/octet-stream"
	if head.ContentType != nil {
		contentType = *head.ContentType
	}

	return &DownloadObject{
		FileName:    filepath.Base(s3Key),
		ContentType: contentType,
		Size:        aws.ToInt64(head.ContentLength),
		LogRef:      "v2 key=" + keyRef,
		etag:        aws.ToString(head.ETag),
		get: func(ctx context.Context, rangeHeader, ifMatch string) (io.ReadCloser, error) {
			out, err := s.presignedS3Client.GetObjectRange(ctx, s3Key, rangeHeader, ifMatch)
			if err != nil {
				return nil, err
			}
			return out.Body, nil
		},
	}, nil
}

func newStorageFileInfo(fileHash, fileHashBeforeConvert, fileKey, bucketName, ext string, size int64) *res.StorageFileInfo {
	return &res.StorageFileInfo{
		FileHash:              fileHash,
		FileHashBeforeConvert: fileHashBeforeConvert,
		FileKey:               fileKey,
		BucketName:            bucketName,
		Ext:                   ext,
		Size:                  size,
	}
}
