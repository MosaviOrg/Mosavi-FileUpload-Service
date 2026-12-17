package service

import (
	"context"
	"testing"
)

// A new presigned upload is stored with a playable media type (not always application/octet-stream),
// so a streamed download carries e.g. audio/mpeg and players such as AVPlayer can start playback.
func TestInit_StoresAllowedContentType(t *testing.T) {
	cases := []struct {
		fileName, declared, want string
	}{
		{"talk.mp3", "audio/mpeg", "audio/mpeg"},
		{"talk.m4a", "", "audio/mp4"},
		{"talk.mp3", "text/html", "audio/mpeg"},
		{"page.html", "text/html", "application/octet-stream"},
	}

	for _, tc := range cases {
		s3f := &fakeS3{}
		svc := newBindingService(t, &condDynamo{}, s3f)

		if _, err := svc.Init(context.Background(), testFileID, tc.fileName, initSize, tc.declared, 0, uploaderPK); err != nil {
			t.Fatalf("%s: init failed: %v", tc.fileName, err)
		}

		if len(s3f.createTypes) != 1 || s3f.createTypes[0] != tc.want {
			t.Fatalf("%s / %q: stored Content-Type = %v, want %q", tc.fileName, tc.declared, s3f.createTypes, tc.want)
		}
	}
}
