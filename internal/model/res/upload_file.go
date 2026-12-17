package res

type UploadFileResponse struct {
	ChunkIndex     int    `json:"chunkIndex"`
	UploadedChunks []int  `json:"uploadedChunks"`
	FilePath       string `json:"filePath"`
	UploadId       string `json:"uploadId"`
	FileUrl        string `json:"fileUrl"`
	CoverUrl       string `json:"cover"`
}
