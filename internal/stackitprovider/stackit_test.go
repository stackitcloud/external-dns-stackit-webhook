package stackitprovider

import (
	"testing"

	stackitconfig "github.com/stackitcloud/stackit-sdk-go/core/config"
	"github.com/stretchr/testify/assert"
	"go.uber.org/zap"
	"sigs.k8s.io/external-dns/endpoint"
)

func TestNewStackitDNSProviderValidation(t *testing.T) {
	t.Parallel()

	t.Run("nil config returns error", func(t *testing.T) {
		t.Parallel()

		dnsProvider, err := NewStackitDNSProvider(zap.NewNop(), nil)
		assert.ErrorContains(t, err, "provider config")
		assert.Nil(t, dnsProvider)
	})

	t.Run("empty project id returns error", func(t *testing.T) {
		t.Parallel()

		dnsProvider, err := NewStackitDNSProvider(zap.NewNop(), &Config{
			ProjectId: "",
			Workers:   1,
		})
		assert.ErrorContains(t, err, "project id")
		assert.Nil(t, dnsProvider)
	})

	t.Run("non-positive workers returns error", func(t *testing.T) {
		t.Parallel()

		dnsProvider, err := NewStackitDNSProvider(zap.NewNop(), &Config{
			ProjectId: "1234",
			Workers:   0,
		})
		assert.ErrorContains(t, err, "workers")
		assert.Nil(t, dnsProvider)
	})

	t.Run("nil logger falls back to nop logger", func(t *testing.T) {
		t.Parallel()

		dnsProvider, err := NewStackitDNSProvider(
			nil,
			&Config{
				ProjectId:    "1234",
				DomainFilter: endpoint.DomainFilter{},
				Workers:      1,
			},
			stackitconfig.WithEndpoint("https://dns.api.stackit.cloud"),
			stackitconfig.WithToken("test-token"),
		)
		assert.NoError(t, err)
		assert.NotNil(t, dnsProvider)
	})
}
