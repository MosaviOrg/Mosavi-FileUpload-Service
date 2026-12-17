package infra

import (
	"context"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/log"
	awsConfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// AwsS3Client (BucketBasics) wraps the basic AWS S3 operations, for use by the services
// AwsS3Client is the Amazon S3 service client, used for bucket and object operations
type AwsS3Client struct {
	S3Client *s3.Client
}

// NewAwsS3Client initializes a client for talking to an AWS S3 compatible service
func NewAwsS3Client(config config.Env) *AwsS3Client {
	envAws := config.Aws
	awsAccessKey := envAws.AwsAccessKey
	awsSecretAccessKey := envAws.AwsSecretAccessKey

	// Region:
	// - Mode="db": Aws.AwsRegion
	// - Mode="api": Remote.RemoteAwsS3Region
	// An empty value falls back to the AWS SDK's standard resolution (AWS_REGION / AWS_DEFAULT_REGION / shared config).
	regionKey, region := "Aws.AwsRegion", envAws.AwsRegion
	if config.Remote.IsAPIMode() {
		regionKey, region = "Remote.RemoteAwsS3Region", config.Remote.RemoteAwsS3Region
	}

	cfg, err := awsConfig.LoadDefaultConfig(
		context.Background(),
		awsConfig.WithRegion(region),
		awsConfig.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(awsAccessKey, awsSecretAccessKey, ""),
		),
	)
	if err != nil {
		log.Fatalf("failed to load the AWS configuration of the S3 client: %s", log.SafeErr(err))
	}
	region = cfg.Region
	if region == "" {
		log.Fatalf("No AWS region for the S3 client: set %s in env.toml or AWS_REGION", regionKey)
	}

	client := s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.UsePathStyle = true
		o.Region = region
	})

	return &AwsS3Client{
		S3Client: client,
	}
}
