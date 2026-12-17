package res

type FileInfoResponse struct {
	Aws *StorageFileInfo `json:"aws,omitempty"`
}

type StorageFileInfo struct {
	FileHash              string `json:"fileHash"`
	FileHashBeforeConvert string `json:"fileHashBeforeConvert"`
	FileKey               string `json:"fileKey"`
	BucketName            string `json:"bucketName"`
	Ext                   string `json:"ext"`
	Size                  int64  `json:"size"`
}
