package api

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/goccy/go-json"
	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/middleware/helmet"
	fiberrecover "github.com/gofiber/fiber/v2/middleware/recover"
	"go.uber.org/zap"
	"sigs.k8s.io/external-dns/provider"

	"github.com/stackitcloud/external-dns-stackit-webhook/pkg/metrics"
)

const (
	serverReadTimeout     = 30 * time.Second
	serverWriteTimeout    = 180 * time.Second
	serverIdleTimeout     = 120 * time.Second
	serverShutdownTimeout = 30 * time.Second
	maxRequestBodyBytes   = 12 * 1024 * 1024
)

// Api defines the dual HTTP server interface for the ExternalDNS webhook.
// The webhook server serves the provider API (typically bound to 127.0.0.1:8888),
// while the exposed server serves /healthz and /metrics (typically bound to 0.0.0.0:8080).
type Api interface {
	Listen(webhookAddr, exposedAddr string) error
	Test(req *http.Request, msTimeout ...int) (resp *http.Response, err error)
	TestExposed(req *http.Request, msTimeout ...int) (resp *http.Response, err error)
}

type api struct {
	logger       *zap.Logger
	webhookApp   *fiber.App
	exposedApp   *fiber.App
	cancelReqCtx context.CancelFunc
}

func (a api) Test(req *http.Request, msTimeout ...int) (resp *http.Response, err error) {
	return a.webhookApp.Test(req, msTimeout...)
}

func (a api) TestExposed(req *http.Request, msTimeout ...int) (resp *http.Response, err error) {
	return a.exposedApp.Test(req, msTimeout...)
}

func (a api) Listen(webhookAddr, exposedAddr string) error {
	errCh := make(chan error, 2)
	go func() {
		errCh <- a.webhookApp.Listen(webhookAddr)
	}()
	go func() {
		errCh <- a.exposedApp.Listen(exposedAddr)
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM, syscall.SIGQUIT)
	defer signal.Stop(sigCh)

	var listenErr error
	select {
	case err := <-errCh:
		listenErr = err
		if err != nil {
			a.logger.Error("server exited unexpectedly", zap.Error(err))
		}
	case sig := <-sigCh:
		a.logger.Info(
			"shutting down servers due to received signal",
			zap.String("signal", sig.String()),
		)
	}

	shutdownErr := a.shutdown()

	return errors.Join(listenErr, shutdownErr)
}

func (a api) shutdown() error {
	if a.cancelReqCtx != nil {
		a.cancelReqCtx()
	}

	ctx, cancel := context.WithTimeout(context.Background(), serverShutdownTimeout)
	defer cancel()

	webhookErr := a.webhookApp.ShutdownWithContext(ctx)
	if webhookErr != nil {
		a.logger.Error("error shutting down webhook server", zap.Error(webhookErr))
	}

	exposedErr := a.exposedApp.ShutdownWithContext(ctx)
	if exposedErr != nil {
		a.logger.Error("error shutting down exposed server", zap.Error(exposedErr))
	}

	return errors.Join(webhookErr, exposedErr)
}

//go:generate mockgen -destination=./mock/api.go -source=./api.go Provider
type Provider interface {
	provider.Provider
}

// New constructs the dual Fiber HTTP servers:
//   - webhookApp: serves ExternalDNS webhook provider routes (/, /records, /adjustendpoints).
//   - exposedApp: serves operational endpoints (/healthz, /metrics) per the ExternalDNS webhook spec.
func New(logger *zap.Logger, middlewareCollector metrics.HttpApiMetrics, dnsProvider provider.Provider) Api {
	if logger == nil {
		logger = zap.NewNop()
	}

	reqCtx, cancelReqCtx := context.WithCancel(context.Background())

	webhookApp := newFiberApp()
	webhookApp.Use(func(c *fiber.Ctx) error {
		c.SetUserContext(reqCtx)

		return c.Next()
	})
	webhookApp.Use(NewMetricsMiddleware(middlewareCollector))
	webhookApp.Use(newRequestLoggerMiddleware(logger))
	webhookApp.Use(fiberrecover.New())
	webhookApp.Use(helmet.New())

	webhookRoutes := webhook{
		provider: dnsProvider,
		logger:   logger,
	}

	webhookApp.Get("/records", webhookRoutes.Records)
	webhookApp.Get("/", webhookRoutes.GetDomainFilter)
	webhookApp.Post("/records", webhookRoutes.ApplyChanges)
	webhookApp.Post("/adjustendpoints", webhookRoutes.AdjustEndpoints)

	exposedApp := newFiberApp()
	exposedApp.Use(fiberrecover.New())
	exposedApp.Use(helmet.New())
	registerAt(exposedApp, "/metrics")
	exposedApp.Get("/healthz", Health)

	return &api{
		logger:       logger,
		webhookApp:   webhookApp,
		exposedApp:   exposedApp,
		cancelReqCtx: cancelReqCtx,
	}
}

func newFiberApp() *fiber.App {
	return fiber.New(fiber.Config{
		DisableStartupMessage: true,
		JSONEncoder:           json.Marshal,
		JSONDecoder:           json.Unmarshal,
		BodyLimit:             maxRequestBodyBytes,
		ReadTimeout:           serverReadTimeout,
		WriteTimeout:          serverWriteTimeout,
		IdleTimeout:           serverIdleTimeout,
	})
}

func newRequestLoggerMiddleware(logger *zap.Logger) fiber.Handler {
	return func(c *fiber.Ctx) error {
		started := time.Now()
		err := c.Next()
		status := resolveStatusCode(c, err)

		fields := []zap.Field{
			zap.String("method", c.Method()),
			zap.String("path", matchedRoutePath(c, status)),
			zap.Int("status", status),
			zap.Duration("latency", time.Since(started)),
		}
		if err != nil {
			fields = append(fields, zap.Error(err))
		}

		switch {
		case status >= fiber.StatusInternalServerError:
			logger.Error("http request failed", fields...)
		case status >= fiber.StatusBadRequest:
			logger.Warn("http request client error", fields...)
		default:
			logger.Debug("http request completed", fields...)
		}

		return err
	}
}
