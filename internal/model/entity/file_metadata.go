package entity

const (
	StatusUploading = "uploading"
	StatusCompleted = "completed"
)

type FileMetadata struct {
	FileID      string `dynamodbav:"file_id"`
	S3Key       string `dynamodbav:"s3_key"`
	Bucket      string `dynamodbav:"bucket"`
	FileName    string `dynamodbav:"file_name"`
	FileSize    int64  `dynamodbav:"file_size"`
	ContentType string `dynamodbav:"content_type"`
	UploadID    string `dynamodbav:"upload_id"`
	Status      string `dynamodbav:"status"`
	TotalParts  int    `dynamodbav:"total_parts"`
	CreatedAt   string `dynamodbav:"created_at"`
	UpdatedAt   string `dynamodbav:"updated_at"`
	TTL         int64  `dynamodbav:"ttl,omitempty"`
	// Pubkey request header (verified by the gateway) of the request that started this upload (a new record created by Init). Older records do not have this field (empty).
	UploaderPubkey string `dynamodbav:"uploader_pubkey,omitempty"`
}
