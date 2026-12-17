package req

import "mime/multipart"

type UploadFileParams struct {
	FileName    string `json:"fileName" binding:"required"`
	FileSize    int64  `json:"fileSize" binding:"required,number"`
	ChunkIndex  *int   `json:"chunkIndex" binding:"required,number"`
	TotalChunks int    `json:"totalChunks" binding:"required,number"`
	FilePurpose string `json:"filePurpose" binding:"required"`
	FileHash    string `json:"fileHash" binding:"required"`
}

type UploadFileFormParams struct {
	UploadInfo  UploadFileParams      `form:"uploadInfo" binding:"required"` // JSON string
	FileContent *multipart.FileHeader `form:"file" binding:"required"`       // file
}
