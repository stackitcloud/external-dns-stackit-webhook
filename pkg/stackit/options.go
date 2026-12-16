package stackit

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	stackitconfig "github.com/stackitcloud/stackit-sdk-go/core/config"
)

const (
	// ServiceAccountEmailEnv is the environment variable used by the STACKIT SDK
	// and stackit-pod-identity-webhook to provide the service account email for WIF.
	ServiceAccountEmailEnv = "STACKIT_SERVICE_ACCOUNT_EMAIL"

	// FederatedTokenFileEnv is the environment variable used by the STACKIT SDK
	// and stackit-pod-identity-webhook to provide the projected OIDC token path for WIF.
	FederatedTokenFileEnv = "STACKIT_FEDERATED_TOKEN_FILE" //nolint:gosec // environment variable name, not a credential

	// TokenBaseURLEnv is the environment variable used by the STACKIT SDK
	// to override the token endpoint for Service Account key authentication.
	TokenBaseURLEnv = "STACKIT_TOKEN_BASEURL" //nolint:gosec // environment variable name, not a credential

	// IDPTokenEndpointEnv is the environment variable used by the STACKIT SDK
	// and stackit-pod-identity-webhook to override the OAuth2 token endpoint for WIF.
	IDPTokenEndpointEnv = "STACKIT_IDP_TOKEN_ENDPOINT" //nolint:gosec // environment variable name, not a credential

	// AllowedKeyPathPrefix is the required directory prefix for mounted service account key files.
	AllowedKeyPathPrefix = "/var/run/secrets/stackit/"

	// AllowedWIFTokenPathPrefix is the required directory prefix for projected WIF token files.
	AllowedWIFTokenPathPrefix = "/var/run/secrets/" //nolint:gosec // directory prefix, not a credential

	httpClientTimeout             = 15 * time.Second
	httpDialTimeout               = 5 * time.Second
	httpDialKeepAlive             = 30 * time.Second
	httpMaxIdleConns              = 100
	httpMaxIdleConnsPerHost       = 20
	httpIdleConnTimeout           = 90 * time.Second
	httpTLSHandshakeTimeout       = 5 * time.Second
	httpResponseHeaderTimeout     = 10 * time.Second
	httpExpectContinueTimeout     = 1 * time.Second
	saTokenPath                   = "/token"
	idpOAuthTokenPath             = "/oauth/v2/token" //nolint:gosec // OAuth2 token endpoint path, not a credential
	httpsScheme                   = "https"
	dnsAPIEndpointPattern         = `^dns\.api(\.[a-z0-9-]+)?(\.qa)?\.stackit\.cloud$`
	saTokenEndpointHostPattern    = `^service-account\.api(\.[a-z0-9-]+)?(\.qa)?\.stackit\.cloud$`
	accountsTokenEndpointHostPatt = `^accounts(\.qa)?\.stackit\.cloud$` //nolint:gosec // hostname validation regex, not a credential
)

var (
	dnsAPIHostRegex        = regexp.MustCompile(dnsAPIEndpointPattern)
	saTokenHostRegex       = regexp.MustCompile(saTokenEndpointHostPattern)
	accountsTokenHostRegex = regexp.MustCompile(accountsTokenEndpointHostPatt)
)

// AuthType identifies the explicitly selected authentication flow.
type AuthType int

const (
	// AuthTypeExplicitKey authenticates using a mounted STACKIT Service Account key JSON file.
	AuthTypeExplicitKey AuthType = iota
	// AuthTypeExplicitWIF authenticates using Workload Identity Federation (OIDC token exchange).
	AuthTypeExplicitWIF
)

// WebhookAuthConfig holds the endpoint and authentication settings for the STACKIT DNS API client.
// Exactly one authentication method must be selected: either KeyPath (Service Account key)
// or WIFEnabled (Workload Identity Federation).
type WebhookAuthConfig struct {
	BaseURL             string
	TokenURL            string
	KeyPath             string
	WIFEnabled          bool
	WIFTokenPath        string
	ServiceAccountEmail string
}

// SetConfigOptions validates cfg and returns the STACKIT SDK configuration options.
// The provided context controls the lifecycle of the SDK background token refresh loop.
func SetConfigOptions(ctx context.Context, cfg *WebhookAuthConfig) ([]stackitconfig.ConfigurationOption, error) {
	return setConfigOptionsWithEnv(ctx, cfg, os.Getenv)
}

func setConfigOptionsWithEnv(
	ctx context.Context,
	cfg *WebhookAuthConfig,
	lookupEnv func(string) string,
) ([]stackitconfig.ConfigurationOption, error) {
	if ctx == nil {
		return nil, fmt.Errorf("context is required")
	}
	if cfg == nil {
		return nil, fmt.Errorf("auth configuration is required")
	}

	normalizedBaseURL, err := validateBaseURL(cfg.BaseURL)
	if err != nil {
		return nil, err
	}

	authType, err := determineAuthType(cfg)
	if err != nil {
		return nil, err
	}

	options := []stackitconfig.ConfigurationOption{
		stackitconfig.WithHTTPClient(newHTTPClient()),
		stackitconfig.WithEndpoint(normalizedBaseURL),
	}

	switch authType {
	case AuthTypeExplicitKey:
		return appendServiceAccountKeyOptions(ctx, options, cfg, lookupEnv)
	case AuthTypeExplicitWIF:
		return appendWorkloadIdentityOptions(ctx, options, cfg, lookupEnv)
	}

	return nil, fmt.Errorf("unsupported authentication type: %d", authType)
}

func determineAuthType(cfg *WebhookAuthConfig) (AuthType, error) {
	keySet := len(cfg.KeyPath) > 0
	wifOptionSet := cfg.WIFEnabled || len(cfg.WIFTokenPath) > 0 || len(cfg.ServiceAccountEmail) > 0

	if keySet && wifOptionSet {
		return AuthTypeExplicitKey, fmt.Errorf(
			"ambiguous authentication configuration: auth-key-path and workload identity federation options are mutually exclusive",
		)
	}
	if !keySet && !wifOptionSet {
		return AuthTypeExplicitKey, fmt.Errorf(
			"authentication method is required: specify either auth-key-path or auth-wif",
		)
	}
	if !keySet && !cfg.WIFEnabled {
		return AuthTypeExplicitKey, fmt.Errorf(
			"auth-wif must be enabled when specifying auth-wif-token-path or auth-service-account-email",
		)
	}
	if keySet {
		return AuthTypeExplicitKey, nil
	}

	return AuthTypeExplicitWIF, nil
}

func resolveWithEnv(explicit, envVar string, lookupEnv func(string) string) string {
	if trimmed := strings.TrimSpace(explicit); trimmed != "" {
		return trimmed
	}

	return strings.TrimSpace(lookupEnv(envVar))
}

func appendServiceAccountKeyOptions(
	ctx context.Context,
	options []stackitconfig.ConfigurationOption,
	cfg *WebhookAuthConfig,
	lookupEnv func(string) string,
) ([]stackitconfig.ConfigurationOption, error) {
	keyPath, err := validateFilePath(cfg.KeyPath, AllowedKeyPathPrefix, "auth-key-path")
	if err != nil {
		return nil, err
	}

	if rawTokenURL := resolveWithEnv(cfg.TokenURL, TokenBaseURLEnv, lookupEnv); rawTokenURL != "" {
		tokenURL, tokenErr := validateSATokenURL(rawTokenURL)
		if tokenErr != nil {
			return nil, tokenErr
		}
		options = append(options, stackitconfig.WithTokenEndpoint(tokenURL))
	}

	options = append(
		options,
		stackitconfig.WithServiceAccountKeyPath(keyPath),
		stackitconfig.WithBackgroundTokenRefresh(ctx),
	)

	return options, nil
}

func appendWorkloadIdentityOptions(
	ctx context.Context,
	options []stackitconfig.ConfigurationOption,
	cfg *WebhookAuthConfig,
	lookupEnv func(string) string,
) ([]stackitconfig.ConfigurationOption, error) {
	email := resolveWithEnv(cfg.ServiceAccountEmail, ServiceAccountEmailEnv, lookupEnv)
	if email == "" {
		return nil, fmt.Errorf(
			"auth-service-account-email (or %s) is required for workload identity federation",
			ServiceAccountEmailEnv,
		)
	}

	options = append(
		options,
		stackitconfig.WithWorkloadIdentityFederationAuth(),
		stackitconfig.WithServiceAccountEmail(email),
	)

	if tokenPath := resolveWithEnv(cfg.WIFTokenPath, FederatedTokenFileEnv, lookupEnv); tokenPath != "" {
		validatedTokenPath, err := validateFilePath(tokenPath, AllowedWIFTokenPathPrefix, "auth-wif-token-path")
		if err != nil {
			return nil, err
		}
		options = append(options, stackitconfig.WithWorkloadIdentityFederationPath(validatedTokenPath))
	}

	if rawTokenURL := resolveWithEnv(cfg.TokenURL, IDPTokenEndpointEnv, lookupEnv); rawTokenURL != "" {
		tokenURL, err := validateWIFTokenURL(rawTokenURL)
		if err != nil {
			return nil, err
		}
		options = append(options, stackitconfig.WithTokenEndpoint(tokenURL))
	}

	options = append(options, stackitconfig.WithBackgroundTokenRefresh(ctx))

	return options, nil
}

func parseStrictHTTPSURL(rawURL, flagName string) (*url.URL, error) {
	if strings.TrimSpace(rawURL) == "" {
		return nil, fmt.Errorf("%s is required", flagName)
	}

	parsed, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("invalid %s: %w", flagName, err)
	}
	if parsed.Scheme != httpsScheme || parsed.Hostname() == "" {
		return nil, fmt.Errorf("invalid %s: must be an absolute https URL", flagName)
	}
	if parsed.User != nil {
		return nil, fmt.Errorf("invalid %s: embedded credentials are not allowed", flagName)
	}
	if parsed.Port() != "" {
		return nil, fmt.Errorf("invalid %s: custom ports are not allowed", flagName)
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, fmt.Errorf("invalid %s: query parameters and fragments are not allowed", flagName)
	}

	return parsed, nil
}

func formatHTTPSURL(host, path string) string {
	return httpsScheme + "://" + host + path
}

func validateBaseURL(rawURL string) (string, error) {
	parsed, err := parseStrictHTTPSURL(rawURL, "base-url")
	if err != nil {
		return "", err
	}
	if parsed.Path != "" && parsed.Path != "/" {
		return "", fmt.Errorf("invalid base-url: unexpected path %q", parsed.Path)
	}

	host := strings.ToLower(parsed.Hostname())
	if !dnsAPIHostRegex.MatchString(host) {
		return "", fmt.Errorf(
			"invalid base-url host %q: must be an official STACKIT DNS API endpoint (e.g. https://dns.api.stackit.cloud)",
			host,
		)
	}

	return formatHTTPSURL(host, ""), nil
}

func validateSATokenURL(rawURL string) (string, error) {
	parsed, err := parseStrictHTTPSURL(rawURL, "token-url")
	if err != nil {
		return "", err
	}

	host := strings.ToLower(parsed.Hostname())
	switch {
	case saTokenHostRegex.MatchString(host) && parsed.Path == saTokenPath:
		return formatHTTPSURL(host, saTokenPath), nil
	case accountsTokenHostRegex.MatchString(host) && parsed.Path == idpOAuthTokenPath:
		return formatHTTPSURL(host, idpOAuthTokenPath), nil
	default:
		return "", fmt.Errorf(
			"invalid token-url %q: must be an official STACKIT token endpoint (e.g. https://service-account.api.stackit.cloud/token or https://accounts.stackit.cloud/oauth/v2/token)",
			rawURL,
		)
	}
}

func validateWIFTokenURL(rawURL string) (string, error) {
	parsed, err := parseStrictHTTPSURL(rawURL, "token-url")
	if err != nil {
		return "", err
	}

	host := strings.ToLower(parsed.Hostname())
	if !accountsTokenHostRegex.MatchString(host) || parsed.Path != idpOAuthTokenPath {
		return "", fmt.Errorf(
			"invalid token-url %q for workload identity federation: must be an official STACKIT accounts token endpoint (e.g. https://accounts.stackit.cloud/oauth/v2/token)",
			rawURL,
		)
	}

	return formatHTTPSURL(host, idpOAuthTokenPath), nil
}

func validateFilePath(rawPath, requiredPrefix, flagName string) (string, error) {
	if !filepath.IsAbs(rawPath) {
		return "", fmt.Errorf("invalid %s: must be an absolute path under %s", flagName, requiredPrefix)
	}
	if strings.HasSuffix(rawPath, "/") {
		return "", fmt.Errorf("invalid %s: must reference a file, not a directory", flagName)
	}

	cleanPath := filepath.Clean(rawPath)
	if cleanPath != rawPath {
		return "", fmt.Errorf("invalid %s: path must be clean and cannot contain traversal segments", flagName)
	}
	if !strings.HasPrefix(cleanPath, requiredPrefix) || len(cleanPath) <= len(requiredPrefix) {
		return "", fmt.Errorf("invalid %s: file must reside under %s", flagName, requiredPrefix)
	}

	return cleanPath, nil
}

// newHTTPClient creates an isolated HTTP client with explicit timeouts,
// bounded connection pooling, and TLS 1.2+ enforcement.
func newHTTPClient() *http.Client {
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   httpDialTimeout,
			KeepAlive: httpDialKeepAlive,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          httpMaxIdleConns,
		MaxIdleConnsPerHost:   httpMaxIdleConnsPerHost,
		IdleConnTimeout:       httpIdleConnTimeout,
		TLSHandshakeTimeout:   httpTLSHandshakeTimeout,
		ResponseHeaderTimeout: httpResponseHeaderTimeout,
		ExpectContinueTimeout: httpExpectContinueTimeout,
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
		},
	}

	return &http.Client{
		Timeout:   httpClientTimeout,
		Transport: transport,
	}
}
