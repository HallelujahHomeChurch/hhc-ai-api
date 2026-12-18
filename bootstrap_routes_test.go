package main

import (
	"os"
	"strings"
	"testing"
)

// Exercise the exact runtime parser with synthetic credentials, without sending requests.
func TestBootstrapRoutes(t *testing.T) {
	env := configFixture()
	env["AI_WEBUI_TOKEN"] = strings.Repeat("webui", 12)
	check := func(routes string) bool {
		env["AI_ROUTES_JSON"] = routes
		s, err := configure(func(k string) string { return env[k] }, &fakeLedger{})
		return err == nil && s.routes["webui"].send != nil
	}
	fixture := env["AI_ROUTES_JSON"]
	if check(fixture) || check(`{"webui":{}}`) || !check(strings.Replace(fixture, `"summary"`, `"webui"`, 1)) {
		t.Fatal("invalid bootstrap preflight")
	}
	if routes, supplied := os.LookupEnv("BOOTSTRAP_ROUTES"); supplied && !check(routes) {
		t.Fatal("missing or invalid AI routes")
	}
}
