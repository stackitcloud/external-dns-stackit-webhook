package stackitprovider

import (
	"fmt"
	"strings"

	stackitconfig "github.com/stackitcloud/stackit-sdk-go/core/config"
	stackitdnsclient "github.com/stackitcloud/stackit-sdk-go/services/dns/v1api"
	"go.uber.org/zap"
	"sigs.k8s.io/external-dns/endpoint"
	"sigs.k8s.io/external-dns/provider"
)

// StackitDNSProvider implements the DNS stackitprovider for STACKIT DNS.
type StackitDNSProvider struct {
	provider.BaseProvider
	projectId          string
	domainFilter       endpoint.DomainFilter
	dryRun             bool
	workers            int
	logger             *zap.Logger
	apiClient          *stackitdnsclient.APIClient
	zoneFetcherClient  *zoneFetcher
	rrSetFetcherClient *rrSetFetcher
}

// NewStackitDNSProvider creates a new STACKIT DNS stackitprovider.
func NewStackitDNSProvider(
	logger *zap.Logger,
	providerConfig *Config,
	stackitConfig ...stackitconfig.ConfigurationOption,
) (*StackitDNSProvider, error) {
	if logger == nil {
		logger = zap.NewNop()
	}
	if providerConfig == nil {
		return nil, fmt.Errorf("provider config is required")
	}
	if strings.TrimSpace(providerConfig.ProjectId) == "" {
		return nil, fmt.Errorf("project id is required")
	}
	if providerConfig.Workers < 1 {
		return nil, fmt.Errorf("workers must be at least 1, got %d", providerConfig.Workers)
	}

	apiClient, err := stackitdnsclient.NewAPIClient(stackitConfig...)
	if err != nil {
		return nil, err
	}

	dnsProvider := &StackitDNSProvider{
		apiClient:          apiClient,
		domainFilter:       providerConfig.DomainFilter,
		dryRun:             providerConfig.DryRun,
		projectId:          providerConfig.ProjectId,
		workers:            providerConfig.Workers,
		logger:             logger,
		zoneFetcherClient:  newZoneFetcher(apiClient, providerConfig.DomainFilter, providerConfig.ProjectId),
		rrSetFetcherClient: newRRSetFetcher(apiClient, providerConfig.DomainFilter, providerConfig.ProjectId, logger),
	}

	return dnsProvider, nil
}
