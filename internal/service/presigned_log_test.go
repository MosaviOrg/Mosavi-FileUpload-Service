package service

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/model/xerror"
	"github.com/aws/smithy-go"
)

// The controller logs client causes at DEBUG and everything else at ERROR, based on IsPresignedClientError.
func TestIsPresignedClientError(t *testing.T) {
	client := []error{
		xerror.PresignedBadRequest,
		xerror.PresignedFileTooLarge,
		xerror.PresignedPartTooSmall,
		xerror.PresignedTooManyParts,
		xerror.PresignedUploadNotFound,
		xerror.PresignedUploadInProgress,
		errFileAlreadyExists,
		fmt.Errorf("%w: %d/%d completed", errPartsMissing, 3, 5),
		fmt.Errorf("get the shared registration: %w", context.Canceled),
	}
	for _, err := range client {
		if !IsPresignedClientError(err) {
			t.Errorf("%v: want a client error", err)
		}
	}
	server := []error{
		fmt.Errorf("get the shared registration: %w", &smithy.GenericAPIError{Code: "ProvisionedThroughputExceededException"}),
		fmt.Errorf("failed to list parts: %w", errors.New("dial tcp: i/o timeout")),
		errors.New("cannot check the stored size: part 2 was listed without a size"),
		xerror.InternalServerError,
		xerror.DownloadFileFailure,
	}
	for _, err := range server {
		if IsPresignedClientError(err) {
			t.Errorf("%v: want a server error", err)
		}
	}
}

// The texts the client sees for these errors (code 4600, message from Error()) are unchanged.
func TestPresignedClientErrorTexts(t *testing.T) {
	if errFileAlreadyExists.Error() != "file already exists, use /check endpoint" {
		t.Errorf("text changed: %q", errFileAlreadyExists.Error())
	}
	if got := fmt.Errorf("%w: %d/%d completed", errPartsMissing, 3, 5).Error(); got != "not all parts uploaded: 3/5 completed" {
		t.Errorf("text changed: %q", got)
	}
}
