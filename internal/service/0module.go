package service

import "go.uber.org/fx"

func Module() fx.Option {
	return fx.Module("service", fx.Provide(
		NewHealth,
		NewMonitorService,
		NewGetFileUrlService,
		NewAwsS3Service,
		NewDownloadService,
		NewPresignedUploadService,
		NewDownloadGuard,
	))
}
