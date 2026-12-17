package file

import (
	"io"
	"mime"
	"mime/multipart"
	"strings"
)

func GetFileSize(filePos multipart.File) (int64, error) {
	// Move the file pointer to the end of the file
	size, err := filePos.Seek(0, io.SeekEnd)
	if err != nil {
		return 0, err
	}

	// Move the file pointer back to the start of the file for later use
	_, err = filePos.Seek(0, io.SeekStart)
	if err != nil {
		return 0, err
	}

	return size, nil
}

func GetFileExtByMimeType(mimeType string) string {
	mimeMap := map[string]string{
		"image/jpeg":         ".JPG",
		"image/png":          ".PNG",
		"image/gif":          ".GIF",
		"application/pdf":    ".PDF",
		"text/plain":         ".TXT",
		"video/mp4":          ".MP4",
		"audio/mpeg":         ".MP3",
		"application/zip":    ".ZIP",
		"application/json":   ".JSON",
		"application/msword": ".DOC",
	}

	if ext, exists := mimeMap[mimeType]; exists {
		return ext
	}
	return ".BIN"
}

// GetContentType gets the Content-Type from the file extension
func GetContentType(ext string) string {
	normalizedExt := strings.TrimSpace(strings.ToLower(ext))

	customMimeTypes := map[string]string{
		".pdf":   "application/pdf",
		".ett":   "application/vnd.ms-excel",
		".xlsx":  "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
		".xls":   "application/vnd.ms-excel",
		".ppsx":  "application/vnd.openxmlformats-officedocument.presentationml.slideshow",
		".zip":   "application/zip",
		".mp3":   "audio/mpeg",
		".doc":   "application/msword",
		".aac":   "audio/aac",
		".exe":   "application/x-msdownload",
		".gif":   "image/gif",
		".pptx":  "application/vnd.openxmlformats-officedocument.presentationml.presentation",
		".m4a":   "audio/mp4",
		".pages": "application/vnd.apple.pages",
		".ppt":   "application/vnd.ms-powerpoint",
		".mp4":   "video/mp4",
		".amr":   "audio/amr",
		".log":   "text/plain",
		".mov":   "video/quicktime",
		".apk":   "application/vnd.android.package-archive",
		".apk1":  "application/vnd.android.package-archive",
		".docx":  "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
		".jpg":   "image/jpeg",
		".jpeg":  "image/jpeg",
		".png":   "image/png",
		".key":   "application/vnd.apple.keynote",
		".txt":   "text/plain",
		".rar":   "application/x-rar-compressed",
	}

	if mimeType, found := customMimeTypes[normalizedExt]; found {
		return mimeType
	}

	mimeType := mime.TypeByExtension(normalizedExt)
	if mimeType != "" {
		return mimeType
	}

	return "application/octet-stream"
}
