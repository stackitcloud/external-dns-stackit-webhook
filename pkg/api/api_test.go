package api_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"go.uber.org/mock/gomock"
	"go.uber.org/zap"

	"github.com/stackitcloud/external-dns-stackit-webhook/pkg/api"
	mockprovider "github.com/stackitcloud/external-dns-stackit-webhook/pkg/api/mock"
)

func TestApi(t *testing.T) {
	t.Parallel()

	ctrl := gomock.NewController(t)
	t.Cleanup(ctrl.Finish)

	mockLogger := zap.NewNop()
	mockProvider := mockprovider.NewMockProvider(ctrl)
	mockMetricsCollector := getTestMockMetricsCollector(ctrl)

	app := api.New(mockLogger, mockMetricsCollector, mockProvider)

	t.Run("Exposed server serves healthz", func(t *testing.T) {
		t.Parallel()

		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)

		resp, err := app.TestExposed(req)
		assert.NoError(t, err)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
	})

	t.Run("Exposed server serves metrics", func(t *testing.T) {
		t.Parallel()

		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)

		resp, err := app.TestExposed(req)
		assert.NoError(t, err)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
	})

	t.Run("Exposed server does not expose webhook records endpoint", func(t *testing.T) {
		t.Parallel()

		req := httptest.NewRequest(http.MethodGet, "/records", nil)

		resp, err := app.TestExposed(req)
		assert.NoError(t, err)
		assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	})

	t.Run("Pprof endpoint is not exposed on either server", func(t *testing.T) {
		t.Parallel()

		reqWebhook := httptest.NewRequest(http.MethodGet, "/pprof/debug/pprof/", nil)
		respWebhook, err := app.Test(reqWebhook)
		assert.NoError(t, err)
		assert.Equal(t, http.StatusNotFound, respWebhook.StatusCode)

		reqExposed := httptest.NewRequest(http.MethodGet, "/pprof/debug/pprof/", nil)
		respExposed, err := app.TestExposed(reqExposed)
		assert.NoError(t, err)
		assert.Equal(t, http.StatusNotFound, respExposed.StatusCode)
	})
}
