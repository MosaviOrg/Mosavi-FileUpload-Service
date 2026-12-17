package res

type Result[T any] struct {
	// Code response code
	Code int `json:"code" validate:"required"`
	// Msg response msg
	Msg string `json:"msg" validate:"required"`
	// Data response payload
	Data T `json:"data"`
}

type ListResult[T any] struct {
	Result[T]
	Size int `json:"size"`
}

type ResultSuccess struct {
	// Code response code
	Code int `json:"code"`
	// Msg response msg
	Msg string `json:"msg"`
	// Data response payload
	Data string `json:"data"`
}

type FileCommonInfo struct {
	ConvertedHash         string `json:"convertedHash"`
	FileKey               string `json:"fileKey"`
	FileExt               string `json:"fileExt"`
	FileHashBeforeConvert string `json:"fileHashBeforeConvert"`
	FileInfoHash          string `json:"fileInfoHash"`
}

type TimeStampResp struct {
	Code int               `json:"code" validate:"required"`
	Msg  string            `json:"msg" validate:"required"`
	Data TimeStampRespData `json:"data" validate:"required"`
}
type TimeStampRespData struct {
	Timestamp int64 `json:"timestamp" validate:"required"`
}
