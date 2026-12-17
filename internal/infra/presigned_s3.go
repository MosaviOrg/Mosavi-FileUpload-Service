package infra

import (
	"context"
	"time"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/log"
	"github.com/aws/aws-sdk-go-v2/aws"
	awsConfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
)

type PresignedS3Client struct {
	Client        *s3.Client
	PresignClient *s3.PresignClient
	Bucket        string
}

type PartInfo struct {
	PartNumber int32  `json:"part_number"`
	ETag       string `json:"etag"`
	// Last upload time of the part (returned by S3 ListParts). Used to decide whether an "uploading" record still has activity.
	LastModified time.Time `json:"-"`
	// Size of the part in bytes (returned by S3 ListParts). Used to check the stored size before completing.
	Size int64 `json:"-"`
	// HasSize is false when ListParts returned the part without a size; complete then refuses the upload, because its
	// stored size cannot be checked.
	HasSize bool `json:"-"`
}

func NewPresignedS3Client(cfg config.Env) *PresignedS3Client {
	pCfg := cfg.PresignedUpload
	if pCfg.Bucket == "" {
		log.Warn("PresignedUpload config is empty, presigned S3 client disabled")
		return &PresignedS3Client{}
	}

	// An empty Region falls back to the AWS SDK's standard resolution (AWS_REGION / AWS_DEFAULT_REGION / shared config).
	awsCfg, err := awsConfig.LoadDefaultConfig(
		context.Background(),
		awsConfig.WithRegion(pCfg.Region),
		awsConfig.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(pCfg.AwsAccessKey, pCfg.AwsSecretAccessKey, ""),
		),
	)
	if err != nil {
		log.Fatalf("failed to load the AWS configuration of the presigned-upload client: %s", log.SafeErr(err))
	}
	region := awsCfg.Region
	if region == "" {
		log.Fatalf("No AWS region for the presigned-upload bucket: set PresignedUpload.Region in env.toml or AWS_REGION")
	}

	client := s3.NewFromConfig(awsCfg)
	presignClient := s3.NewPresignClient(client)
	log.Infof("PresignedS3Client initialized: bucket=%s, region=%s", pCfg.Bucket, region)

	return &PresignedS3Client{
		Client:        client,
		PresignClient: presignClient,
		Bucket:        pCfg.Bucket,
	}
}

// HeadObject reads the size, type and ETag of an object without reading its body.
func (c *PresignedS3Client) HeadObject(ctx context.Context, key string) (*s3.HeadObjectOutput, error) {
	return c.Client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(c.Bucket),
		Key:    aws.String(key),
	})
}

// GetObjectRange reads the byte range rangeHeader ("bytes=a-b") of an object; the caller streams and closes the body.
// A non-empty ifMatch (the ETag from HeadObject) makes S3 refuse the read when the object changed in between.
func (c *PresignedS3Client) GetObjectRange(ctx context.Context, key, rangeHeader, ifMatch string) (*s3.GetObjectOutput, error) {
	in := &s3.GetObjectInput{
		Bucket: aws.String(c.Bucket),
		Key:    aws.String(key),
		Range:  aws.String(rangeHeader),
	}
	if ifMatch != "" {
		in.IfMatch = aws.String(ifMatch)
	}
	return c.Client.GetObject(ctx, in)
}

func (c *PresignedS3Client) CreateMultipartUpload(ctx context.Context, key, contentType string) (string, error) {
	result, err := c.Client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{
		Bucket:      aws.String(c.Bucket),
		Key:         aws.String(key),
		ContentType: aws.String(contentType),
	})
	if err != nil {
		return "", err
	}
	return aws.ToString(result.UploadId), nil
}

func (c *PresignedS3Client) GeneratePresignedUploadPart(ctx context.Context, key, uploadID string, partNumber int32, expirySeconds int64) (string, error) {
	result, err := c.PresignClient.PresignUploadPart(ctx, &s3.UploadPartInput{
		Bucket:     aws.String(c.Bucket),
		Key:        aws.String(key),
		UploadId:   aws.String(uploadID),
		PartNumber: aws.Int32(partNumber),
	}, func(opts *s3.PresignOptions) {
		opts.Expires = time.Duration(expirySeconds) * time.Second
	})
	if err != nil {
		return "", err
	}
	return result.URL, nil
}

func (c *PresignedS3Client) AbortMultipartUpload(ctx context.Context, key, uploadID string) error {
	_, err := c.Client.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{
		Bucket:   aws.String(c.Bucket),
		Key:      aws.String(key),
		UploadId: aws.String(uploadID),
	})
	return err
}

// ListParts lists every uploaded part of a multipart upload (S3 returns at most 1000 parts per page; all pages are read).
func (c *PresignedS3Client) ListParts(ctx context.Context, key, uploadID string) ([]PartInfo, error) {
	paginator := s3.NewListPartsPaginator(c.Client, &s3.ListPartsInput{
		Bucket:   aws.String(c.Bucket),
		Key:      aws.String(key),
		UploadId: aws.String(uploadID),
	})
	var parts []PartInfo
	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, p := range page.Parts {
			parts = append(parts, PartInfo{
				PartNumber:   aws.ToInt32(p.PartNumber),
				ETag:         aws.ToString(p.ETag),
				LastModified: aws.ToTime(p.LastModified),
				Size:         aws.ToInt64(p.Size),
				HasSize:      p.Size != nil,
			})
		}
	}
	return parts, nil
}

func (c *PresignedS3Client) CompleteMultipartUpload(ctx context.Context, key, uploadID string, parts []PartInfo) error {
	var completedParts []s3types.CompletedPart
	for _, p := range parts {
		completedParts = append(completedParts, s3types.CompletedPart{
			ETag:       aws.String(p.ETag),
			PartNumber: aws.Int32(p.PartNumber),
		})
	}
	_, err := c.Client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket:   aws.String(c.Bucket),
		Key:      aws.String(key),
		UploadId: aws.String(uploadID),
		MultipartUpload: &s3types.CompletedMultipartUpload{
			Parts: completedParts,
		},
	})
	return err
}
