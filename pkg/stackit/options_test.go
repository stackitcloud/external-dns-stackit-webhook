package stackit

import (
	"context"
	"crypto/tls"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testBaseURL      = "https://dns.api.stackit.cloud"
	testKeyPath      = "/var/run/secrets/stackit/sa.json"
	testWIFTokenPath = "/var/run/secrets/stackit.cloud/serviceaccount/token"
	testSAEmail      = "external-dns@sa.stackit.cloud"
)

func noEnv(string) string {
	return ""
}

func TestNilInputs(t *testing.T) {
	t.Parallel()

	t.Run("nil context", func(t *testing.T) {
		t.Parallel()

		//nolint:staticcheck // intentionally testing nil context guard
		options, err := SetConfigOptions(nil, &WebhookAuthConfig{
			BaseURL: testBaseURL,
			KeyPath: testKeyPath,
		})
		assert.ErrorContains(t, err, "context")
		assert.Nil(t, options)
	})

	t.Run("nil config", func(t *testing.T) {
		t.Parallel()

		options, err := SetConfigOptions(context.Background(), nil)
		assert.ErrorContains(t, err, "auth configuration")
		assert.Nil(t, options)
	})
}

func TestBaseURLValidationValid(t *testing.T) {
	t.Parallel()

	validURLs := []string{
		"https://dns.api.stackit.cloud",
		"https://dns.api.stackit.cloud/",
		"https://dns.api.eu01.stackit.cloud",
		"https://dns.api.qa.stackit.cloud",
		"https://dns.api.eu01.qa.stackit.cloud",
		"https://DNS.API.EU01.STACKIT.CLOUD",
	}

	for _, rawURL := range validURLs {
		t.Run(rawURL, func(t *testing.T) {
			t.Parallel()

			options, err := SetConfigOptions(context.Background(), &WebhookAuthConfig{
				BaseURL: rawURL,
				KeyPath: testKeyPath,
			})
			assert.NoError(t, err)
			assert.Len(t, options, 4)
		})
	}
}

func TestBaseURLValidationInvalid(t *testing.T) {
	t.Parallel()

	invalidURLs := []struct {
		name    string
		url     string
		wantErr string
	}{
		{"empty", "", "base-url is required"},
		{"http scheme", "http://dns.api.stackit.cloud", "absolute https URL"},
		{"untrusted host", "https://example.com", "official STACKIT DNS API endpoint"},
		{"suffix attack", "https://dns.api.stackit.cloud.evil.com", "official STACKIT DNS API endpoint"},
		{"prefix attack", "https://evil.dns.api.stackit.cloud", "official STACKIT DNS API endpoint"},
		{"embedded credentials", "https://user:pass@dns.api.stackit.cloud", "embedded credentials"},
		{"custom port", "https://dns.api.stackit.cloud:8443", "custom ports"},
		{"unexpected path", "https://dns.api.stackit.cloud/v1", "unexpected path"},
		{"query string", "https://dns.api.stackit.cloud?foo=bar", "query parameters"},
		{"fragment", "https://dns.api.stackit.cloud#frag", "fragments"},
	}

	for _, tt := range invalidURLs {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			options, err := setConfigOptionsWithEnv(context.Background(), &WebhookAuthConfig{
				BaseURL: tt.url,
				KeyPath: testKeyPath,
			}, noEnv)
			assert.ErrorContains(t, err, tt.wantErr)
			assert.Nil(t, options)
		})
	}
}

func TestAuthMethodSelection(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		cfg     WebhookAuthConfig
		wantErr string
	}{
		{
			name:    "no auth method specified",
			cfg:     WebhookAuthConfig{BaseURL: testBaseURL},
			wantErr: "authentication method is required",
		},
		{
			name: "key path and WIF enabled",
			cfg: WebhookAuthConfig{
				BaseURL:    testBaseURL,
				KeyPath:    testKeyPath,
				WIFEnabled: true,
			},
			wantErr: "mutually exclusive",
		},
		{
			name: "key path and WIF token path",
			cfg: WebhookAuthConfig{
				BaseURL:      testBaseURL,
				KeyPath:      testKeyPath,
				WIFTokenPath: testWIFTokenPath,
			},
			wantErr: "mutually exclusive",
		},
		{
			name: "key path and WIF email",
			cfg: WebhookAuthConfig{
				BaseURL:             testBaseURL,
				KeyPath:             testKeyPath,
				ServiceAccountEmail: testSAEmail,
			},
			wantErr: "mutually exclusive",
		},
		{
			name: "WIF token path without auth-wif",
			cfg: WebhookAuthConfig{
				BaseURL:      testBaseURL,
				WIFTokenPath: testWIFTokenPath,
			},
			wantErr: "auth-wif must be enabled",
		},
		{
			name: "WIF email without auth-wif",
			cfg: WebhookAuthConfig{
				BaseURL:             testBaseURL,
				ServiceAccountEmail: testSAEmail,
			},
			wantErr: "auth-wif must be enabled",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			options, err := setConfigOptionsWithEnv(context.Background(), &tt.cfg, noEnv)
			assert.ErrorContains(t, err, tt.wantErr)
			assert.Nil(t, options)
		})
	}
}

func TestServiceAccountKeyAuthTokenURLs(t *testing.T) {
	t.Parallel()

	validTokenURLs := []string{
		"https://service-account.api.stackit.cloud/token",
		"https://service-account.api.eu01.stackit.cloud/token",
		"https://service-account.api.qa.stackit.cloud/token",
		"https://service-account.api.eu01.qa.stackit.cloud/token",
		"https://accounts.stackit.cloud/oauth/v2/token",
		"https://accounts.qa.stackit.cloud/oauth/v2/token",
	}

	for _, tokenURL := range validTokenURLs {
		t.Run("valid_"+tokenURL, func(t *testing.T) {
			t.Parallel()

			options, err := setConfigOptionsWithEnv(context.Background(), &WebhookAuthConfig{
				BaseURL:  testBaseURL,
				KeyPath:  testKeyPath,
				TokenURL: tokenURL,
			}, noEnv)
			assert.NoError(t, err)
			assert.Len(t, options, 5)
		})
	}

	invalidTokenURLs := []string{
		"http://service-account.api.stackit.cloud/token",
		"https://evil.example.com/token",
		"https://service-account.api.stackit.cloud/wrong-path",
		"https://service-account.api.stackit.cloud:8443/token",
		"https://service-account.api.stackit.cloud/token?foo=bar",
		"https://accounts.stackit.cloud/token",
	}

	for _, tokenURL := range invalidTokenURLs {
		t.Run("invalid_"+tokenURL, func(t *testing.T) {
			t.Parallel()

			options, err := setConfigOptionsWithEnv(context.Background(), &WebhookAuthConfig{
				BaseURL:  testBaseURL,
				KeyPath:  testKeyPath,
				TokenURL: tokenURL,
			}, noEnv)
			assert.ErrorContains(t, err, "token-url")
			assert.Nil(t, options)
		})
	}
}

func TestServiceAccountKeyPathValidation(t *testing.T) {
	t.Parallel()

	invalidKeyPaths := []string{
		"sa.json",
		"/etc/passwd",
		"/var/run/secrets/sa.json",
		"/var/run/secrets/stackit/",
		"/var/run/secrets/stackit/../other/sa.json",
		"/var/run/secrets/stackit//sa.json",
	}

	for _, keyPath := range invalidKeyPaths {
		t.Run(keyPath, func(t *testing.T) {
			t.Parallel()

			options, err := setConfigOptionsWithEnv(context.Background(), &WebhookAuthConfig{
				BaseURL: testBaseURL,
				KeyPath: keyPath,
			}, noEnv)
			assert.ErrorContains(t, err, "auth-key-path")
			assert.Nil(t, options)
		})
	}
}

func TestWorkloadIdentityAuthValid(t *testing.T) {
	t.Parallel()

	t.Run("service account email from environment", func(t *testing.T) {
		t.Parallel()

		env := func(key string) string {
			if key == ServiceAccountEmailEnv {
				return testSAEmail
			}

			return ""
		}

		options, err := setConfigOptionsWithEnv(context.Background(), &WebhookAuthConfig{
			BaseURL:    testBaseURL,
			WIFEnabled: true,
		}, env)
		assert.NoError(t, err)
		assert.Len(t, options, 5)
	})

	t.Run("all WIF options with production accounts endpoint", func(t *testing.T) {
		t.Parallel()

		options, err := setConfigOptionsWithEnv(context.Background(), &WebhookAuthConfig{
			BaseURL:             testBaseURL,
			WIFEnabled:          true,
			ServiceAccountEmail: testSAEmail,
			WIFTokenPath:        testWIFTokenPath,
			TokenURL:            "https://accounts.stackit.cloud/oauth/v2/token",
		}, noEnv)
		assert.NoError(t, err)
		assert.Len(t, options, 7)
	})

	t.Run("WIF with QA accounts token endpoint", func(t *testing.T) {
		t.Parallel()

		options, err := setConfigOptionsWithEnv(context.Background(), &WebhookAuthConfig{
			BaseURL:             "https://dns.api.qa.stackit.cloud",
			WIFEnabled:          true,
			ServiceAccountEmail: testSAEmail,
			TokenURL:            "https://accounts.qa.stackit.cloud/oauth/v2/token",
		}, noEnv)
		assert.NoError(t, err)
		assert.Len(t, options, 6)
	})
}

func TestWorkloadIdentityAuthErrors(t *testing.T) {
	t.Parallel()

	t.Run("missing service account email", func(t *testing.T) {
		t.Parallel()

		options, err := setConfigOptionsWithEnv(context.Background(), &WebhookAuthConfig{
			BaseURL:    testBaseURL,
			WIFEnabled: true,
		}, noEnv)
		assert.ErrorContains(t, err, "auth-service-account-email")
		assert.Nil(t, options)
	})

	t.Run("rejects non-accounts token URL", func(t *testing.T) {
		t.Parallel()

		for _, tokenURL := range []string{
			"http://accounts.stackit.cloud/oauth/v2/token",
			"https://service-account.api.stackit.cloud/token",
			"https://evil.example.com/oauth/v2/token",
			"https://accounts.stackit.cloud/wrong",
		} {
			options, err := setConfigOptionsWithEnv(context.Background(), &WebhookAuthConfig{
				BaseURL:             testBaseURL,
				WIFEnabled:          true,
				ServiceAccountEmail: testSAEmail,
				TokenURL:            tokenURL,
			}, noEnv)
			assert.ErrorContains(t, err, "token-url")
			assert.Nil(t, options)
		}
	})

	t.Run("rejects invalid token file paths", func(t *testing.T) {
		t.Parallel()

		for _, tokenPath := range []string{
			"token",
			"/tmp/token",
			"/var/run/secrets/",
			"/var/run/secrets/../etc/passwd",
		} {
			options, err := setConfigOptionsWithEnv(context.Background(), &WebhookAuthConfig{
				BaseURL:             testBaseURL,
				WIFEnabled:          true,
				ServiceAccountEmail: testSAEmail,
				WIFTokenPath:        tokenPath,
			}, noEnv)
			assert.ErrorContains(t, err, "auth-wif-token-path")
			assert.Nil(t, options)
		}
	})
}

func TestWorkloadIdentityTokenPathFromEnv(t *testing.T) {
	t.Parallel()

	t.Run("accepts valid STACKIT_FEDERATED_TOKEN_FILE from environment", func(t *testing.T) {
		t.Parallel()

		env := func(key string) string {
			switch key {
			case ServiceAccountEmailEnv:
				return testSAEmail
			case FederatedTokenFileEnv:
				return testWIFTokenPath
			default:
				return ""
			}
		}

		options, err := setConfigOptionsWithEnv(context.Background(), &WebhookAuthConfig{
			BaseURL:    testBaseURL,
			WIFEnabled: true,
		}, env)
		assert.NoError(t, err)
		assert.Len(t, options, 6)
	})

	t.Run("rejects invalid STACKIT_FEDERATED_TOKEN_FILE from environment", func(t *testing.T) {
		t.Parallel()

		env := func(key string) string {
			switch key {
			case ServiceAccountEmailEnv:
				return testSAEmail
			case FederatedTokenFileEnv:
				return "/etc/passwd"
			default:
				return ""
			}
		}

		options, err := setConfigOptionsWithEnv(context.Background(), &WebhookAuthConfig{
			BaseURL:    testBaseURL,
			WIFEnabled: true,
		}, env)
		assert.ErrorContains(t, err, "auth-wif-token-path")
		assert.Nil(t, options)
	})
}

func TestSATokenURLValidationFromEnv(t *testing.T) {
	t.Parallel()

	t.Run("accepts valid STACKIT_TOKEN_BASEURL for SA key", func(t *testing.T) {
		t.Parallel()

		env := func(key string) string {
			if key == TokenBaseURLEnv {
				return "https://service-account.api.qa.stackit.cloud/token"
			}

			return ""
		}

		options, err := setConfigOptionsWithEnv(context.Background(), &WebhookAuthConfig{
			BaseURL: testBaseURL,
			KeyPath: testKeyPath,
		}, env)
		assert.NoError(t, err)
		assert.Len(t, options, 5)
	})

	t.Run("rejects untrusted STACKIT_TOKEN_BASEURL for SA key", func(t *testing.T) {
		t.Parallel()

		env := func(key string) string {
			if key == TokenBaseURLEnv {
				return "https://evil.example.com/token"
			}

			return ""
		}

		options, err := setConfigOptionsWithEnv(context.Background(), &WebhookAuthConfig{
			BaseURL: testBaseURL,
			KeyPath: testKeyPath,
		}, env)
		assert.ErrorContains(t, err, "token-url")
		assert.Nil(t, options)
	})
}

func TestWIFTokenURLValidationFromEnv(t *testing.T) {
	t.Parallel()

	t.Run("accepts valid STACKIT_IDP_TOKEN_ENDPOINT for WIF", func(t *testing.T) {
		t.Parallel()

		env := func(key string) string {
			switch key {
			case ServiceAccountEmailEnv:
				return testSAEmail
			case IDPTokenEndpointEnv:
				return "https://accounts.qa.stackit.cloud/oauth/v2/token"
			default:
				return ""
			}
		}

		options, err := setConfigOptionsWithEnv(context.Background(), &WebhookAuthConfig{
			BaseURL:    testBaseURL,
			WIFEnabled: true,
		}, env)
		assert.NoError(t, err)
		assert.Len(t, options, 6)
	})

	t.Run("rejects untrusted STACKIT_IDP_TOKEN_ENDPOINT for WIF", func(t *testing.T) {
		t.Parallel()

		env := func(key string) string {
			switch key {
			case ServiceAccountEmailEnv:
				return testSAEmail
			case IDPTokenEndpointEnv:
				return "https://evil.example.com/oauth/v2/token"
			default:
				return ""
			}
		}

		options, err := setConfigOptionsWithEnv(context.Background(), &WebhookAuthConfig{
			BaseURL:    testBaseURL,
			WIFEnabled: true,
		}, env)
		assert.ErrorContains(t, err, "token-url")
		assert.Nil(t, options)
	})
}

func TestNewHTTPClientIsolationAndHardening(t *testing.T) {
	t.Parallel()

	client1 := newHTTPClient()
	client2 := newHTTPClient()

	require.NotNil(t, client1)
	require.NotNil(t, client2)
	assert.Equal(t, httpClientTimeout, client1.Timeout)
	assert.NotSame(t, http.DefaultTransport, client1.Transport)
	assert.NotSame(t, client1.Transport, client2.Transport)

	transport, ok := client1.Transport.(*http.Transport)
	require.True(t, ok)
	assert.Equal(t, httpMaxIdleConns, transport.MaxIdleConns)
	assert.Equal(t, httpMaxIdleConnsPerHost, transport.MaxIdleConnsPerHost)
	assert.Equal(t, httpIdleConnTimeout, transport.IdleConnTimeout)
	assert.Equal(t, httpTLSHandshakeTimeout, transport.TLSHandshakeTimeout)
	assert.Equal(t, httpResponseHeaderTimeout, transport.ResponseHeaderTimeout)
	require.NotNil(t, transport.TLSClientConfig)
	assert.Equal(t, uint16(tls.VersionTLS12), transport.TLSClientConfig.MinVersion)
}
