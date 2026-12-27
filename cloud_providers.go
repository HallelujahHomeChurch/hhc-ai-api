package main

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/oauth2"
)

type personalOAuth struct{ Provider, ClientID, ClientSecret, Tenant string }

var (
	googleClient = regexp.MustCompile(`^[a-zA-Z0-9_-]{8,192}\.apps\.googleusercontent\.com$`)
	entraID      = regexp.MustCompile(`^[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}$`)
	canvaClient  = regexp.MustCompile(`^[a-zA-Z0-9_-]{6,128}$`)
)

const canvaMCP = "https://api.canva.com/connect/v1/mcp"
const canvaTokenURL = "https://api.canva.com/auth/v1/oauth/token"

func (o *personalOAuth) provider() cloudProvider {
	switch o.Provider {
	case "drive":
		if o.Tenant == "" && googleClient.MatchString(o.ClientID) {
			return driveSearch
		}
	case "onedrive":
		if entraID.MatchString(o.Tenant) && entraID.MatchString(o.ClientID) {
			issuer := "https://login.microsoftonline.com/" + o.Tenant + "/oauth2/v2.0/"
			return cloudProvider{tool: "onedrive_search_names", scope: "Files.Read", callback: "/hhc/connections/onedrive/callback",
				oauth: oauth2.Endpoint{AuthURL: issuer + "authorize", TokenURL: issuer + "token", AuthStyle: oauth2.AuthStyleInParams}}
		}
	case "canva":
		if o.Tenant == "" && canvaClient.MatchString(o.ClientID) {
			return cloudProvider{tool: "search-designs", scope: "design:meta:read", endpoint: canvaMCP, callback: "/hhc/connections/canva/callback",
				oauth: oauth2.Endpoint{AuthURL: "https://www.canva.com/api/oauth/authorize", TokenURL: canvaTokenURL, AuthStyle: oauth2.AuthStyleInHeader}}
		}
	}
	return cloudProvider{}
}

func (b mcpBinding) personalValid() bool {
	p := b.OAuth
	return p != nil && b.Tool != "" && p.provider().tool == b.Tool && validToken.MatchString(p.ClientSecret) && b.Endpoint == "" && b.Token == "" && b.Choices == nil
}

func (p cloudProvider) authURL(cfg oauth2.Config, grant *personalGrant) string {
	opts := []oauth2.AuthCodeOption{oauth2.S256ChallengeOption(grant.verifier)}
	switch p.tool {
	case "search_files":
		opts = append(opts, oauth2.AccessTypeOffline, oauth2.SetAuthURLParam("prompt", "consent select_account"))
	case "search-designs":
		opts = append(opts, oauth2.SetAuthURLParam("resource", p.endpoint))
	}
	return cfg.AuthCodeURL(grant.state, opts...)
}

func (p cloudProvider) accepts(scope any) bool {
	return scope == p.scope || p.tool == "onedrive_search_names" && scope == "https://graph.microsoft.com/Files.Read"
}

func (p cloudProvider) arguments(term string) (map[string]any, bool) {
	if strings.TrimSpace(term) == "" || len(term) > 240 || !utf8.ValidString(term) || strings.ContainsAny(term, "'\\") || strings.IndexFunc(term, unicode.IsControl) >= 0 {
		return nil, false
	}
	switch p.tool {
	case "search_files":
		return map[string]any{"query": "title contains '" + term + "'", "pageSize": 10, "excludeContentSnippets": true}, true
	case "onedrive_search_names":
		if strings.ContainsAny(term, "/#?%*") {
			return nil, false
		}
		return map[string]any{"query": term}, true
	case "search-designs":
		return map[string]any{"query": term, "sort_by": "relevance", "user_intent": "Search for designs by keyword."}, true
	}
	return nil, false
}
