package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
)

func TestDocumentTransportRoutesAndCancellation(t *testing.T) {
	transport := documentTransport{base: localIAM(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "inference.fixture" {
			t.Fatal("document request reached network transport")
		}
		return &http.Response{StatusCode: http.StatusOK}, nil
	}), slot: make(chan struct{}, 1)}
	request, _ := http.NewRequest(http.MethodPost, "https://inference.fixture/priv/v1/line/responses", nil)
	if r, err := transport.RoundTrip(request); err != nil || r.StatusCode != 200 {
		t.Fatal("inference changed")
	}
	request, _ = http.NewRequest(http.MethodPost, "http://127.0.0.1:8084/unknown", strings.NewReader("{}"))
	request.Header.Set("Content-Type", "application/json")
	if _, err := transport.RoundTrip(request); err == nil {
		t.Fatal("unexpected document operation accepted")
	}
	transport.slot <- struct{}{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	request, _ = http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1:8084/convert", strings.NewReader("{}"))
	request.Header.Set("Content-Type", "application/json")
	if _, err := transport.RoundTrip(request); err != context.Canceled {
		t.Fatal("cancelled conversion waited for slot")
	}
}

func TestIntegratedDocumentRuntime(t *testing.T) {
	if os.Getenv("HHC_DOCUMENT_INTEGRATION") != "1" {
		t.Skip("requires production Linux image")
	}
	d := &desk{client: &http.Client{Transport: documentTransport{slot: make(chan struct{}, 1)}}}
	ctx := context.Background()
	for _, kind := range []string{"docx", "pptx", "xlsx", "chart"} {
		t.Run(kind, func(t *testing.T) {
			file, err := d.convert(ctx, job{Kind: kind, Text: "Fixture,Count\nExample,12"})
			if err != nil || len(file.Data) == 0 {
				t.Fatal("generation failed", err)
			}
			if kind == "chart" {
				kind = "xlsx"
			}
			converted, err := d.convert(ctx, job{Kind: kind, Data: file.Data})
			if err != nil || !strings.Contains(converted.Text, "Fixture") {
				t.Fatal("extraction failed", err)
			}
		})
	}
	if _, err := d.convert(ctx, job{Kind: "pdf", Data: []byte("invalid")}); err == nil {
		t.Fatal("invalid document accepted")
	}
	snapshot := []byte(`{"version":1,"exported_at":1700000000,"issues":[{"issue":1753,"revision":2,"source":"Fixture.pdf","source_sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","page_count":1,"payload":{"summary":"Synthetic published summary","evidence":[{"page":1,"quote":"Synthetic evidence"}],"announcements":[],"sayings":[]},"published":1700000000}]}`)
	for _, issue := range []string{"latest", "1754"} {
		var raw json.RawMessage
		err := d.post(ctx, weeklyQueryURL, map[string]any{"issue": issue, "snapshot": snapshot}, &raw)
		if err != nil || !validWeeklyResponse(raw, issue) || strings.Contains(string(raw), `"record":null`) != (issue == "1754") {
			t.Fatal("weekly query failed", err)
		}
	}
}
