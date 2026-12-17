package repo

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/ent"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/ent/mossawsfileinfo"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/ent/mossuserfileinfo"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/ent/mossvideofilecover"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/infra"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/apicontext"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/log"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/util/requestutil"
)

type DownloadFileRepo struct {
	db     *infra.MossDBClient
	config config.Env
}

func NewDownloadFileRepo(db *infra.MossDBClient, cfg config.Env) *DownloadFileRepo {
	return &DownloadFileRepo{db: db, config: cfg}
}

func (repo *DownloadFileRepo) QueryFileInfoByHash(
	ctx *apicontext.ApiContext,
	fileHash string,
) (a *ent.MossAwsFileInfo, e error) {
	ctx.Trace()

	if repo.config.Remote.IsAPIMode() {
		return repo.QueryFileInfoByHashFromAPI(ctx, fileHash)
	}
	if repo.db == nil || repo.db.Client == nil {
		return nil, fmt.Errorf("database client is not configured for file hash query")
	}
	return repo.QueryFileInfoByHashFromDB(ctx, fileHash)
}

func (repo *DownloadFileRepo) QueryFileInfoByHashFromDB(
	ctx *apicontext.ApiContext,
	fileHash string,
) (a *ent.MossAwsFileInfo, e error) {
	awsFileInfo, err := repo.db.Client.MossAwsFileInfo.
		Query().
		Where(mossawsfileinfo.FileHashEQ(fileHash)).
		Only(ctx)
	if err != nil {
		// Logged once by the caller (not found at DEBUG, database failures at ERROR).
		return nil, err
	}
	return awsFileInfo, nil
}

func (repo *DownloadFileRepo) QueryFileInfoByHashFromAPI(
	ctx *apicontext.ApiContext,
	fileHash string,
) (a *ent.MossAwsFileInfo, e error) {
	ctx.Trace()
	endpoint := repo.config.Remote.FileInfoEndpoint
	if endpoint == "" {
		return nil, fmt.Errorf("remote file info endpoint is not configured")
	}
	start := time.Now()
	defer func() {
		log.Debugf("[QueryFileInfoByHash] remote query finished: fileHash=%s, elapsed=%v, err=%s",
			fileHash, time.Since(start), log.SafeErr(e))
	}()

	// Failures are returned (with the step) and logged once by the caller.
	parsedURL, err := url.Parse(endpoint)
	if err != nil {
		return nil, fmt.Errorf("remote file info: invalid endpoint: %w", err)
	}
	query := parsedURL.Query()
	query.Set(repo.config.Remote.QueryKey(), fileHash)
	parsedURL.RawQuery = query.Encode()

	request, err := http.NewRequest(http.MethodGet, parsedURL.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("remote file info: create request: %w", err)
	}

	pathWithQuery := parsedURL.RequestURI()
	payload := map[string]interface{}{
		repo.config.Remote.QueryKey(): fileHash,
	}
	mossHeaders, err := requestutil.MossApiReqHeaderParse(repo.config, http.MethodGet, pathWithQuery, "", payload)
	if err != nil {
		return nil, fmt.Errorf("remote file info: build signed headers: %w", err)
	}
	for k, v := range mossHeaders {
		request.Header.Set(k, v)
	}
	request.Header.Set("Content-Type", "application/json")
	if ctx.TraceId != "" {
		request.Header.Set("X-Request-ID", ctx.TraceId)
	}
	log.Debugf("[QueryFileInfoByHash] remote query started: fileHash=%s", fileHash)

	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("remote file info: request: %w", err)
	}
	defer func(body io.ReadCloser) {
		if cerr := body.Close(); cerr != nil {
			log.Debugf("[QueryFileInfoByHash] failed to close the response body: %s", log.SafeErr(cerr))
		}
	}(resp.Body)

	if resp.StatusCode != http.StatusOK {
		bodyBytes, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("remote response status %s, body length: %d", resp.Status, len(bodyBytes))
	}

	var apiResp remoteFileInfoEnvelope
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return nil, fmt.Errorf("remote file info: decode response: %w", err)
	}
	if apiResp.Code != 0 {
		return nil, fmt.Errorf("remote response code %d", apiResp.Code)
	}

	a = convertRemoteToAWS(apiResp.Data.Aws)

	if a == nil {
		log.Debugf("[QueryFileInfoByHash] remote service found no file info: fileHash=%s", fileHash)
		return nil, xerror.FileHashQueryFailure
	}

	return a, nil
}

func (repo *DownloadFileRepo) QueryCoverFileInfoByHash(
	ctx *apicontext.ApiContext,
	fileHash string,
) string {
	ctx.Trace()
	if repo.db == nil || repo.db.Client == nil {
		log.Debug("[QueryCoverFileInfoByHash] database client is not configured")
		return ""
	}
	info, err := repo.db.Client.MossVideoFileCover.Query().Where(
		mossvideofilecover.UploadFileHashEQ(fileHash),
	).Only(ctx)
	if err != nil {
		// Only videos have a cover: not found is the normal answer for images and documents.
		if !ent.IsNotFound(err) {
			log.Errorf("[QueryCoverFileInfoByHash] cover lookup failed: fileHash=%s, err=%s", fileHash, log.SafeErr(err))
		}
		return ""
	}
	return info.VideoCoverURL
}

func (repo *DownloadFileRepo) QueryUserInfoByFilePath(
	ctx *apicontext.ApiContext,
	filePath, pubkey string,
) (*ent.MossUserFileInfo, error) {
	ctx.Trace()
	if repo.db == nil || repo.db.Client == nil {
		// Remote API mode: there is no database to look the file up in.
		log.Debug("[QueryUserInfoByFilePath] database client is not configured")
		return nil, xerror.QueryUserInfoByFilePathFailure
	}
	userInfo, err := repo.db.Client.MossUserFileInfo.
		Query().
		Where(
			mossuserfileinfo.FilePathEQ(filePath),
			mossuserfileinfo.UploaderPubkeyHexEQ(pubkey),
		).Only(ctx)
	if err != nil {
		return nil, err
	}
	return userInfo, nil
}

func (repo *DownloadFileRepo) QueryUserInfoByFileHash(
	ctx *apicontext.ApiContext,
	fileReqHash, pubkey string,
) (*ent.MossUserFileInfo, error) {
	ctx.Trace()
	if repo.db == nil || repo.db.Client == nil {
		// Remote API mode: there is no database to look the file up in.
		log.Debug("[QueryUserInfoByFileHash] database client is not configured")
		return nil, xerror.QueryUserInfoByFileHashFailure
	}

	var fileHash string

	awsFileInfo, err := repo.db.Client.MossAwsFileInfo.Query().Where(
		mossawsfileinfo.Or(
			mossawsfileinfo.FileHashEQ(fileReqHash),
			mossawsfileinfo.FileHashBeforeConvertEQ(fileReqHash),
		),
	).Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		// The error is not returned (the caller answers "not found"), so it is logged here.
		log.Errorf("[QueryUserInfoByFileHash] storage record lookup failed: fileHash=%s, err=%s", fileReqHash, log.SafeErr(err))
	}

	if awsFileInfo != nil {
		fileHash = awsFileInfo.FileHash
		userInfo, err := repo.db.Client.MossUserFileInfo.
			Query().
			Where(
				mossuserfileinfo.FileHashEQ(fileHash),
				mossuserfileinfo.UploaderPubkeyHexEQ(pubkey),
			).Only(ctx)
		if err != nil {
			return nil, err
		}
		return userInfo, nil
	}

	return nil, xerror.QueryUserInfoByFileHashFailure
}

type remoteFileInfoEnvelope struct {
	Code int                   `json:"code"`
	Msg  string                `json:"msg"`
	Data remoteFileInfoPayload `json:"data"`
}

type remoteFileInfoPayload struct {
	Aws *remoteStorageFileInfo `json:"aws"`
}

type remoteStorageFileInfo struct {
	FileHash              string `json:"fileHash"`
	FileHashBeforeConvert string `json:"fileHashBeforeConvert"`
	FileKey               string `json:"fileKey"`
	BucketName            string `json:"bucketName"`
	Ext                   string `json:"ext"`
	Size                  int64  `json:"size"`
}

func convertRemoteToAWS(info *remoteStorageFileInfo) *ent.MossAwsFileInfo {
	if info == nil {
		return nil
	}
	return &ent.MossAwsFileInfo{
		FileHash:              info.FileHash,
		FileHashBeforeConvert: info.FileHashBeforeConvert,
		FileKey:               info.FileKey,
		BucketName:            info.BucketName,
		Ext:                   info.Ext,
		Size:                  info.Size,
	}
}
