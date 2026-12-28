package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"golang.org/x/oauth2"
)

const personalFixtureResource = "https://mcp.example.com/team/mcp"
const personalFixtureIssuer = "https://login.example.net/tenant"
const personalFixtureAuth = "https://login.example.net/authorize"
const personalFixtureToken = "https://login.example.net/token"
const personalFixtureRegistration = "https://login.example.net/register"

func personalFixtureResponse(status int, raw string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(raw))}
}

func personalTestHTTP(t *testing.T, method string, f func(*http.Request) *http.Response) *http.Client {
	t.Helper()
	return &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
		if method != "" && r.Method != method {
			t.Fatalf("unexpected method %v", r.Method)
		}
		return f(r), nil
	}), CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func personalFixtureMetadata() string {
	return `{"issuer":"` + personalFixtureIssuer + `","authorization_endpoint":"` + personalFixtureAuth + `","token_endpoint":"` + personalFixtureToken +
		`","registration_endpoint":"` + personalFixtureRegistration + `","authorization_response_iss_parameter_supported":true,"code_challenge_methods_supported":["S256"],"token_endpoint_auth_methods_supported":["none","client_secret_basic"],"grant_types_supported":["authorization_code","refresh_token"],"scopes_supported":["read","offline_access"]}`
}

func TestPersonalOAuthDiscoveryAndAuthURL(t *testing.T) {
	count := 0
	client := personalTestHTTP(t, "GET", func(r *http.Request) *http.Response {
		count++
		if r.Header.Get("Authorization") != "" {
			t.Fatal("credential sent during discovery")
		}
		switch r.URL.String() {
		case "https://mcp.example.com/.well-known/oauth-protected-resource/team/mcp":
			return personalFixtureResponse(200, `{"resource":"`+personalFixtureResource+`","authorization_servers":["`+personalFixtureIssuer+`"],"scopes_supported":["read","offline_access"]}`)
		case "https://login.example.net/.well-known/oauth-authorization-server/tenant":
			return personalFixtureResponse(200, personalFixtureMetadata())
		default:
			t.Fatal("unexpected discovery URL", r.URL.Host)
			return nil
		}
	})
	cfg, err := preparePersonalOAuthWithClient(context.Background(), client, personalFixtureResource, "fixture-client", "fixture-secret", "read offline_access")
	if err != nil || count != 2 || cfg.Issuer != personalFixtureIssuer || cfg.AuthStyle != "client_secret_basic" ||
		cfg.Scope != "offline_access read" || cfg.ClientSecret != "fixture-secret" {
		t.Fatalf("failed discovery: %v", err)
	}
	verifier := oauth2.GenerateVerifier()
	address, err := personalOAuthURL(cfg, personalFixtureResource, "fixture-state", verifier)
	u, e := url.Parse(address)
	if err != nil || e != nil || u.Scheme+"://"+u.Host+u.Path != personalFixtureAuth {
		t.Fatal("invalid authorization url")
	}
	q := u.Query()
	if q.Get("client_id") != cfg.ClientID || q.Get("resource") != personalFixtureResource || q.Get("scope") != "offline_access read" ||
		q.Get("redirect_uri") != personalOAuthRedirect(cfg) || q.Get("state") != "fixture-state" ||
		q.Get("code_challenge") != oauth2.S256ChallengeFromVerifier(verifier) || q.Get("code_challenge_method") != "S256" ||
		q.Has("client_secret") || strings.Contains(address, verifier) {
		t.Fatal("incorrect PKCE, resource, or secret handling")
	}
}

func TestPersonalOAuthMetadataOnly(t *testing.T) {
	var calls int
	client := personalTestHTTP(t, "GET", func(r *http.Request) *http.Response {
		calls++
		if r.Header.Get("Authorization") != "" {
			t.Fatal("discovery used credentials")
		}
		switch r.URL.String() {
		case "https://mcp.example.com/.well-known/oauth-protected-resource/team/mcp":
			return personalFixtureResponse(200, `{"resource":"`+personalFixtureResource+`","authorization_servers":["`+personalFixtureIssuer+`"],"scopes_supported":["read"]}`)
		case "https://login.example.net/.well-known/oauth-authorization-server/tenant":
			return personalFixtureResponse(200, personalFixtureMetadata())
		default:
			t.Fatal("metadata-only discovery contacted another endpoint")
			return nil
		}
	})
	cfg, err := personalOAuthInfoWithClient(context.Background(), client, personalFixtureResource)
	if err != nil || calls != 2 || cfg.Issuer != personalFixtureIssuer || cfg.Scope != "read" ||
		cfg.ClientID != "" || cfg.ClientSecret != "" || cfg.TokenURL != personalFixtureToken || cfg.RegistrationURL != personalFixtureRegistration {
		t.Fatal("invalid metadata-only result")
	}
}

func TestPersonalOAuthDistinctIssuerCallbacks(t *testing.T) {
	a := personalOAuthRedirect(personalOAuthConfig{Issuer: personalFixtureIssuer})
	b := personalOAuthRedirect(personalOAuthConfig{Issuer: "https://other.example.net"})
	if a == b || len(strings.TrimPrefix(a, uiOrigin+personalOAuthCallback+"/")) != 64 ||
		!strings.HasPrefix(a, uiOrigin+personalOAuthCallback+"/") || !strings.HasPrefix(b, uiOrigin+personalOAuthCallback+"/") {
		t.Fatal("callbacks do not identify issuers")
	}
}

func TestPersonalOAuthRejectsDiscoveryMismatch(t *testing.T) {
	for name, meta := range map[string]string{
		"issuer":        strings.Replace(personalFixtureMetadata(), personalFixtureIssuer, "https://other.example.net", 1),
		"private token": strings.Replace(personalFixtureMetadata(), personalFixtureToken, "https://127.0.0.1/token", 1),
		"pkce":          strings.Replace(personalFixtureMetadata(), "S256", "plain", 1),
		"duplicate":     strings.Replace(personalFixtureMetadata(), `"issuer":`, `"issuer":"https://other.example.com","issuer":`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			client := personalTestHTTP(t, "GET", func(r *http.Request) *http.Response {
				switch r.URL.String() {
				case "https://mcp.example.com/.well-known/oauth-protected-resource/team/mcp":
					return personalFixtureResponse(200, `{"resource":"`+personalFixtureResource+`","authorization_servers":["`+personalFixtureIssuer+`"]}`)
				case "https://login.example.net/.well-known/oauth-authorization-server/tenant":
					return personalFixtureResponse(200, meta)
				default:
					t.Fatal("unexpected network target")
					return nil
				}
			})
			if _, err := preparePersonalOAuthWithClient(context.Background(), client, personalFixtureResource, "fixture", "", "read"); err == nil {
				t.Fatal("invalid metadata accepted")
			}
		})
	}
}

func TestPersonalOAuthChallengeAndDCR(t *testing.T) {
	var registration bool
	client := personalTestHTTP(t, "", func(r *http.Request) *http.Response {
		switch r.URL.String() {
		case "https://mcp.example.com/.well-known/oauth-protected-resource/team/mcp", "https://mcp.example.com/.well-known/oauth-protected-resource":
			return personalFixtureResponse(404, "")
		case personalFixtureResource:
			res := personalFixtureResponse(401, "")
			res.Header.Set("WWW-Authenticate", `Bearer resource_metadata="https://mcp.example.com/resource-metadata"`)
			return res
		case "https://mcp.example.com/resource-metadata":
			return personalFixtureResponse(200, `{"resource":"`+personalFixtureResource+`","authorization_servers":["`+personalFixtureIssuer+`"],"scopes_supported":["read"]}`)
		case "https://login.example.net/.well-known/oauth-authorization-server/tenant":
			return personalFixtureResponse(200, strings.Replace(personalFixtureMetadata(), `"authorization_response_iss_parameter_supported":true,`, "", 1))
		case personalFixtureRegistration:
			registration = true
			var data struct {
				RedirectURI []string `json:"redirect_uris"`
				GrantTypes  []string `json:"grant_types"`
				AuthStyle   string   `json:"token_endpoint_auth_method"`
				Scope       string   `json:"scope"`
			}
			if r.Method != "POST" || r.Header.Get("Authorization") != "" || json.NewDecoder(r.Body).Decode(&data) != nil ||
				len(data.RedirectURI) != 1 || data.RedirectURI[0] != personalOAuthRedirect(personalOAuthConfig{Issuer: personalFixtureIssuer}) || len(data.GrantTypes) != 2 ||
				data.AuthStyle != "none" || data.Scope != "read" {
				t.Fatal("invalid registration request")
			}
			return personalFixtureResponse(201, `{"client_id":"fixture-dcr-client","redirect_uris":["`+personalOAuthRedirect(personalOAuthConfig{Issuer: personalFixtureIssuer})+`"],"token_endpoint_auth_method":"none"}`)
		default:
			t.Fatal("unexpected discovery endpoint")
			return nil
		}
	})
	cfg, err := preparePersonalOAuthWithClient(context.Background(), client, personalFixtureResource, "", "", "")
	if err != nil || !registration || cfg.ClientID != "fixture-dcr-client" || cfg.Scope != "read" || cfg.AuthStyle != "none" || cfg.IssuerResponse {
		t.Fatalf("DCR failed: %v", err)
	}
}

func TestPersonalOAuthTokens(t *testing.T) {
	cfg := personalOAuthConfig{Issuer: personalFixtureIssuer, AuthorizationURL: personalFixtureAuth, TokenURL: personalFixtureToken,
		ClientID: "fixture-client", ClientSecret: "fixture-secret", Scope: "read", AuthStyle: "client_secret_basic", IssuerResponse: true}
	for _, tc := range []struct {
		name, grant, reply string
		status             int
		want, invalidGrant bool
	}{
		{"exchange", "authorization_code", `{"access_token":"fixture-access","token_type":"Bearer","refresh_token":"fixture-refresh","expires_in":3600,"scope":"read"}`, 200, true, false},
		{"refresh retains token", "refresh_token", `{"access_token":"fixture-access","token_type":"Bearer","expires_in":3600}`, 200, true, false},
		{"scope expansion", "refresh_token", `{"access_token":"fixture-access","token_type":"Bearer","expires_in":3600,"scope":"read write"}`, 200, false, false},
		{"invalid grant", "refresh_token", `{"error":"invalid_grant","error_description":"fixture-secret"}`, 400, false, true},
		{"redirect", "refresh_token", "", 302, false, false},
		{"requires initial refresh", "authorization_code", `{"access_token":"fixture-access","token_type":"Bearer","expires_in":3600}`, 200, false, false},
		{"rotated refresh", "refresh_token", `{"access_token":"fixture-access","token_type":"Bearer","refresh_token":"fixture-rotated","expires_in":3600}`, 200, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			targetCalls := 0
			verifier := oauth2.GenerateVerifier()
			client := personalTestHTTP(t, "POST", func(r *http.Request) *http.Response {
				targetCalls++
				if r.URL.String() != personalFixtureToken {
					t.Fatal("token directed elsewhere")
				}
				id, secret, ok := r.BasicAuth()
				if !ok || id != cfg.ClientID || secret != cfg.ClientSecret || r.ParseForm() != nil ||
					r.Form.Get("resource") != personalFixtureResource || r.Form.Has("client_secret") || r.Form.Get("grant_type") != tc.grant {
					t.Fatal("invalid token request")
				}
				if tc.grant == "authorization_code" {
					if r.Form.Get("code") != "fixture-code" || r.Form.Get("code_verifier") != verifier || r.Form.Get("redirect_uri") != personalOAuthRedirect(cfg) || r.Form.Has("refresh_token") {
						t.Fatal("invalid exchange parameters")
					}
				} else if r.Form.Get("refresh_token") != "fixture-refresh" || r.Form.Get("scope") != "read" || r.Form.Has("code") || r.Form.Has("code_verifier") || r.Form.Has("redirect_uri") {
					t.Fatal("invalid refresh parameters")
				}
				return personalFixtureResponse(tc.status, tc.reply)
			})
			var token *oauth2.Token
			var err error
			if tc.grant == "authorization_code" {
				token, err = exchangePersonalOAuthWithClient(context.Background(), client, cfg, personalFixtureResource, "fixture-code", verifier)
			} else {
				token, err = refreshPersonalOAuthWithClient(context.Background(), client, cfg, personalFixtureResource, &oauth2.Token{RefreshToken: "fixture-refresh"})
			}
			refresh := "fixture-refresh"
			if tc.name == "rotated refresh" {
				refresh = "fixture-rotated"
			}
			if (err == nil) != tc.want || errors.Is(err, ErrPersonalGrant) != tc.invalidGrant ||
				targetCalls != 1 || tc.want && (token == nil || token.RefreshToken != refresh || !token.Valid()) ||
				err != nil && strings.Contains(err.Error(), cfg.ClientSecret) {
				t.Fatalf("unexpected token result: valid %t, error %v", token != nil, err)
			}
		})
	}
}
