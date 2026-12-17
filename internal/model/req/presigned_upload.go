package req

type PresignedCheckRequest struct {
	FileID string `json:"file_id" binding:"required,min=1,max=200"`
}

type PresignedInitRequest struct {
	FileID      string `json:"file_id" binding:"required,min=1,max=200"`
	FileName    string `json:"file_name"`
	FileSize    int64  `json:"file_size" binding:"required,gt=0"`
	ContentType string `json:"content_type"`
	PartSize    int64  `json:"part_size"`
}

type PresignedCompleteRequest struct {
	FileID string `json:"file_id" binding:"required,min=1,max=200"`
}
