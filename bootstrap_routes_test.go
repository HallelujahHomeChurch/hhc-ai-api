package main

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
)

// Exercise the exact runtime parser with synthetic credentials, without sending requests.
func TestBootstrapRoutes(t *testing.T) {
	env := configFixture()
	env["AI_WEBUI_TOKEN"] = strings.Repeat("webui", 12)
	check := func(routes, budget string) bool {
		env["AI_BUDGET_JSON"] = budget
		env["AI_ROUTES_JSON"] = routes
		s, err := configure(func(k string) string { return env[k] }, database{})
		return err == nil && s.routes["webui"].send != nil
	}
	fixture := env["AI_ROUTES_JSON"]
	valid := tierFixture(t, fixture)
	if check(fixture, "") || check(`{"webui":{}}`, "") || check(strings.Replace(fixture, `"summary"`, `"webui"`, 1), "") || !check(valid, "") ||
		!check(valid, `{"total":2,"workloads":{"summary":{"cap":1}}}`) || check(valid, `{"total":2,"workloads":{"summary":{"cap":3}}}`) {
		t.Fatal("invalid bootstrap preflight")
	}
	if routes, supplied := os.LookupEnv("BOOTSTRAP_ROUTES"); supplied {
		raw, err := os.ReadFile(os.Getenv("BOOTSTRAP_TEMPLATE"))
		var template struct {
			Variables struct{ OpenAIAllowance, AzureAllowance int64 }
		}
		if err != nil || json.Unmarshal(raw, &template) != nil {
			t.Fatal("missing or invalid template")
		}
		env["AI_OPENAI_MONTHLY_MICROS"] = strconv.FormatInt(template.Variables.OpenAIAllowance, 10)
		env["AI_AZURE_MONTHLY_MICROS"] = strconv.FormatInt(template.Variables.AzureAllowance, 10)
		if !check(routes, os.Getenv("BOOTSTRAP_BUDGET")) {
			t.Fatal("missing or invalid AI routes or budget")
		}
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
