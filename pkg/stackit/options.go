package stackit

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"time"

	stackitconfig "github.com/stackitcloud/stackit-sdk-go/core/config"
)

// ServiceAccountEmailEnv is the environment variable the STACKIT SDK (and the
// STACKIT pod identity webhook) uses to provide the service account email for
// workload identity federation.
const ServiceAccountEmailEnv = "STACKIT_SERVICE_ACCOUNT_EMAIL"

// AuthConfig holds the settings that determine how the webhook authenticates
// against the STACKIT API. Exactly one authentication method must be chosen:
// a static bearer token, a service account key file or workload identity
// federation.
type AuthConfig struct {
	// BaseURL is the STACKIT DNS API endpoint.
	BaseURL string
	// BearerToken is a static access token (token flow).
	BearerToken string
	// KeyPath is the path to a service account key file (key flow).
	KeyPath string
	// TokenURL overrides the token endpoint of the selected flow.
	TokenURL string

	// WorkloadIdentity enables workload identity federation: a short-lived
	// OIDC token issued to the workload (e.g. a projected Kubernetes service
	// account token) is exchanged for a STACKIT access token, so no long-lived
	// secret needs to be stored.
	WorkloadIdentity bool
	// ServiceAccountEmail is the STACKIT service account to impersonate with
	// workload identity federation. Falls back to STACKIT_SERVICE_ACCOUNT_EMAIL.
	ServiceAccountEmail string
	// FederatedTokenFile is the path to the OIDC token file. If empty, the SDK
	// uses STACKIT_FEDERATED_TOKEN_FILE or its default path
	// /var/run/secrets/stackit.cloud/serviceaccount/token. The file is re-read
	// on every token refresh, so rotation by the kubelet is supported.
	FederatedTokenFile string
}

// SetConfigOptions sets the default config options for the STACKIT
// client and determines which type of authorization to use. If no baseURL or
// not exactly one authentication method is given, the function returns an
// error.
func SetConfigOptions(cfg *AuthConfig) ([]stackitconfig.ConfigurationOption, error) {
	if cfg == nil {
		return nil, fmt.Errorf("auth config is required")
	}
	if len(cfg.BaseURL) == 0 {
		return nil, fmt.Errorf("base-url is required")
	}

	options := []stackitconfig.ConfigurationOption{
		stackitconfig.WithHTTPClient(&http.Client{
			Timeout: 10 * time.Second,
		}),
		stackitconfig.WithEndpoint(cfg.BaseURL),
	}

	bearerTokenSet := len(cfg.BearerToken) > 0
	keyPathSet := len(cfg.KeyPath) > 0

	methods := 0
	for _, set := range []bool{bearerTokenSet, keyPathSet, cfg.WorkloadIdentity} {
		if set {
			methods++
		}
	}
	if methods != 1 {
		return nil, fmt.Errorf("exactly one of auth-token, auth-key-path or auth-workload-identity is required")
	}

	switch {
	case bearerTokenSet:
		return append(options, stackitconfig.WithToken(cfg.BearerToken)), nil
	case cfg.WorkloadIdentity:
		return appendWorkloadIdentityOptions(options, cfg)
	default:
		if len(cfg.TokenURL) > 0 {
			options = append(options, stackitconfig.WithTokenEndpoint(cfg.TokenURL))
		}
		options = append(options, stackitconfig.WithBackgroundTokenRefresh(context.Background()))

		return append(options, stackitconfig.WithServiceAccountKeyPath(cfg.KeyPath)), nil
	}
}

func appendWorkloadIdentityOptions(
	options []stackitconfig.ConfigurationOption,
	cfg *AuthConfig,
) ([]stackitconfig.ConfigurationOption, error) {
	email := cfg.ServiceAccountEmail
	if email == "" {
		email = os.Getenv(ServiceAccountEmailEnv)
	}
	if email == "" {
		return nil, fmt.Errorf(
			"auth-service-account-email (or %s) is required for workload identity federation", ServiceAccountEmailEnv,
		)
	}

	options = append(options,
		stackitconfig.WithWorkloadIdentityFederationAuth(),
		stackitconfig.WithServiceAccountEmail(email),
	)

	if len(cfg.TokenURL) > 0 {
		// The federated token is a credential: never send it over plain text.
		if err := requireHTTPS(cfg.TokenURL); err != nil {
			return nil, fmt.Errorf("token-url: %w", err)
		}
		options = append(options, stackitconfig.WithTokenEndpoint(cfg.TokenURL))
	}

	if len(cfg.FederatedTokenFile) > 0 {
		options = append(options, stackitconfig.WithWorkloadIdentityFederationPath(cfg.FederatedTokenFile))
	}

	return append(options, stackitconfig.WithBackgroundTokenRefresh(context.Background())), nil
}

func requireHTTPS(rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("invalid URL: %w", err)
	}
	if u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("must be an absolute https URL, got %q", rawURL)
	}

	return nil
}
