package service

import (
	"context"
	"io"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/infra"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// AwsS3Service reads legacy (v1) objects. Errors are returned to the caller, which logs them once with the file
// reference.
type AwsS3Service struct {
	AwsS3Client *infra.AwsS3Client
}

func NewAwsS3Service(awsS3Client *infra.AwsS3Client) *AwsS3Service {
	return &AwsS3Service{
		AwsS3Client: awsS3Client,
	}
}

// HeadObject reads the size and ETag of a legacy object without reading its body.
func (b *AwsS3Service) HeadObject(ctx context.Context, bucketName, fileKey string) (*s3.HeadObjectOutput, error) {
	return b.AwsS3Client.S3Client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(bucketName),
		Key:    aws.String(fileKey),
	})
}

// GetObjectRange opens the byte range rangeHeader ("bytes=a-b") of a legacy object; the caller streams and closes the
// body. A non-empty ifMatch (the ETag from HeadObject) makes S3 refuse the read when the object changed in between.
func (b *AwsS3Service) GetObjectRange(ctx context.Context, bucketName, fileKey, rangeHeader, ifMatch string) (io.ReadCloser, error) {
	in := &s3.GetObjectInput{
		Bucket: aws.String(bucketName),
		Key:    aws.String(fileKey),
		Range:  aws.String(rangeHeader),
	}
	if ifMatch != "" {
		in.IfMatch = aws.String(ifMatch)
	}
	obj, err := b.AwsS3Client.S3Client.GetObject(ctx, in)
	if err != nil {
		return nil, err
	}
	return obj.Body, nil
}
