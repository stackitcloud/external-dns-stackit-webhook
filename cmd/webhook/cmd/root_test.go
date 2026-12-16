package cmd

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"go.uber.org/zap/zapcore"
)

const validTestProjectID = "c158c736-0300-4044-95c4-b7d404279b35"

func validRuntimeConfig() runtimeConfig {
	return runtimeConfig{
		projectID:   validTestProjectID,
		apiHost:     "127.0.0.1",
		apiPort:     "8888",
		metricsHost: "0.0.0.0",
		metricsPort: "8080",
		logLevel:    "info",
		workers:     10,
	}
}

func TestValidateRuntimeConfigValid(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		mutate    func(*runtimeConfig)
		wantLevel zapcore.Level
	}{
		{"defaults", func(*runtimeConfig) {}, zapcore.InfoLevel},
		{
			"debug min workers localhost",
			func(c *runtimeConfig) {
				c.apiHost = "localhost"
				c.apiPort = "1"
				c.metricsPort = "8080"
				c.logLevel = "debug"
				c.workers = 1
			},
			zapcore.DebugLevel,
		},
		{
			"warn max workers ipv6",
			func(c *runtimeConfig) {
				c.apiHost = "::1"
				c.metricsHost = "::"
				c.apiPort = "65535"
				c.metricsPort = "9090"
				c.logLevel = "WARN"
				c.workers = 100
			},
			zapcore.WarnLevel,
		},
		{
			"error level",
			func(c *runtimeConfig) {
				c.logLevel = "error"
				c.workers = 5
			},
			zapcore.ErrorLevel,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := validRuntimeConfig()
			tt.mutate(&cfg)

			gotLevel, err := validateRuntimeConfig(&cfg)
			assert.NoError(t, err)
			assert.Equal(t, tt.wantLevel, gotLevel)
		})
	}
}

func TestValidateRuntimeConfigInvalid(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		mutate  func(*runtimeConfig)
		wantErr string
	}{
		{"missing project-id", func(c *runtimeConfig) { c.projectID = "" }, "project-id is required"},
		{"invalid project-id", func(c *runtimeConfig) { c.projectID = "not-a-uuid" }, "valid UUID"},
		{"invalid api-host", func(c *runtimeConfig) { c.apiHost = "not a host" }, "api-host"},
		{"invalid metrics-host", func(c *runtimeConfig) { c.metricsHost = "example.com" }, "metrics-host"},
		{"non-numeric api-port", func(c *runtimeConfig) { c.apiPort = "abc" }, "api-port"},
		{"api-port zero", func(c *runtimeConfig) { c.apiPort = "0" }, "api-port"},
		{"api-port too high", func(c *runtimeConfig) { c.apiPort = "70000" }, "api-port"},
		{"invalid metrics-port", func(c *runtimeConfig) { c.metricsPort = "0" }, "metrics-port"},
		{"port collision", func(c *runtimeConfig) { c.metricsPort = c.apiPort }, "must be different"},
		{"zero workers", func(c *runtimeConfig) { c.workers = 0 }, "worker"},
		{"negative workers", func(c *runtimeConfig) { c.workers = -1 }, "worker"},
		{"too many workers", func(c *runtimeConfig) { c.workers = 101 }, "worker"},
		{"invalid log level", func(c *runtimeConfig) { c.logLevel = "trace" }, "log-level"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := validRuntimeConfig()
			tt.mutate(&cfg)

			_, err := validateRuntimeConfig(&cfg)
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestGetLogger(t *testing.T) {
	t.Parallel()

	logger, err := getLogger(zapcore.InfoLevel)
	assert.NoError(t, err)
	assert.NotNil(t, logger)
	_ = logger.Sync()
}
