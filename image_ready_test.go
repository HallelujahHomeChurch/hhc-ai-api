package main

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/openai/openai-go/v4/option"
)

func TestImageReady(t *testing.T) {
	for _, flag := range []string{"", "false", "TRUE", "true"} {
		got := imageReady(func(name string) string {
			switch name {
			case "AI_WEBUI_NATIVE_IMAGES":
				return flag
			case "AI_OPENAI_API_KEY", "AI_OPENAI_PROXY_URL":
				if flag != "true" {
					t.Fatal("disabled probe read credential settings")
				}
				return ""
			default:
				t.Fatal("unrelated config read")
			}
			return ""
		})
		if (flag == "true" && got != "invalid") || (flag != "true" && got != "disabled") {
			t.Fatal("guard")
		}
	}
	const match = `{"id":"gpt-image-2.6-flare","object":"model","owned_by":"private"}`
	for _, tc := range []struct {
		name, body string
		status     int
		want       string
	}{
		{"match", match, 200, "model_match"},
		{"mismatch", `{"id":"other"}`, 200, "unavailable"},
		{"duplicate", `{"id":"other","id":"gpt-image-2.6-flare"}`, 200, "unavailable"},
		{"large", match + strings.Repeat(" ", 16<<10), 200, "unavailable"},
		{"redirect", match, 302, "http_302"},
		{"auth", "private", 401, "http_401"},
		{"permission", "private", 403, "http_403"},
		{"absent", "private", 404, "http_404"},
		{"limited", "private", 429, "http_429"},
		{"down", "private", 503, "http_503"},
		{"disconnect", "private", 0, "unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := &Client{primary: responseService("https://api.openai.com/v1/", &http.Client{Transport: nativeInferenceTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				deadline, ok := req.Context().Deadline()
				if !ok || time.Until(deadline) > 10*time.Second || req.URL.String() != "https://api.openai.com/v1/models/gpt-image-2.6-flare" || req.Method != "GET" || req.ContentLength != 0 || req.Header.Get("Authorization") != "Bearer fixture" {
					t.Fatal("probe contract")
				}
				if tc.status == 0 {
					return nil, errors.New("private")
				}
				res := imageHTTPResult(tc.status, tc.body)
				if tc.status == 302 {
					res.Header.Set("Location", "https://other.invalid/")
				}
				return res, nil
			})}, option.WithAPIKey("fixture"))}
			if got := imageModelCheck(c); got != tc.want || calls != 1 {
				t.Fatalf("status %q calls %d", got, calls)
			}
		})
	}
}
