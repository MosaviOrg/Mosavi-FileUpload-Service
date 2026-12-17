package infra

import (
	"go.uber.org/fx"
)

func Module() fx.Option {
	return fx.Module("infra", fx.Provide(
		NewRedis,
		NewMossDBClient,
		NewAwsS3Client,
		NewPresignedS3Client,
		NewDynamoDBClient,
	))
}
