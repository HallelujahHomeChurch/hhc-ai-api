package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

const personalOAuthCallback = "/hhc/personal-mcp/callback"

// Only the encrypted per-user record should contain this configuration.
type personalOAuthConfig struct {
	Issuer           string `json:"issuer"`
	AuthorizationURL string `json:"authorizationUrl"`
	TokenURL         string `json:"tokenUrl"`
	RegistrationURL  string `json:"registrationUrl,omitempty"`
	ClientID         string `json:"clientId"`
	ClientSecret     string `json:"clientSecret,omitempty"`
	Scope            string `json:"scope"`
	AuthStyle        string `json:"authStyle"`
	IssuerResponse   bool   `json:"issuerResponse"`
}

var ErrPersonalGrant = errors.New("personal MCP authorization expired")

type personalResourceMetadata struct {
	Resource             string   `json:"resource"`
	AuthorizationServers []string `json:"authorization_servers"`
	ScopesSupported      []string `json:"scopes_supported"`
}

type personalASMetadata struct {
	Issuer                            string   `json:"issuer"`
	AuthorizationEndpoint             string   `json:"authorization_endpoint"`
	TokenEndpoint                     string   `json:"token_endpoint"`
	RegistrationEndpoint              string   `json:"registration_endpoint"`
	CodeChallengeMethodsSupported     []string `json:"code_challenge_methods_supported"`
	TokenEndpointAuthMethodsSupported []string `json:"token_endpoint_auth_methods_supported"`
	ResponseTypesSupported            []string `json:"response_types_supported"`
	GrantTypesSupported               []string `json:"grant_types_supported"`
	ScopesSupported                   []string `json:"scopes_supported"`
	IssuerResponseSupported           bool     `json:"authorization_response_iss_parameter_supported"`
}

func personalOAuthString(s string, limit int) bool {
	if s == "" || len(s) > limit {
		return false
	}
	for _, ch := range s {
		if ch < 0x21 || ch > 0x7e {
			return false
		}
	}
	return true
}

func personalScope(raw string) (string, bool) {
	if len(raw) > 2048 {
		return "", false
	}
	parts := strings.Fields(raw)
	if len(parts) > 64 {
		return "", false
	}
	for _, s := range parts {
		if !personalOAuthString(s, 256) || strings.ContainsAny(s, "\"\\") {
			return "", false
		}
	}
	sort.Strings(parts)
	parts = slices.Compact(parts)
	return strings.Join(parts, " "), true
}

// Read only bounded, unique-key JSON; never relay remote error bodies.
func personalOAuthJSON(ctx context.Context, client *http.Client, method, target, contentType string, body io.Reader, basicID, basicSecret string, out any) (int, error) {
	if !publicMCPURL(target) {
		return 0, ErrUnavailable
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return 0, ErrUnavailable
	}
	req.Header.Set("Accept", "application/json")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if basicID != "" {
		// RFC 6749 section 2.3.1 requires form encoding before HTTP Basic.
		req.SetBasicAuth(url.QueryEscape(basicID), url.QueryEscape(basicSecret))
	}
	res, err := client.Do(req)
	if err != nil {
		return 0, ErrUnavailable
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return res.StatusCode, nil
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		// Token invalidation is the only remote error with distinct semantics.
		if method == "POST" && contentType == "application/x-www-form-urlencoded" {
			data, err := io.ReadAll(io.LimitReader(res.Body, 8193))
			var failure struct {
				Error string `json:"error"`
			}
			if err == nil && len(data) <= 8192 && json.Valid(data) && unique(json.NewDecoder(bytes.NewReader(data)), 0) &&
				json.Unmarshal(data, &failure) == nil && failure.Error == "invalid_grant" {
				return res.StatusCode, ErrPersonalGrant
			}
		}
		return res.StatusCode, ErrUnavailable
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, 65537))
	if err != nil || len(data) > 65536 || !json.Valid(data) || !unique(json.NewDecoder(bytes.NewReader(data)), 0) || json.Unmarshal(data, out) != nil {
		return res.StatusCode, ErrUnavailable
	}
	return res.StatusCode, nil
}

// RFC 9728 path-specific well-known URI, then the origin-wide URI. A
// protected resource may also advertise an explicit metadata URL in a 401.
func personalWellKnown(raw, name string, pathSuffix bool) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	path := strings.TrimRight(u.EscapedPath(), "/")
	origin := u.Scheme + "://" + u.Host
	base := origin + "/.well-known/" + name
	if pathSuffix {
		return base + path
	}
	return base
}

var personalMetadataChallenge = regexp.MustCompile(`(?i)\bresource_metadata\s*=\s*"([^"\\]+)"`)

func personalResource(ctx context.Context, client *http.Client, endpoint string) (personalResourceMetadata, error) {
	if !publicMCPURL(endpoint) {
		return personalResourceMetadata{}, ErrUnavailable
	}
	targets := []string{personalWellKnown(endpoint, "oauth-protected-resource", true), personalWellKnown(endpoint, "oauth-protected-resource", false)}
	for _, target := range slices.Compact(targets) {
		var meta personalResourceMetadata
		status, err := personalOAuthJSON(ctx, client, "GET", target, "", nil, "", "", &meta)
		if status == http.StatusNotFound {
			continue
		}
		if err != nil || !personalResourceValid(meta, endpoint) {
			return personalResourceMetadata{}, ErrUnavailable
		}
		return meta, nil
	}
	challengeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(challengeCtx, "GET", endpoint, nil)
	if err != nil {
		return personalResourceMetadata{}, ErrUnavailable
	}
	req.Header.Set("Accept", "application/json, text/event-stream")
	res, err := client.Do(req)
	if err != nil {
		return personalResourceMetadata{}, ErrUnavailable
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		return personalResourceMetadata{}, ErrUnavailable
	}
	var target string
	for _, header := range res.Header.Values("WWW-Authenticate") {
		if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(header)), "bearer ") {
			continue
		}
		matches := personalMetadataChallenge.FindAllStringSubmatch(header, 2)
		if len(matches) != 1 || len(matches[0][1]) > 2048 || target != "" {
			return personalResourceMetadata{}, ErrUnavailable
		}
		target = matches[0][1]
	}
	var meta personalResourceMetadata
	status, err := personalOAuthJSON(ctx, client, "GET", target, "", nil, "", "", &meta)
	if status != 200 || err != nil || !personalResourceValid(meta, endpoint) {
		return personalResourceMetadata{}, ErrUnavailable
	}
	return meta, nil
}

func personalResourceValid(meta personalResourceMetadata, endpoint string) bool {
	// Deliberately accept one issuer, chosen by the server and later shown
	// to the owner; never silently pick between multiple authorization realms.
	return meta.Resource == endpoint && len(meta.AuthorizationServers) == 1 && publicMCPURL(meta.AuthorizationServers[0])
}

func personalAuthorizationMetadata(ctx context.Context, client *http.Client, issuer string) (personalASMetadata, error) {
	var meta personalASMetadata
	target := personalWellKnown(issuer, "oauth-authorization-server", true)
	status, err := personalOAuthJSON(ctx, client, "GET", target, "", nil, "", "", &meta)
	if status == 404 {
		meta = personalASMetadata{}
		status, err = personalOAuthJSON(ctx, client, "GET", strings.TrimRight(issuer, "/")+"/.well-known/openid-configuration", "", nil, "", "", &meta)
	}
	if status != http.StatusOK || err != nil || meta.Issuer != issuer || !publicMCPURL(meta.AuthorizationEndpoint) || !publicMCPURL(meta.TokenEndpoint) ||
		!slices.Contains(meta.CodeChallengeMethodsSupported, "S256") ||
		(len(meta.ResponseTypesSupported) != 0 && !slices.Contains(meta.ResponseTypesSupported, "code")) ||
		(len(meta.GrantTypesSupported) != 0 && (!slices.Contains(meta.GrantTypesSupported, "authorization_code") || !slices.Contains(meta.GrantTypesSupported, "refresh_token"))) ||
		(meta.RegistrationEndpoint != "" && !publicMCPURL(meta.RegistrationEndpoint)) {
		return personalASMetadata{}, ErrUnavailable
	}
	return meta, nil
}

// offline_access governs obtaining a refresh token, rather than access to
// the resource. It may be advertised only by the authorization server.
func personalResourceScope(scope string) string {
	parts := strings.Fields(scope)
	parts = slices.DeleteFunc(parts, func(s string) bool { return s == "offline_access" })
	return strings.Join(parts, " ")
}

func personalScopeAllowed(requested string, supported []string) bool {
	if len(supported) == 0 {
		return true
	}
	for _, scope := range strings.Fields(requested) {
		if !slices.Contains(supported, scope) {
			return false
		}
	}
	return true
}

func personalOAuthInfo(ctx context.Context, endpoint string) (personalOAuthConfig, error) {
	return personalOAuthInfoWithClient(ctx, newPersonalHTTPClient(), endpoint)
}

// Metadata-only discovery enables a manually registered client to learn its
// callback before providing any client secret or registering dynamically.
func personalOAuthInfoWithClient(ctx context.Context, client *http.Client, endpoint string) (personalOAuthConfig, error) {
	resource, meta, err := personalOAuthMetadata(ctx, client, endpoint)
	if err != nil {
		return personalOAuthConfig{}, ErrUnavailable
	}
	cfg := personalOAuthConfig{Issuer: meta.Issuer, AuthorizationURL: meta.AuthorizationEndpoint, TokenURL: meta.TokenEndpoint,
		RegistrationURL: meta.RegistrationEndpoint, IssuerResponse: meta.IssuerResponseSupported}
	if len(resource.ScopesSupported) == 1 {
		scope, ok := personalScope(resource.ScopesSupported[0])
		if !ok || !personalScopeAllowed(scope, meta.ScopesSupported) {
			return personalOAuthConfig{}, ErrUnavailable
		}
		cfg.Scope = scope
	}
	return cfg, nil
}

func personalOAuthMetadata(ctx context.Context, client *http.Client, endpoint string) (personalResourceMetadata, personalASMetadata, error) {
	resource, err := personalResource(ctx, client, endpoint)
	if err != nil {
		return personalResourceMetadata{}, personalASMetadata{}, ErrUnavailable
	}
	meta, err := personalAuthorizationMetadata(ctx, client, resource.AuthorizationServers[0])
	if err != nil {
		return personalResourceMetadata{}, personalASMetadata{}, ErrUnavailable
	}
	return resource, meta, nil
}

func preparePersonalOAuth(ctx context.Context, endpoint, clientID, clientSecret, scope string) (personalOAuthConfig, error) {
	return preparePersonalOAuthWithClient(ctx, newPersonalHTTPClient(), endpoint, clientID, clientSecret, scope)
}

func preparePersonalOAuthWithClient(ctx context.Context, client *http.Client, endpoint, clientID, clientSecret, scope string) (personalOAuthConfig, error) {
	if !publicMCPURL(endpoint) || (clientID != "" && !personalOAuthString(clientID, 512)) ||
		(clientSecret != "" && (clientID == "" || !personalOAuthString(clientSecret, 4096))) {
		return personalOAuthConfig{}, ErrUnavailable
	}
	requested, ok := personalScope(scope)
	if !ok {
		return personalOAuthConfig{}, ErrUnavailable
	}
	resource, meta, err := personalOAuthMetadata(ctx, client, endpoint)
	if err != nil {
		return personalOAuthConfig{}, ErrUnavailable
	}
	if requested == "" && len(resource.ScopesSupported) == 1 {
		requested, ok = personalScope(resource.ScopesSupported[0])
		if !ok {
			return personalOAuthConfig{}, ErrUnavailable
		}
	}
	if (requested == "" && len(resource.ScopesSupported) > 1) ||
		!personalScopeAllowed(personalResourceScope(requested), resource.ScopesSupported) || !personalScopeAllowed(requested, meta.ScopesSupported) {
		return personalOAuthConfig{}, ErrUnavailable
	}

	cfg := personalOAuthConfig{Issuer: meta.Issuer, AuthorizationURL: meta.AuthorizationEndpoint,
		TokenURL: meta.TokenEndpoint, RegistrationURL: meta.RegistrationEndpoint, ClientID: clientID, ClientSecret: clientSecret, Scope: requested, IssuerResponse: meta.IssuerResponseSupported}
	methods := meta.TokenEndpointAuthMethodsSupported
	// An omitted metadata field defaults to client_secret_basic for
	// confidential clients. Public preregistered clients may use none.
	switch {
	case clientSecret == "" && (slices.Contains(methods, "none") || clientID != "" && len(methods) == 0):
		cfg.AuthStyle = "none"
	case (clientSecret != "" || clientID == "") && (slices.Contains(methods, "client_secret_basic") || len(methods) == 0):
		cfg.AuthStyle = "client_secret_basic"
	case (clientSecret != "" || clientID == "") && slices.Contains(methods, "client_secret_post"):
		cfg.AuthStyle = "client_secret_post"
	default:
		return personalOAuthConfig{}, ErrUnavailable
	}
	if cfg.ClientID == "" {
		if cfg.RegistrationURL == "" {
			return personalOAuthConfig{}, ErrUnavailable
		}
		var registered struct {
			ClientID      string   `json:"client_id"`
			ClientSecret  string   `json:"client_secret"`
			AuthMethod    string   `json:"token_endpoint_auth_method"`
			RedirectURIs  []string `json:"redirect_uris"`
			SecretExpires int64    `json:"client_secret_expires_at"`
		}
		raw, _ := json.Marshal(map[string]any{
			"client_name": "HHC ai-chat", "redirect_uris": []string{personalOAuthRedirect(cfg)},
			"grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"},
			"token_endpoint_auth_method": cfg.AuthStyle, "scope": cfg.Scope,
		})
		status, err := personalOAuthJSON(ctx, client, "POST", cfg.RegistrationURL, "application/json", bytes.NewReader(raw), "", "", &registered)
		if status != http.StatusCreated || err != nil || len(registered.RedirectURIs) != 1 || registered.RedirectURIs[0] != personalOAuthRedirect(cfg) ||
			registered.AuthMethod != cfg.AuthStyle || !personalOAuthString(registered.ClientID, 512) ||
			(cfg.AuthStyle != "none" && !personalOAuthString(registered.ClientSecret, 4096)) || (cfg.AuthStyle == "none" && registered.ClientSecret != "") ||
			registered.SecretExpires != 0 {
			return personalOAuthConfig{}, ErrUnavailable
		}
		cfg.ClientID, cfg.ClientSecret = registered.ClientID, registered.ClientSecret
	}
	if !cfg.valid(endpoint) {
		return personalOAuthConfig{}, ErrUnavailable
	}
	return cfg, nil
}

func (cfg personalOAuthConfig) valid(endpoint string) bool {
	if !publicMCPURL(endpoint) || !publicMCPURL(cfg.Issuer) || !publicMCPURL(cfg.AuthorizationURL) || !publicMCPURL(cfg.TokenURL) ||
		(cfg.RegistrationURL != "" && !publicMCPURL(cfg.RegistrationURL)) || !personalOAuthString(cfg.ClientID, 512) {
		return false
	}
	scope, ok := personalScope(cfg.Scope)
	if !ok || scope != cfg.Scope {
		return false
	}
	switch cfg.AuthStyle {
	case "none":
		return cfg.ClientSecret == ""
	case "client_secret_basic", "client_secret_post":
		return personalOAuthString(cfg.ClientSecret, 4096)
	}
	return false
}

// Distinct callbacks for each issuer prevent mix-up when the provider does
// not implement RFC 9207. The callback also checks iss when advertised.
func personalOAuthRedirect(cfg personalOAuthConfig) string {
	digest := sha256.Sum256([]byte(cfg.Issuer))
	return uiOrigin + personalOAuthCallback + "/" + hex.EncodeToString(digest[:])
}

func personalOAuthURL(cfg personalOAuthConfig, endpoint, state, verifier string) (string, error) {
	if !cfg.valid(endpoint) || !personalOAuthString(state, 256) || !personalOAuthVerifier(verifier) {
		return "", ErrUnavailable
	}
	u, _ := url.Parse(cfg.AuthorizationURL)
	q := url.Values{
		"response_type": {"code"}, "client_id": {cfg.ClientID}, "redirect_uri": {personalOAuthRedirect(cfg)},
		"state": {state}, "code_challenge_method": {"S256"}, "code_challenge": {oauth2.S256ChallengeFromVerifier(verifier)},
		"resource": {endpoint},
	}
	if cfg.Scope != "" {
		q.Set("scope", cfg.Scope)
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

var personalVerifierPattern = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)

func personalOAuthVerifier(verifier string) bool {
	return personalVerifierPattern.MatchString(verifier)
}

type personalTokenResponse struct {
	AccessToken  string          `json:"access_token"`
	TokenType    string          `json:"token_type"`
	RefreshToken string          `json:"refresh_token"`
	ExpiresIn    json.RawMessage `json:"expires_in"`
	Scope        *string         `json:"scope"`
}

func personalOAuthTokens(ctx context.Context, client *http.Client, cfg personalOAuthConfig, endpoint string, form url.Values, oldRefresh string) (*oauth2.Token, error) {
	if !cfg.valid(endpoint) {
		return nil, ErrUnavailable
	}
	form.Set("resource", endpoint)
	var basicID, basicSecret string
	switch cfg.AuthStyle {
	case "client_secret_basic":
		basicID, basicSecret = cfg.ClientID, cfg.ClientSecret
	case "client_secret_post":
		form.Set("client_secret", cfg.ClientSecret)
		fallthrough
	case "none":
		form.Set("client_id", cfg.ClientID)
	}
	var response personalTokenResponse
	status, err := personalOAuthJSON(ctx, client, "POST", cfg.TokenURL, "application/x-www-form-urlencoded", strings.NewReader(form.Encode()), basicID, basicSecret, &response)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK || !strings.EqualFold(response.TokenType, "Bearer") || !personalOAuthString(response.AccessToken, 4096) {
		return nil, ErrUnavailable
	}
	refresh := response.RefreshToken
	if refresh == "" {
		refresh = oldRefresh
	}
	if !personalOAuthString(refresh, 16384) {
		return nil, ErrUnavailable
	}
	// RFC 6749 permits an omitted scope when unchanged. For a refresh
	// explicitly request the stored scope to reject silently broadened grants.
	if response.Scope != nil {
		granted, ok := personalScope(*response.Scope)
		if !ok || (granted != cfg.Scope && granted != personalResourceScope(cfg.Scope)) {
			return nil, ErrUnavailable
		}
	}
	expires, err := strconv.ParseInt(strings.Trim(string(response.ExpiresIn), "\""), 10, 64)
	if err != nil || expires <= 10 || expires > int64(365*24*time.Hour/time.Second) {
		return nil, ErrUnavailable
	}
	return (&oauth2.Token{AccessToken: response.AccessToken, TokenType: "Bearer", RefreshToken: refresh, Expiry: time.Now().Add(time.Duration(expires) * time.Second)}).WithExtra(map[string]any{"scope": cfg.Scope}), nil
}

func exchangePersonalOAuth(ctx context.Context, cfg personalOAuthConfig, endpoint, code, verifier string) (*oauth2.Token, error) {
	return exchangePersonalOAuthWithClient(ctx, newPersonalHTTPClient(), cfg, endpoint, code, verifier)
}

func exchangePersonalOAuthWithClient(ctx context.Context, client *http.Client, cfg personalOAuthConfig, endpoint, code, verifier string) (*oauth2.Token, error) {
	if !personalOAuthString(code, 8192) || !personalOAuthVerifier(verifier) {
		return nil, ErrUnavailable
	}
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "code_verifier": {verifier}, "redirect_uri": {personalOAuthRedirect(cfg)}}
	return personalOAuthTokens(ctx, client, cfg, endpoint, form, "")
}

func refreshPersonalOAuth(ctx context.Context, cfg personalOAuthConfig, endpoint string, prior *oauth2.Token) (*oauth2.Token, error) {
	return refreshPersonalOAuthWithClient(ctx, newPersonalHTTPClient(), cfg, endpoint, prior)
}

func refreshPersonalOAuthWithClient(ctx context.Context, client *http.Client, cfg personalOAuthConfig, endpoint string, prior *oauth2.Token) (*oauth2.Token, error) {
	if prior == nil || !personalOAuthString(prior.RefreshToken, 16384) {
		return nil, ErrUnavailable
	}
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {prior.RefreshToken}}
	if cfg.Scope != "" {
		form.Set("scope", cfg.Scope)
	}
	return personalOAuthTokens(ctx, client, cfg, endpoint, form, prior.RefreshToken)
}
