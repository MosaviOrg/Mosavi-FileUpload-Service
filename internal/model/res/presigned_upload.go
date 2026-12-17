package res

type PresignedCheckResponse struct {
	Exists bool   `json:"exists"`
	S3Key  string `json:"s3_key,omitempty"`
	Path   string `json:"path,omitempty"`
}

type PresignedInitResponse struct {
	UploadID       string             `json:"upload_id"`
	S3Key          string             `json:"s3_key"`
	TotalParts     int                `json:"total_parts"`
	PartSize       int64              `json:"part_size"`
	CompletedParts []int32            `json:"completed_parts"`
	PresignedURLs  []PresignedURLInfo `json:"presigned_urls"`
}

type PresignedURLInfo struct {
	PartNumber int32  `json:"part_number"`
	URL        string `json:"url"`
	ExpiresIn  int    `json:"expires_in"`
}

type PresignedCompleteResponse struct {
	S3Key string `json:"s3_key"`
	Path  string `json:"path"`
}
