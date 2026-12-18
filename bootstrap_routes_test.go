package main

import (
	"encoding/json"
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
	if check(fixture) || check(`{"webui":{}}`) || check(strings.Replace(fixture, `"summary"`, `"webui"`, 1)) || !check(tierFixture(t, fixture)) {
		t.Fatal("invalid bootstrap preflight")
	}
	if routes, supplied := os.LookupEnv("BOOTSTRAP_ROUTES"); supplied && !check(routes) {
		t.Fatal("missing or invalid AI routes")
	}
}

func tierFixture(t *testing.T, raw string) string {
	t.Helper()
	data, err := os.ReadFile("infra/chat_routes.json")
	plans := map[string]policy{}
	if err != nil || json.Unmarshal([]byte(raw), &plans) != nil || json.Unmarshal(data, &plans) != nil {
		t.Fatal("tier fixture")
	}
	b, _ := json.Marshal(plans)
	return string(b)
}
