package res

type GetFileUrlResponse struct {
	FilePath string `json:"filePath"`
	FileUrl  string `json:"fileUrl"`
	CoverUrl string `json:"cover"`
}
