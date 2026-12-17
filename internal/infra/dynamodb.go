package infra

import (
	"context"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/log"
	awsConfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
)

type DynamoDBClient struct {
	Client *dynamodb.Client
}

func NewDynamoDBClient(cfg config.Env) *DynamoDBClient {
	pCfg := cfg.PresignedUpload

	// An empty Region falls back to the AWS SDK's standard resolution (AWS_REGION / AWS_DEFAULT_REGION / shared config).
	awsCfg, err := awsConfig.LoadDefaultConfig(
		context.Background(),
		awsConfig.WithRegion(pCfg.Region),
		awsConfig.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(pCfg.AwsAccessKey, pCfg.AwsSecretAccessKey, ""),
		),
	)
	if err != nil {
		log.Fatalf("failed to load the AWS configuration of the DynamoDB client: %s", log.SafeErr(err))
	}

	client := dynamodb.NewFromConfig(awsCfg)
	log.Infof("DynamoDBClient initialized: table=%s, region=%s", pCfg.DynamoDBTable, awsCfg.Region)

	return &DynamoDBClient{
		Client: client,
	}
}
