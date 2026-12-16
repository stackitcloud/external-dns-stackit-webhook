package api_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/goccy/go-json"
	"github.com/stretchr/testify/assert"
	"go.uber.org/mock/gomock"
	"go.uber.org/zap"
	"sigs.k8s.io/external-dns/endpoint"

	"github.com/stackitcloud/external-dns-stackit-webhook/pkg/api"
	mockprovider "github.com/stackitcloud/external-dns-stackit-webhook/pkg/api/mock"
)

func TestWebhook_Records(t *testing.T) {
	t.Parallel()

	ctrl := gomock.NewController(t)
	t.Cleanup(ctrl.Finish)

	expectedRecords := []*endpoint.Endpoint{
		{
			DNSName:    "test.endpoint",
			RecordType: "A",
			Targets:    []string{"127.0.0.1"},
		},
	}

	t.Run("Provider returns records successfully", func(t *testing.T) {
		t.Parallel()

		mockLogger := zap.NewNop()
		mockProvider := mockprovider.NewMockProvider(ctrl)
		mockMetricsCollector := getTestMockMetricsCollector(ctrl)

		app := api.New(mockLogger, mockMetricsCollector, mockProvider)
		mockProvider.EXPECT().Records(gomock.Any()).Return(expectedRecords, nil).Times(1)

		req := httptest.NewRequest(http.MethodGet, "/records", nil)

		resp, err := app.Test(req)
		assert.NoError(t, err)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "application/external.dns.webhook+json;version=1", resp.Header.Get("Content-Type"))

		var respRecords []*endpoint.Endpoint
		err = json.NewDecoder(resp.Body).Decode(&respRecords)
		assert.NoError(t, err)
		assert.Equal(t, expectedRecords, respRecords)
	})

	t.Run("Provider returns sanitized error", func(t *testing.T) {
		t.Parallel()

		mockLogger := zap.NewNop()
		mockProvider := mockprovider.NewMockProvider(ctrl)
		mockMetricsCollector := getTestMockMetricsCollector(ctrl)

		app := api.New(mockLogger, mockMetricsCollector, mockProvider)
		mockProvider.EXPECT().Records(gomock.Any()).Return(nil, fmt.Errorf("upstream sensitive token details")).Times(1)

		reqErr := httptest.NewRequest(http.MethodGet, "/records", nil)

		respErr, err := app.Test(reqErr)
		assert.NoError(t, err)
		assert.Equal(t, http.StatusInternalServerError, respErr.StatusCode)

		bodyBytes, readErr := io.ReadAll(respErr.Body)
		assert.NoError(t, readErr)
		assert.Equal(t, "failed to get records", string(bodyBytes))
		assert.NotContains(t, string(bodyBytes), "sensitive")
	})
}
