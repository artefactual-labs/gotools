package clientauth

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"net/url"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"
)

// OIDCAccessTokenProviderConfig configures an [AccessTokenProvider] that
// uses the OAuth2 client credentials flow.
type OIDCAccessTokenProviderConfig struct {
	// ProviderURL is the OIDC issuer URL for endpoint discovery.
	// Ignored when TokenURL is set.
	ProviderURL string

	// TokenURL is the token endpoint. Discovered from ProviderURL if empty.
	TokenURL string

	ClientID     string
	ClientSecret string

	// AuthStyle is an optional override for the token endpoint auth style,
	// which is either HTTP Basic Auth or POST body params. If empty, the
	// default is to auto-detect the auth style expected by the endpoint.
	//
	// Auto-detection tries HTTP Basic Auth first and, if that fails, retries
	// with the client credentials in the POST body, so credentials may be sent
	// more than once. Explicitly set [oauth2.AuthStyleInHeader] to avoid this.
	AuthStyle oauth2.AuthStyle

	// Scopes are optional token scopes.
	Scopes []string

	// Audience is an optional audience endpoint parameter — identifying the
	// intended recipient of a token, which should verify that its own
	// identifier matches.
	//
	// If set, this value takes precedence over an "audience" value in
	// EndpointParams.
	Audience string

	// GrantType overrides the grant_type sent in the token request. Empty
	// means the standard "client_credentials" grant. Set it only for
	// authorization servers that expect a non-standard value for this flow,
	// for example "ad". Tokens are renewed by repeating the full request with
	// the same grant type and credentials; no refresh_token grant is used.
	//
	// If set, this value takes precedence over a "grant_type" value in
	// EndpointParams.
	GrantType string

	// EndpointParams specifies optional additional form parameters to add to
	// the token request.
	EndpointParams url.Values

	// TokenExpiryLeeway is a safety window to refresh tokens before expiry.
	TokenExpiryLeeway time.Duration

	RetryMaxAttempts        int           // Total token endpoint attempts.
	RetryInitialInterval    time.Duration // Initial retry backoff.
	RetryMaxInterval        time.Duration // Upper bound for retry backoff.
	RetryBackoffCoefficient float64       // Exponential backoff multiplier.
}

// setDefaults fills zero-valued fields with defaults.
func (c *OIDCAccessTokenProviderConfig) setDefaults() {
	c.TokenExpiryLeeway = cmp.Or(c.TokenExpiryLeeway, defaultTokenExpiryLeeway)
	c.RetryMaxAttempts = cmp.Or(c.RetryMaxAttempts, defaultRetryMaxAttempts)
	c.RetryInitialInterval = cmp.Or(c.RetryInitialInterval, defaultRetryInitialInterval)
	c.RetryMaxInterval = cmp.Or(c.RetryMaxInterval, defaultRetryMaxInterval)
	c.RetryBackoffCoefficient = cmp.Or(c.RetryBackoffCoefficient, defaultRetryBackoffCoefficient)
}

// Validate fills zero-valued fields with defaults and validates the config.
func (c *OIDCAccessTokenProviderConfig) Validate() error {
	c.setDefaults()

	var errs []error
	if c.ProviderURL == "" && c.TokenURL == "" {
		errs = append(errs, errors.New("missing OIDC providerURL or tokenURL"))
	}
	if c.ClientID == "" || c.ClientSecret == "" {
		errs = append(errs, errors.New("missing OIDC client credentials"))
	}

	errs = append(errs, validateTokenProviderSettings(
		c.TokenExpiryLeeway,
		c.RetryMaxAttempts,
		c.RetryInitialInterval,
		c.RetryMaxInterval,
		c.RetryBackoffCoefficient,
	)...)

	return errors.Join(errs...)
}

// NewOIDCAccessTokenProvider builds an [AccessTokenProvider] from OIDC/OAuth2
// client credentials settings. It calls [OIDCAccessTokenProviderConfig.Validate]
// before proceeding.
func NewOIDCAccessTokenProvider(
	ctx context.Context,
	cfg OIDCAccessTokenProviderConfig,
) (AccessTokenProvider, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	tokenURL, err := resolveOIDCTokenURL(ctx, cfg.ProviderURL, cfg.TokenURL)
	if err != nil {
		return nil, err
	}

	params := make(url.Values, len(cfg.EndpointParams))
	if cfg.EndpointParams != nil {
		maps.Copy(params, cfg.EndpointParams)
	}
	if cfg.Audience != "" {
		params.Set("audience", cfg.Audience)
	}
	if cfg.GrantType != "" {
		params.Set("grant_type", cfg.GrantType)
	}

	cc := clientcredentials.Config{
		ClientID:       cfg.ClientID,
		ClientSecret:   cfg.ClientSecret,
		TokenURL:       tokenURL,
		Scopes:         cfg.Scopes,
		AuthStyle:      cfg.AuthStyle,
		EndpointParams: params,
	}

	return &oidcAccessTokenProvider{
		tokenRequest: func(ctx context.Context, _ *oauth2.Token) (*oauth2.Token, error) {
			// Each call creates a token source with no cached token, so Token
			// always issues a new request (with the configured grant type and
			// credentials) instead of reusing the previous token.
			return cc.TokenSource(ctx).Token()
		},
		tokenExpiryLeeway:       cfg.TokenExpiryLeeway,
		retryMaxAttempts:        cfg.RetryMaxAttempts,
		retryInitialInterval:    cfg.RetryInitialInterval,
		retryMaxInterval:        cfg.RetryMaxInterval,
		retryBackoffCoefficient: cfg.RetryBackoffCoefficient,
	}, nil
}
