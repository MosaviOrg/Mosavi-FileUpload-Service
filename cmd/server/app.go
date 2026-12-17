package server

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/app"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/log"
	"github.com/gin-gonic/gin"
	"go.uber.org/fx"
)

func Run() {
	app.New(fx.Invoke(run)).Run()
}

func run(lc fx.Lifecycle, app *gin.Engine, config config.Env) {
	srv := &http.Server{
		Addr:    config.Basic.HttpAddress,
		Handler: app,
	}
	lc.Append(fx.Hook{
		OnStart: func(ctx context.Context) error {
			log.Infof("HTTP server listening: address=%s", srv.Addr)
			go func() {
				if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
					log.Fatalf("HTTP server failed: address=%s, err=%s", srv.Addr, log.SafeErr(err))
				}
			}()
			return nil
		},
		OnStop: func(ctx context.Context) error {
			log.Info("shutting down the HTTP server")
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			defer log.Sync()
			if err := srv.Shutdown(ctx); err != nil {
				log.Errorf("HTTP server shutdown failed: %v", err)
				return err
			}
			log.Info("HTTP server stopped")
			return nil
		},
	})
}
