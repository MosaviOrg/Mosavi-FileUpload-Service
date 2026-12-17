package file

import "testing"

func TestUploadContentType(t *testing.T) {
	cases := []struct {
		declared, fileName, want string
	}{
		{"audio/mpeg", "talk.mp3", "audio/mpeg"},
		{"Audio/MP4; codecs=mp4a.40.2", "talk.m4a", "audio/mp4"},
		{"", "talk.m4a", "audio/mp4"},           // nothing declared: from the extension
		{"", "talk.MP3", "audio/mpeg"},          // extension is case-insensitive
		{"text/html", "talk.mp3", "audio/mpeg"}, // a type that is not allowed falls back to the extension
		{"not a type", "clip.mp4", "video/mp4"}, // malformed declared type
		{"video/quicktime", "clip", "video/quicktime"},
		{"", "noext", DefaultContentType},
		{"image/svg+xml", "a.svg", DefaultContentType}, // active content is never stored with its own type
		{"text/html", "page.html", DefaultContentType},
		{"application/javascript", "x.js", DefaultContentType},
		{"", "doc.pdf", "application/pdf"},
	}

	for _, tc := range cases {
		if got := UploadContentType(tc.declared, tc.fileName); got != tc.want {
			t.Errorf("UploadContentType(%q, %q) = %q, want %q", tc.declared, tc.fileName, got, tc.want)
		}
	}
}
