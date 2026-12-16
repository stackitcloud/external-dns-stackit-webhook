package cmd

import (
	"context"
	"fmt"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"sigs.k8s.io/external-dns/endpoint"

	"github.com/stackitcloud/external-dns-stackit-webhook/internal/stackitprovider"
	"github.com/stackitcloud/external-dns-stackit-webhook/pkg/api"
	"github.com/stackitcloud/external-dns-stackit-webhook/pkg/metrics"
	"github.com/stackitcloud/external-dns-stackit-webhook/pkg/stackit"
)

const (
	minPort    = 1
	maxPort    = 65535
	minWorkers = 1
	maxWorkers = 100
)

var uuidRegex = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

var (
	apiHost          string
	apiPort          string
	metricsHost      string
	metricsPort      string
	authKeyPath      string
	authWif          bool
	authWifTokenPath string
	authSAEmail      string
	tokenURL         string
	baseURL          string
	projectID        string
	worker           int
	domainFilter     []string
	dryRun           bool
	logLevel         string
	errInitConfig    error
	buildVersion     = "dev"
	buildGitsha      = "unknown"
)

type runtimeConfig struct {
	projectID   string
	apiHost     string
	apiPort     string
	metricsHost string
	metricsPort string
	logLevel    string
	workers     int
}

var rootCmd = &cobra.Command{
	Use:          "external-dns-stackit-webhook",
	Short:        "provider webhook for the STACKIT DNS service",
	Long:         "provider webhook for the STACKIT DNS service",
	SilenceUsage: true,
	RunE:         runWebhook,
}

func runWebhook(_ *cobra.Command, _ []string) error {
	if errInitConfig != nil {
		return errInitConfig
	}

	zapLevel, err := validateRuntimeConfig(&runtimeConfig{
		projectID:   projectID,
		apiHost:     apiHost,
		apiPort:     apiPort,
		metricsHost: metricsHost,
		metricsPort: metricsPort,
		logLevel:    logLevel,
		workers:     worker,
	})
	if err != nil {
		return err
	}

	logger, err := getLogger(zapLevel)
	if err != nil {
		return fmt.Errorf("failed to initialize logger: %w", err)
	}
	defer func() {
		_ = logger.Sync()
	}()

	appCtx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stackitProvider, err := initProvider(appCtx, logger)
	if err != nil {
		return err
	}

	webhookAddr := net.JoinHostPort(apiHost, apiPort)
	exposedAddr := net.JoinHostPort(metricsHost, metricsPort)

	logger.Info(
		"starting external-dns STACKIT webhook",
		zap.String("version", buildVersion),
		zap.String("gitsha", buildGitsha),
		zap.String("webhookAddr", webhookAddr),
		zap.String("exposedAddr", exposedAddr),
		zap.String("baseURL", baseURL),
		zap.String("projectID", projectID),
		zap.String("authMode", resolveAuthMode()),
		zap.Int("workers", worker),
		zap.Bool("dryRun", dryRun),
	)

	app := api.New(logger.With(zap.String("component", "api")), metrics.NewHttpApiMetrics(), stackitProvider)
	if err = app.Listen(webhookAddr, exposedAddr); err != nil {
		logger.Error("webhook server exited with error", zap.Error(err))

		return err
	}

	return nil
}

func initProvider(ctx context.Context, logger *zap.Logger) (*stackitprovider.StackitDNSProvider, error) {
	authConfig := &stackit.WebhookAuthConfig{
		BaseURL:             baseURL,
		TokenURL:            tokenURL,
		KeyPath:             authKeyPath,
		WIFEnabled:          authWif,
		WIFTokenPath:        authWifTokenPath,
		ServiceAccountEmail: authSAEmail,
	}

	stackitConfigOptions, err := stackit.SetConfigOptions(ctx, authConfig)
	if err != nil {
		logger.Error("invalid STACKIT authentication configuration", zap.Error(err))

		return nil, err
	}

	stackitProvider, err := stackitprovider.NewStackitDNSProvider(
		logger.With(zap.String("component", "stackitprovider")),
		&stackitprovider.Config{
			ProjectId:    projectID,
			DomainFilter: *endpoint.NewDomainFilter(domainFilter),
			DryRun:       dryRun,
			Workers:      worker,
		},
		stackitConfigOptions...,
	)
	if err != nil {
		logger.Error("failed to initialize STACKIT DNS provider", zap.Error(err))

		return nil, err
	}

	return stackitProvider, nil
}

func resolveAuthMode() string {
	if authWif {
		return "workload-identity-federation"
	}

	return "service-account-key"
}

func validateRuntimeConfig(cfg *runtimeConfig) (zapcore.Level, error) {
	if strings.TrimSpace(cfg.projectID) == "" {
		return zapcore.InfoLevel, fmt.Errorf("project-id is required")
	}
	if !uuidRegex.MatchString(cfg.projectID) {
		return zapcore.InfoLevel, fmt.Errorf("invalid project-id %q: must be a valid UUID", cfg.projectID)
	}

	if err := validateServerEndpoints(cfg); err != nil {
		return zapcore.InfoLevel, err
	}

	if cfg.workers < minWorkers || cfg.workers > maxWorkers {
		return zapcore.InfoLevel, fmt.Errorf("invalid worker count %d: must be between %d and %d", cfg.workers, minWorkers, maxWorkers)
	}

	zapLevel, err := parseLogLevel(cfg.logLevel)
	if err != nil {
		return zapcore.InfoLevel, err
	}

	return zapLevel, nil
}

func validateServerEndpoints(cfg *runtimeConfig) error {
	if err := validateHost(cfg.apiHost, "api-host"); err != nil {
		return err
	}
	if err := validateHost(cfg.metricsHost, "metrics-host"); err != nil {
		return err
	}
	if err := validatePort(cfg.apiPort, "api-port"); err != nil {
		return err
	}
	if err := validatePort(cfg.metricsPort, "metrics-port"); err != nil {
		return err
	}
	if cfg.apiPort == cfg.metricsPort {
		return fmt.Errorf("api-port and metrics-port must be different, both set to %s", cfg.apiPort)
	}

	return nil
}

func validateHost(host, flagName string) error {
	trimmed := strings.TrimSpace(host)
	if trimmed == "" || trimmed == "localhost" || net.ParseIP(trimmed) != nil {
		return nil
	}

	return fmt.Errorf("invalid %s %q: must be an IP address or localhost", flagName, host)
}

func validatePort(port, flagName string) error {
	portNum, err := strconv.Atoi(port)
	if err != nil || portNum < minPort || portNum > maxPort {
		return fmt.Errorf("invalid %s %q: must be a TCP port between %d and %d", flagName, port, minPort, maxPort)
	}

	return nil
}

func getLogger(level zapcore.Level) (*zap.Logger, error) {
	cfg := zap.NewProductionConfig()
	cfg.Level = zap.NewAtomicLevelAt(level)
	cfg.Sampling = nil
	cfg.OutputPaths = []string{"stdout"}
	cfg.ErrorOutputPaths = []string{"stderr"}
	cfg.EncoderConfig.EncodeTime = zapcore.ISO8601TimeEncoder

	return cfg.Build()
}

func parseLogLevel(level string) (zapcore.Level, error) {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		return zapcore.DebugLevel, nil
	case "info":
		return zapcore.InfoLevel, nil
	case "warn":
		return zapcore.WarnLevel, nil
	case "error":
		return zapcore.ErrorLevel, nil
	default:
		return zapcore.InfoLevel, fmt.Errorf("invalid log-level %q: must be one of debug, info, warn, error", level)
	}
}

// SetVersionInfo sets build version metadata exposed via --version and startup logs.
func SetVersionInfo(version, gitsha string) {
	buildVersion = version
	buildGitsha = gitsha
	rootCmd.Version = fmt.Sprintf("%s (%s)", version, gitsha)
}

// Execute runs the root CLI command.
func Execute() error {
	return rootCmd.Execute()
}

func init() {
	cobra.OnInitialize(initConfig)

	rootCmd.PersistentFlags().StringVar(&apiHost, "api-host", "127.0.0.1", "Specifies the bind address for the ExternalDNS webhook API server.")
	rootCmd.PersistentFlags().StringVar(&apiPort, "api-port", "8888", "Specifies the TCP port for the ExternalDNS webhook API server (1-65535).")
	rootCmd.PersistentFlags().StringVar(&metricsHost, "metrics-host", "0.0.0.0", "Specifies the bind address for the health (/healthz) and metrics (/metrics) server.")
	rootCmd.PersistentFlags().StringVar(&metricsPort, "metrics-port", "8080", "Specifies the TCP port for the health (/healthz) and metrics (/metrics) server (1-65535).")
	rootCmd.PersistentFlags().StringVar(&authKeyPath, "auth-key-path", "", "Defines the file path of the STACKIT service account key JSON under /var/run/secrets/stackit/. Mutually exclusive with 'auth-wif'.")
	rootCmd.PersistentFlags().BoolVar(&authWif, "auth-wif", false, "Enables Workload Identity Federation (WIF) authentication. Mutually exclusive with 'auth-key-path'.")
	rootCmd.PersistentFlags().StringVar(&authWifTokenPath, "auth-wif-token-path", "", "Defines a custom file path under /var/run/secrets/ for the projected OIDC token used with WIF. Requires 'auth-wif'.")
	rootCmd.PersistentFlags().StringVar(&authSAEmail, "auth-service-account-email", "", "Defines the STACKIT service account email used with WIF. Falls back to STACKIT_SERVICE_ACCOUNT_EMAIL. Requires 'auth-wif'.")
	rootCmd.PersistentFlags().StringVar(&tokenURL, "token-url", "", "Overrides the STACKIT authentication token endpoint (must be an official STACKIT production or QA endpoint over HTTPS).")
	rootCmd.PersistentFlags().StringVar(&baseURL, "base-url", "https://dns.api.stackit.cloud", "Identifies the STACKIT DNS API base URL (must be an official STACKIT production or QA endpoint over HTTPS).")
	rootCmd.PersistentFlags().StringVar(&projectID, "project-id", "", "Specifies the STACKIT project UUID (required).")
	rootCmd.PersistentFlags().IntVar(&worker, "worker", 10, "Specifies the number of concurrent API workers (1-100).")
	rootCmd.PersistentFlags().StringArrayVar(&domainFilter, "domain-filter", []string{}, "Establishes a filter for DNS zone names.")
	rootCmd.PersistentFlags().BoolVar(&dryRun, "dry-run", false, "Specifies whether to perform a dry run without mutating DNS records.")
	rootCmd.PersistentFlags().StringVar(&logLevel, "log-level", "info", "Specifies the log level. Possible values are: debug, info, warn, error.")
}

func initConfig() {
	errInitConfig = nil
	viper.SetEnvKeyReplacer(strings.NewReplacer("-", "_"))
	viper.AutomaticEnv()

	rootCmd.PersistentFlags().VisitAll(func(f *pflag.Flag) {
		if f.Changed || !viper.IsSet(f.Name) {
			return
		}
		if err := setFlagFromEnv(f); err != nil && errInitConfig == nil {
			errInitConfig = fmt.Errorf("invalid value from environment for flag %q: %w", f.Name, err)
		}
	})
}

func setFlagFromEnv(f *pflag.Flag) error {
	if f.Value.Type() == "stringArray" {
		raw := os.Getenv(strings.ToUpper(strings.ReplaceAll(f.Name, "-", "_")))
		for _, item := range strings.Split(raw, ",") {
			trimmed := strings.TrimSpace(item)
			if trimmed == "" {
				continue
			}
			if err := rootCmd.PersistentFlags().Set(f.Name, trimmed); err != nil {
				return err
			}
		}

		return nil
	}

	return rootCmd.PersistentFlags().Set(f.Name, fmt.Sprint(viper.Get(f.Name)))
}
