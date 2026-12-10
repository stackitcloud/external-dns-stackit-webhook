package stackit

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

const baseURL = "https://example.com"

func TestMissingBaseURL(t *testing.T) {
	t.Parallel()

	options, err := SetConfigOptions(&AuthConfig{})
	assert.ErrorContains(t, err, "base-url")
	assert.Nil(t, options)
}

func TestAuthMethodSelection(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		cfg  AuthConfig
	}{
		{"none set", AuthConfig{BaseURL: baseURL}},
		{"token and key", AuthConfig{BaseURL: baseURL, BearerToken: "token", KeyPath: "key/path"}},
		{"token and workload identity", AuthConfig{BaseURL: baseURL, BearerToken: "token", WorkloadIdentity: true}},
		{"key and workload identity", AuthConfig{BaseURL: baseURL, KeyPath: "key/path", WorkloadIdentity: true}},
		{"all set", AuthConfig{BaseURL: baseURL, BearerToken: "token", KeyPath: "key/path", WorkloadIdentity: true}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			options, err := SetConfigOptions(&tt.cfg)
			assert.ErrorContains(t, err, "exactly one of auth-token, auth-key-path or auth-workload-identity")
			assert.Nil(t, options)
		})
	}
}

func TestBearerTokenSet(t *testing.T) {
	t.Parallel()

	options, err := SetConfigOptions(&AuthConfig{BaseURL: baseURL, BearerToken: "token"})
	assert.NoError(t, err)
	assert.Len(t, options, 3)
}

func TestKeyPathSet(t *testing.T) {
	t.Parallel()

	options, err := SetConfigOptions(&AuthConfig{BaseURL: baseURL, KeyPath: "key/path"})
	assert.NoError(t, err)
	assert.Len(t, options, 4)
}

func TestKeyPathAndURLSet(t *testing.T) {
	t.Parallel()

	options, err := SetConfigOptions(&AuthConfig{
		BaseURL:  baseURL,
		KeyPath:  "key/path",
		TokenURL: "https://alternative.url.stackit.cloud/token",
	})
	assert.NoError(t, err)
	assert.Len(t, options, 5)
}

// Tests touching the environment must not run in parallel.

func TestWorkloadIdentityMissingEmail(t *testing.T) {
	t.Setenv(ServiceAccountEmailEnv, "")

	options, err := SetConfigOptions(&AuthConfig{BaseURL: baseURL, WorkloadIdentity: true})
	assert.ErrorContains(t, err, "auth-service-account-email")
	assert.Nil(t, options)
}

func TestWorkloadIdentityEmailFromEnv(t *testing.T) {
	t.Setenv(ServiceAccountEmailEnv, "sa@sa.stackit.cloud")

	options, err := SetConfigOptions(&AuthConfig{BaseURL: baseURL, WorkloadIdentity: true})
	assert.NoError(t, err)
	// http client, endpoint, wif, email, background refresh
	assert.Len(t, options, 5)
}

func TestWorkloadIdentityAllOptions(t *testing.T) {
	t.Setenv(ServiceAccountEmailEnv, "")

	options, err := SetConfigOptions(&AuthConfig{
		BaseURL:             baseURL,
		WorkloadIdentity:    true,
		ServiceAccountEmail: "sa@sa.stackit.cloud",
		TokenURL:            "https://accounts.example.cloud/oauth/v2/token",
		FederatedTokenFile:  "/var/run/secrets/stackit.cloud/serviceaccount/token",
	})
	assert.NoError(t, err)
	assert.Len(t, options, 7)
}

func TestWorkloadIdentityRejectsInsecureTokenURL(t *testing.T) {
	t.Setenv(ServiceAccountEmailEnv, "")

	for _, tokenURL := range []string{"http://accounts.stackit.cloud/oauth/v2/token", "accounts.stackit.cloud", "https://"} {
		options, err := SetConfigOptions(&AuthConfig{
			BaseURL:             baseURL,
			WorkloadIdentity:    true,
			ServiceAccountEmail: "sa@sa.stackit.cloud",
			TokenURL:            tokenURL,
		})
		assert.ErrorContains(t, err, "https", tokenURL)
		assert.Nil(t, options, tokenURL)
	}
}
