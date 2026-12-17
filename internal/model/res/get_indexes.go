package res

type GetChunkIndexesResponse struct {
	UploadId       string `json:"uploadId"`
	UploadedChunks []int  `json:"uploadedChunks"`
}
