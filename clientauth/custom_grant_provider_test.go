package clientauth_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"golang.org/x/oauth2"
	"gotest.tools/v3/assert"

	"go.artefactual.dev/tools/clientauth"
)

func TestOIDCCustomGrantProviderAccessToken(t *testing.T) {
	t.Parallel()

	type test struct {
		name       string
		responses  []tokenResponse
		calls      int
		wantTokens []string
		wantErr    string
	}

	for _, tc := range []test{
		{
			name: "Caches token without expiry",
			responses: []tokenResponse{
				{statusCode: http.StatusOK, accessToken: "token-1"},
			},
			calls:      2,
			wantTokens: []string{"token-1", "token-1"},
		},
		{
			name: "Refreshes token that is within leeway window",
			responses: []tokenResponse{
				{statusCode: http.StatusOK, accessToken: "token-1", expiresIn: 1},
				{statusCode: http.StatusOK, accessToken: "token-2", expiresIn: 3600},
			},
			calls:      2,
			wantTokens: []string{"token-1", "token-2"},
		},
		{
			name: "Retries transient token endpoint failures",
			responses: []tokenResponse{
				// RetryMaxAttempts is 3.
				{statusCode: http.StatusBadGateway},
				{statusCode: http.StatusBadGateway},
				{statusCode: http.StatusOK, accessToken: "token-ok", expiresIn: 3600},
			},
			calls:      1,
			wantTokens: []string{"token-ok"},
		},
		{
			name: "Returns error after retry attempts are exhausted",
			responses: []tokenResponse{
				// RetryMaxAttempts is 3.
				{statusCode: http.StatusBadGateway},
				{statusCode: http.StatusBadGateway},
				{statusCode: http.StatusBadGateway},
				{statusCode: http.StatusOK, accessToken: "token-ok", expiresIn: 3600},
			},
			calls:   1,
			wantErr: "request OIDC token: oauth2: cannot fetch token: 502 Bad Gateway",
		},
		{
			name: "Returns error if token endpoint returns an empty token",
			responses: []tokenResponse{
				// RetryMaxAttempts is 3.
				{statusCode: http.StatusOK, accessToken: ""},
				{statusCode: http.StatusOK, accessToken: ""},
				{statusCode: http.StatusOK, accessToken: ""},
				{statusCode: http.StatusOK, accessToken: "token-ok", expiresIn: 3600},
			},
			calls:   1,
			wantErr: "request OIDC token: oauth2: server response missing access_token",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			srv := tokenServer(t, tc.responses)

			cfg := clientauth.OIDCCustomGrantAccessTokenProviderConfig{
				TokenURL:                srv.URL,
				GrantType:               "ad",
				ClientID:                "client-id",
				ClientSecret:            "client-secret",
				RetryMaxAttempts:        3,
				RetryInitialInterval:    time.Microsecond,
				RetryMaxInterval:        time.Microsecond,
				RetryBackoffCoefficient: 1.0,
				TokenExpiryLeeway:       30 * time.Second,

				// Set [oauth2.AuthStyleInHeader] explicitly to avoid the double
				// token requests sent by [oauth2.AuthStyleAutoDetect].
				AuthStyle: oauth2.AuthStyleInHeader,
			}

			provider, err := clientauth.NewOIDCCustomGrantAccessTokenProvider(t.Context(), cfg)
			assert.NilError(t, err)

			var tokens []string
			for range tc.calls {
				token, err := provider.AccessToken(t.Context())
				if tc.wantErr != "" {
					assert.ErrorContains(t, err, tc.wantErr)
					return
				}

				assert.NilError(t, err)
				tokens = append(tokens, token)
			}

			assert.DeepEqual(t, tokens, tc.wantTokens)
		})
	}
}

func TestOIDCCustomGrantProviderAccessTokenRequest(t *testing.T) {
	t.Parallel()

	type request struct {
		form      url.Values
		basicUser string
		basicPass string
		hasBasic  bool
	}

	tests := []struct {
		name  string
		cfg   clientauth.OIDCCustomGrantAccessTokenProviderConfig
		check func(t *testing.T, r request)
	}{
		{
			name: "Sends custom grant request with basic auth and user/pass",
			cfg: clientauth.OIDCCustomGrantAccessTokenProviderConfig{
				GrantType:    "ad",
				ClientID:     "client-id",
				ClientSecret: "client-secret",
				EndpointParams: url.Values{
					"username": {"user"},
					"password": {"pass"},
				},
				AuthStyle:        oauth2.AuthStyleInHeader,
				RetryMaxAttempts: 1,
			},
			check: func(t *testing.T, r request) {
				assert.Assert(t, r.hasBasic)
				assert.Equal(t, r.basicUser, "client-id")
				assert.Equal(t, r.basicPass, "client-secret")
				assert.Equal(t, r.form.Get("grant_type"), "ad")
				assert.Equal(t, r.form.Get("username"), "user")
				assert.Equal(t, r.form.Get("password"), "pass")
			},
		},
		{
			name: "Sends audience and scopes",
			cfg: clientauth.OIDCCustomGrantAccessTokenProviderConfig{
				GrantType:        "ad",
				ClientID:         "client-id",
				ClientSecret:     "client-secret",
				Audience:         "my-api",
				Scopes:           []string{"a", "b"},
				RetryMaxAttempts: 1,
			},
			check: func(t *testing.T, r request) {
				assert.Equal(t, r.form.Get("audience"), "my-api")
				assert.Equal(t, r.form.Get("scope"), "a b")
			},
		},
		{
			name: "Audience and GrantType take precedence over endpoint params",
			cfg: clientauth.OIDCCustomGrantAccessTokenProviderConfig{
				GrantType:    "ad",
				ClientID:     "client-id",
				ClientSecret: "client-secret",
				Audience:     "my-api",
				EndpointParams: url.Values{
					"audience":   {"other-api"},
					"grant_type": {"other"},
				},
				RetryMaxAttempts: 1,
			},
			check: func(t *testing.T, r request) {
				assert.DeepEqual(t, r.form["audience"], []string{"my-api"})
				assert.DeepEqual(t, r.form["grant_type"], []string{"ad"})
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var got request
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.NilError(t, r.ParseForm())
				got.form = r.PostForm
				got.basicUser, got.basicPass, got.hasBasic = r.BasicAuth()
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"token_type":   "Bearer",
					"access_token": "tok",
					"expires_in":   3600,
				})
			}))
			t.Cleanup(srv.Close)

			cfg := tc.cfg
			cfg.TokenURL = srv.URL

			provider, err := clientauth.NewOIDCCustomGrantAccessTokenProvider(t.Context(), cfg)
			assert.NilError(t, err)

			token, err := provider.AccessToken(t.Context())
			assert.NilError(t, err)
			assert.Equal(t, token, "tok")

			tc.check(t, got)
		})
	}
}

func TestNewOIDCCustomGrantDoesNotMutateEndpointParams(t *testing.T) {
	t.Parallel()

	srv := tokenServer(t, []tokenResponse{
		{statusCode: http.StatusOK, accessToken: "tok"},
	})

	params := url.Values{"username": {"user"}}
	cfg := clientauth.OIDCCustomGrantAccessTokenProviderConfig{
		TokenURL:       srv.URL,
		ClientID:       "client-id",
		ClientSecret:   "client-secret",
		Audience:       "my-api",
		GrantType:      "ad",
		EndpointParams: params,
	}

	_, err := clientauth.NewOIDCCustomGrantAccessTokenProvider(t.Context(), cfg)
	assert.NilError(t, err)
	assert.DeepEqual(t, params, url.Values{"username": {"user"}})
}

func TestNewOIDCCustomGrantProviderInvalidConfig(t *testing.T) {
	t.Parallel()

	provider, err := clientauth.NewOIDCCustomGrantAccessTokenProvider(
		t.Context(),
		clientauth.OIDCCustomGrantAccessTokenProviderConfig{},
	)
	assert.ErrorContains(t, err, "missing OIDC providerURL or tokenURL")
	assert.Assert(t, provider == nil)
}

func TestOIDCCustomGrantProviderConfigValidate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		cfg     clientauth.OIDCCustomGrantAccessTokenProviderConfig
		wantCfg clientauth.OIDCCustomGrantAccessTokenProviderConfig
		wantErr string
	}{
		{
			name: "Passes validation with provider URL and client credentials",
			cfg: clientauth.OIDCCustomGrantAccessTokenProviderConfig{
				ProviderURL:  "https://idp.example.com/realms/enduro",
				ClientID:     "enduro-worker",
				ClientSecret: "secret",
			},
			wantCfg: clientauth.OIDCCustomGrantAccessTokenProviderConfig{
				ProviderURL:             "https://idp.example.com/realms/enduro",
				ClientID:                "enduro-worker",
				ClientSecret:            "secret",
				TokenExpiryLeeway:       30 * time.Second,
				RetryMaxAttempts:        3,
				RetryInitialInterval:    500 * time.Millisecond,
				RetryMaxInterval:        2 * time.Second,
				RetryBackoffCoefficient: 2.0,
			},
		},
		{
			name: "Passes validation with token URL and client credentials",
			cfg: clientauth.OIDCCustomGrantAccessTokenProviderConfig{
				TokenURL:     "https://idp.example.com/token",
				ClientID:     "enduro-worker",
				ClientSecret: "secret",
			},
			wantCfg: clientauth.OIDCCustomGrantAccessTokenProviderConfig{
				TokenURL:                "https://idp.example.com/token",
				ClientID:                "enduro-worker",
				ClientSecret:            "secret",
				TokenExpiryLeeway:       30 * time.Second,
				RetryMaxAttempts:        3,
				RetryInitialInterval:    500 * time.Millisecond,
				RetryMaxInterval:        2 * time.Second,
				RetryBackoffCoefficient: 2.0,
			},
		},
		{
			name: "Preserves explicitly set values",
			cfg: clientauth.OIDCCustomGrantAccessTokenProviderConfig{
				ProviderURL:             "https://idp.example.com/realms/enduro",
				ClientID:                "enduro-worker",
				ClientSecret:            "secret",
				TokenExpiryLeeway:       10 * time.Second,
				RetryMaxAttempts:        5,
				RetryInitialInterval:    1 * time.Second,
				RetryMaxInterval:        10 * time.Second,
				RetryBackoffCoefficient: 3.0,
			},
			wantCfg: clientauth.OIDCCustomGrantAccessTokenProviderConfig{
				ProviderURL:             "https://idp.example.com/realms/enduro",
				ClientID:                "enduro-worker",
				ClientSecret:            "secret",
				TokenExpiryLeeway:       10 * time.Second,
				RetryMaxAttempts:        5,
				RetryInitialInterval:    1 * time.Second,
				RetryMaxInterval:        10 * time.Second,
				RetryBackoffCoefficient: 3.0,
			},
		},
		{
			name: "Fails validation when both providerURL and tokenURL are missing",
			cfg: clientauth.OIDCCustomGrantAccessTokenProviderConfig{
				ClientID:     "enduro-worker",
				ClientSecret: "secret",
			},
			wantErr: "missing OIDC providerURL or tokenURL",
		},
		{
			name: "Fails validation when clientSecret is missing",
			cfg: clientauth.OIDCCustomGrantAccessTokenProviderConfig{
				ProviderURL: "https://idp.example.com/realms/enduro",
				ClientID:    "enduro-worker",
			},
			wantErr: "missing OIDC clientSecret",
		},
		{
			name: "Fails validation when clientID is missing",
			cfg: clientauth.OIDCCustomGrantAccessTokenProviderConfig{
				ProviderURL:  "https://idp.example.com/realms/enduro",
				ClientSecret: "secret",
			},
			wantErr: "missing OIDC clientID",
		},
		{
			name: "Preserves endpoint params",
			cfg: clientauth.OIDCCustomGrantAccessTokenProviderConfig{
				TokenURL:     "https://idp.example.com/token",
				ClientID:     "enduro-worker",
				ClientSecret: "secret",
				EndpointParams: url.Values{
					"username": {"user"},
					"password": {"password"},
				},
			},
			wantCfg: clientauth.OIDCCustomGrantAccessTokenProviderConfig{
				TokenURL:     "https://idp.example.com/token",
				ClientID:     "enduro-worker",
				ClientSecret: "secret",
				EndpointParams: url.Values{
					"username": {"user"},
					"password": {"password"},
				},
				TokenExpiryLeeway:       30 * time.Second,
				RetryMaxAttempts:        3,
				RetryInitialInterval:    500 * time.Millisecond,
				RetryMaxInterval:        2 * time.Second,
				RetryBackoffCoefficient: 2.0,
			},
		},
		{
			name: "Fails validation with invalid retry attempts",
			cfg: clientauth.OIDCCustomGrantAccessTokenProviderConfig{
				ProviderURL:      "https://idp.example.com/realms/enduro",
				ClientID:         "enduro-worker",
				ClientSecret:     "secret",
				RetryMaxAttempts: -1,
			},
			wantErr: "invalid OIDC retry max attempts, value must be >= 1",
		},
		{
			name: "Fails validation with invalid retry backoff coefficient",
			cfg: clientauth.OIDCCustomGrantAccessTokenProviderConfig{
				ProviderURL:             "https://idp.example.com/realms/enduro",
				ClientID:                "enduro-worker",
				ClientSecret:            "secret",
				RetryBackoffCoefficient: 0.5,
				RetryMaxAttempts:        3,
				RetryInitialInterval:    1 * time.Millisecond,
				RetryMaxInterval:        2 * time.Millisecond,
			},
			wantErr: "invalid OIDC retry backoff coefficient, value must be >= 1",
		},
		{
			name: "Joins multiple validation errors",
			cfg: clientauth.OIDCCustomGrantAccessTokenProviderConfig{
				RetryMaxAttempts:        -1,
				RetryBackoffCoefficient: 0.5,
			},
			wantErr: `missing OIDC providerURL or tokenURL
missing OIDC clientID
missing OIDC clientSecret
invalid OIDC retry max attempts, value must be >= 1
invalid OIDC retry backoff coefficient, value must be >= 1`,
		},
		{
			name: "Fails validation with invalid duration values",
			cfg: clientauth.OIDCCustomGrantAccessTokenProviderConfig{
				ProviderURL:          "https://idp.example.com/realms/enduro",
				ClientID:             "enduro-worker",
				ClientSecret:         "secret",
				TokenExpiryLeeway:    -1 * time.Second,
				RetryInitialInterval: -1 * time.Millisecond,
			},
			wantErr: "invalid OIDC duration configuration, values must be > 0",
		},
		{
			name: "Fails validation with max interval lower than initial interval",
			cfg: clientauth.OIDCCustomGrantAccessTokenProviderConfig{
				ProviderURL:          "https://idp.example.com/realms/enduro",
				ClientID:             "enduro-worker",
				ClientSecret:         "secret",
				RetryInitialInterval: 2 * time.Millisecond,
				RetryMaxInterval:     1 * time.Millisecond,
			},
			wantErr: "invalid OIDC retry interval configuration, max interval must be >= initial interval",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := tc.cfg.Validate()
			if tc.wantErr != "" {
				assert.Error(t, err, tc.wantErr)
				return
			}

			assert.NilError(t, err)
			assert.DeepEqual(t, tc.cfg, tc.wantCfg)
		})
	}
}
