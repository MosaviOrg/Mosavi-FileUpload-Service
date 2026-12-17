package file

import (
	"mime"
	"path/filepath"
	"strings"
)

// DefaultContentType is stored when neither the declared type nor the file extension gives an allowed media type.
const DefaultContentType = "application/octet-stream"

// storableContentTypes are the media types a new upload may be stored with.
// Players (for example AVPlayer on iOS) decide how to play a streamed file from its Content-Type, so audio / video / image
// objects need a real media type. Types that a browser could execute or render as a document (text/html, image/svg+xml,
// application/javascript, ...) are deliberately absent: such uploads are stored as application/octet-stream.
var storableContentTypes = map[string]bool{
	"audio/aac":       true,
	"audio/amr":       true,
	"audio/flac":      true,
	"audio/mp4":       true,
	"audio/mpeg":      true,
	"audio/ogg":       true,
	"audio/opus":      true,
	"audio/wav":       true,
	"audio/webm":      true,
	"audio/x-m4a":     true,
	"audio/x-wav":     true,
	"video/3gpp":      true,
	"video/mp4":       true,
	"video/quicktime": true,
	"video/webm":      true,
	"video/x-m4v":     true,
	"image/gif":       true,
	"image/heic":      true,
	"image/heif":      true,
	"image/jpeg":      true,
	"image/png":       true,
	"image/webp":      true,
	"application/pdf": true,
}

// UploadContentType picks the Content-Type stored on a new object: the type declared by the uploader when it is an
// allowed media type, otherwise the type mapped from the file name's extension when that is allowed, otherwise
// application/octet-stream. Parameters (such as "; codecs=...") are dropped.
func UploadContentType(declared, fileName string) string {
	if t := normalizeMediaType(declared); storableContentTypes[t] {
		return t
	}

	if ext := filepath.Ext(fileName); ext != "" {
		if t := normalizeMediaType(GetContentType(ext)); storableContentTypes[t] {
			return t
		}
	}

	return DefaultContentType
}

func normalizeMediaType(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}

	t, _, err := mime.ParseMediaType(v)
	if err != nil {
		return ""
	}

	return strings.ToLower(t)
}
