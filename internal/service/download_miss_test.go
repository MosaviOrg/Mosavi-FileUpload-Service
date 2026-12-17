package service

import (
	"errors"
	"fmt"
	"testing"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/ent"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/apicontext"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/repo"
)

func TestIsFileHashNotFound(t *testing.T) {
	cases := []struct {
		err  error
		want bool
	}{
		{&ent.NotFoundError{}, true},
		{fmt.Errorf("wrap: %w", &ent.NotFoundError{}), true},
		{xerror.FileHashQueryFailure, true}, // the remote API explicitly returns no record
		{errors.New("remote response status 502 Bad Gateway"), false},
		{errors.New("remote response code 5000: internal"), false},
		{errors.New("failed to decode"), false},
		{errors.New("database client is not configured"), false},
	}
	for _, c := range cases {
		if got := isFileHashNotFound(c.err); got != c.want {
			t.Errorf("%v: got %v want %v", c.err, got, c.want)
		}
	}
}

// On an infrastructure error (here: DB not configured) FileHashQueryFailure is returned, not ErrFileHashNotFound (not counted as a miss); the response code is the same.
func TestDownloadFileInfraErrorIsNotMiss(t *testing.T) {
	cfg := config.Env{}
	ds := &DownloadService{downloadFileRepo: repo.NewDownloadFileRepo(nil, cfg), config: cfg}
	_, err := ds.StatFile(apicontext.New(), "abcdef")
	if errors.Is(err, ErrFileHashNotFound) {
		t.Fatal("infra error must not be reported as not-found")
	}
	if !errors.Is(err, xerror.FileHashQueryFailure) {
		t.Fatalf("unexpected err: %v", err)
	}
	if ErrFileHashNotFound.Code != xerror.FileHashQueryFailure.Code || ErrFileHashNotFound.Msg != xerror.FileHashQueryFailure.Msg {
		t.Fatal("not-found response must equal FileHashQueryFailure")
	}
}
