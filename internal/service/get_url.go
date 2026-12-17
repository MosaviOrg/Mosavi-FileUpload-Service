package service

import (
	"errors"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/ent"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/model/res"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/apicontext"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/log"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/logmask"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/repo"
)

type GetFileUrlService struct {
	downloadFileRepo *repo.DownloadFileRepo
}

func NewGetFileUrlService(downloadRepo *repo.DownloadFileRepo) *GetFileUrlService {
	return &GetFileUrlService{
		downloadFileRepo: downloadRepo,
	}
}

func (g *GetFileUrlService) GetFileUrl(
	ctx *apicontext.ApiContext,
	filePath, fileHash, pubkey string,
) (data res.GetFileUrlResponse, resultCode int, err error) {
	ctx.Trace()

	var resData res.GetFileUrlResponse
	var userInfo *ent.MossUserFileInfo

	resData.FileUrl = ""

	if filePath != "" {
		userInfo, err = g.downloadFileRepo.QueryUserInfoByFilePath(ctx, filePath, pubkey)
		if err != nil {
			logUserFileLookupError("by path", pubkey, err)
			return resData, 10, xerror.QueryUserInfoByFilePathFailure
		}
		coverLink := g.downloadFileRepo.QueryCoverFileInfoByHash(ctx, userInfo.FileHash)
		resData.FilePath = filePath
		resData.CoverUrl = coverLink
	} else if fileHash != "" {
		userInfo, err = g.downloadFileRepo.QueryUserInfoByFileHash(ctx, fileHash, pubkey)
		if err != nil {
			logUserFileLookupError("by hash", pubkey, err)
			return resData, 10, xerror.QueryUserInfoByFileHashFailure
		}
		coverLink := g.downloadFileRepo.QueryCoverFileInfoByHash(ctx, userInfo.FileHash)
		resData.FilePath = userInfo.FilePath
		resData.CoverUrl = coverLink
	} else {
		return resData, 10, xerror.InvalidRequestHeaderError
	}

	resData.FileUrl = userInfo.MosaviURL
	return resData, 0, nil
}

// logUserFileLookupError logs a failed lookup of the requester's file record once: not found (the answer the client
// gets anyway) at DEBUG, a database failure at ERROR. The requested path / hash is not logged.
func logUserFileLookupError(by, pubkey string, err error) {
	var xe *xerror.Error
	if ent.IsNotFound(err) || errors.As(err, &xe) {
		log.Debugf("[GetFileUrl] no file record %s: pubkey=%s", by, logmask.Pubkey(pubkey))
		return
	}
	log.Errorf("[GetFileUrl] file record lookup %s failed: pubkey=%s, err=%s", by, logmask.Pubkey(pubkey), log.SafeErr(err))
}
