package xerror

import (
	"fmt"
)

type Error struct {
	Code int
	Msg  string
}

func (err *Error) Error() string {
	return fmt.Sprintf("code: %d, message: %s", err.Code, err.Msg)
}

func New(msg string, code int) *Error {
	return &Error{
		Code: code,
		Msg:  msg,
	}
}

var (
	Success                        = &Error{Code: 200, Msg: "success"}
	FileUploadLocked               = &Error{Code: 8888, Msg: "locked"}
	InternalServerError            = &Error{Code: 4600, Msg: "internal server error"}
	RequestParamsFormatError       = &Error{Code: 4601, Msg: "request params format error"}
	RequestParamsValidateError     = &Error{Code: 4602, Msg: "request params validate error"}
	InvalidRequestUrlError         = &Error{Code: 4603, Msg: "filePath is required in the query url"}
	InvalidRequestHeaderError      = &Error{Code: 4604, Msg: "pubkey is required in headers"}
	InvalidRequestUploadIdError    = &Error{Code: 4605, Msg: "uploadId is required in headers"}
	InvalidRequestTotalChunksError = &Error{Code: 4606, Msg: "total chunks is illegal or required in params"}
	AccessTokenValidateError       = &Error{Code: 4607, Msg: "access token validate error"}
	HealthCheckDbFailure           = &Error{Code: 4608, Msg: "health failed, connect postgres DB failed"}
	HealthCheckRedisFailure        = &Error{Code: 4609, Msg: "health failed, connect REDIS failed"}

	MultipartFormReqJsonDataError  = &Error{Code: 4610, Msg: "JSON data field is empty or missing in the request"}
	MultipartFormReqJsonParseError = &Error{Code: 4611, Msg: "Failed to parse JSON data, please ensure the JSON format is correct"}
	MultipartFormReqFileError      = &Error{Code: 4612, Msg: "Failed to retrieve the file from the request, please ensure the file is included and the field name is correct"}

	FileHashQueryFailure       = &Error{Code: 4621, Msg: "Failed to query file hash"}
	FileConversionFailure      = &Error{Code: 4622, Msg: "Error converting file"}
	LinkShareGenerationFailure = &Error{Code: 4623, Msg: "Failed to generate shareable link"}
	FileInfoInsertionFailure   = &Error{Code: 4624, Msg: "Failed to insert file information into the database"}
	UserInfoUpsertFailure      = &Error{Code: 4625, Msg: "Failed to upsert user information"}
	FileSizeCalculationFailure = &Error{Code: 4626, Msg: "Failed to calculate file size"}
	UploadFileOpenFailure      = &Error{Code: 4627, Msg: "Failed to read upload file"}

	GenerateLocalTempFileFailure  = &Error{Code: 4631, Msg: "Failed to generate local temporary file"}
	GenerateLocalTempChunkFailure = &Error{Code: 4632, Msg: "Failed to generate local temporary chunk"}
	OpenLocalTempChunkFailure     = &Error{Code: 4633, Msg: "Failed to open local temporary chunk"}
	CopyLocalTempChunkFailure     = &Error{Code: 4634, Msg: "Failed to copy local temporary chunk"}
	MergeLocalTempChunksFailure   = &Error{Code: 4635, Msg: "Failed to merge local temporary chunks"}
	TranscodeVideoFailure         = &Error{Code: 4636, Msg: "Video transcoding failed"}
	CalculateFileHashFailure      = &Error{Code: 4637, Msg: "Failed to calculate file hash"}
	ConvertImageFileFailure       = &Error{Code: 4638, Msg: "Failed to convert image file format"}
	QueryLocalFileChunksFailure   = &Error{Code: 4639, Msg: "Failed to query local stored file chunks"}

	UploadFileChunkFailure        = &Error{Code: 4641, Msg: "Failed to upload chunk by streams upload"}
	SetFileChunkUploadInfoFailure = &Error{Code: 4642, Msg: "Failed to set ETags to redis"}
	GetUploadedChunksInfoFailure  = &Error{Code: 4643, Msg: "Failed to query ETags from redis"}
	StreamsUploadProjectInit      = &Error{Code: 4645, Msg: "Failed to init multiple parts upload project"}
	ErrorFileSizeExceedsLimit     = &Error{Code: 4646, Msg: "File size exceeds the limit"}

	UserFileSourceExpired          = &Error{Code: 4651, Msg: "User file source expired"}
	QueryUserInfoByFilePathFailure = &Error{Code: 4652, Msg: "User's required source not found"}
	QueryUserInfoByFileHashFailure = &Error{Code: 4653, Msg: "User's required source not found"}
	ReadChunkToBytesFailure        = &Error{Code: 4654, Msg: "Failed to read chunk to bytes"}
	GetUploadIdFailure             = &Error{Code: 4655, Msg: "Failed to get upload id after trys"}

	ChunkIndexesNotFound = &Error{Code: 4620, Msg: "Didn't find any indexes"}

	DownloadFileFailure     = &Error{Code: 4630, Msg: "Failed to download file"}
	DownloadReqMissFileHash = &Error{Code: 4631, Msg: "Missing fileHash parameter"}
	ContextCanceled         = &Error{Code: 4632, Msg: "Context canceled"}

	PresignedBadRequest     = &Error{Code: 4700, Msg: "bad request"}
	PresignedFileTooLarge   = &Error{Code: 4701, Msg: "file size exceeds limit"}
	PresignedPartTooSmall   = &Error{Code: 4702, Msg: "part size too small"}
	PresignedTooManyParts   = &Error{Code: 4703, Msg: "too many parts, maximum is 10000"}
	PresignedUploadNotFound = &Error{Code: 4704, Msg: "upload not found"}
	// A registration the requester may not continue (another uploader's): no part URLs are issued. Another uploader of
	// the same file_id normally gets a private registration instead, so this is not expected in practice.
	PresignedUploadInProgress = &Error{Code: 4705, Msg: "upload in progress by another user, retry later"}

	// Download rate limit / ban (HTTP 429 + Retry-After)
	DownloadRateLimited = &Error{Code: 4690, Msg: "too many requests"}
)
