package app

import (
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/controller"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/infra"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/log"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/repo"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/server"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/service"
	"go.uber.org/fx"
	"go.uber.org/fx/fxevent"
	"go.uber.org/zap/zapcore"
)

func New(additionalOpts ...fx.Option) *fx.App {
	envConfig := config.NewEnv()
	baseOpts := []fx.Option{
		// fx start-up events (provide / invoke / start hooks) go through the service logger at DEBUG; fx errors at ERROR.
		fx.WithLogger(func() fxevent.Logger {
			l := &fxevent.ZapLogger{Logger: log.Logger()}
			l.UseLogLevel(zapcore.DebugLevel)
			return l
		}),
		fx.Supply(envConfig),
		infra.Module(),
		controller.Module(),
		repo.Module(),
		service.Module(),
		server.Module(),
	}

	return fx.New(append(baseOpts, additionalOpts...)...)
}
