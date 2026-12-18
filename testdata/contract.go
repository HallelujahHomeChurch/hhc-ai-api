// Used only as a temporary go test overlay in the consumer repository.
package onlinebulletins_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"github.com/HallelujahHomeChurch/hhc-web-api/internal/airesponses"
	pdf "github.com/HallelujahHomeChurch/hhc-web-api/internal/onlinebulletins"
	staff "github.com/HallelujahHomeChurch/hhc-web-api/internal/staffassistant"
	"github.com/HallelujahHomeChurch/hhc-web-api/internal/translation"
	"image"
	"image/png"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func TestSyntheticSharedAI(t *testing.T) {
	ca, e := os.ReadFile(os.Getenv("FIXTURE_CA"))
	if e != nil {
		t.Fatal(e)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		t.Fatal("fixture CA")
	}
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	http.DefaultTransport = &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: "example.com", MinVersion: tls.VersionTLS12}, DialContext: func(ctx context.Context, n, a string) (net.Conn, error) {
		if a != "hhc-ai-api.internal:443" {
			t.Fatalf("unexpected destination")
		}
		return (&net.Dialer{}).DialContext(ctx, n, os.Getenv("FIXTURE_ADDR"))
	}}
	env := map[string]string{"HHC_AI_URL": "https://hhc-ai-api.internal"}
	for _, id := range []string{"CMS", "PDF", "ASSISTANT", "EVAL"} {
		env["HHC_AI_"+id+"_TOKEN"] = strings.Repeat(id, 12)
	}
	get := func(k string) string { return env[k] }
	ctx := t.Context()
	generator := translation.NewAzureOpenAI("", "", "", nil, 5*time.Second, "")
	if e := generator.ConfigurePrimary(get); e != nil {
		t.Fatal(e)
	}
	for _, purpose := range []string{"translation", "summary"} {
		r, e := generator.Generate(ctx, translation.Request{Purpose: purpose, Fields: map[string]string{"title": "synthetic"}})
		if e != nil || len(r.Fields) == 0 || r.Provider != "openai" {
			t.Fatalf("%s: %v", purpose, e)
		}
	}
	ac, e := (*airesponses.Client)(nil).OptIn(get, "ASSISTANT")
	if e != nil {
		t.Fatal(e)
	}
	svc := staff.SuggestionService{Client: ac, Audit: func(staff.Event) {}, Reserve: func(context.Context, string) error { return nil }}
	v, e := svc.SuggestConsole(ctx, "synthetic", []string{"news", "draft", "count"})
	if e != nil || v.Task != "news.drafts" {
		t.Fatal("assistant", e)
	}
	classifier := pdf.NewAzureClassifier("", "", "", nil, "")
	if e = classifier.ConfigurePrimary(get); e != nil {
		t.Fatal(e)
	}
	if _, e = classifier.Classify(ctx, []pdf.AmbiguousBlock{{ID: "block", Text: "synthetic"}}); e != nil {
		t.Fatal("classify", e)
	}
	extractor, e := pdf.NewPrivateExtractor(get)
	if e != nil {
		t.Fatal(e)
	}
	var pixels bytes.Buffer
	png.Encode(&pixels, image.NewRGBA(image.Rect(0, 0, 2, 2)))
	page := pdf.RecognitionPage{SourceSHA256: strings.Repeat("a", 64), Page: 1, TotalPages: 1, Width: 612, Height: 792, PNG: pixels.Bytes(), Native: []pdf.RecognitionText{
		{ID: "p1-t1", Text: "經文原文。", Box: pdf.Box{X: .2, Y: .8, Width: .5, Height: .02}},
		{ID: "p1-t2", Text: "(羅八/33-35、/37)", Box: pdf.Box{X: .2, Y: .82, Width: .5, Height: .02}},
	}}
	result, usage, e := extractor.RecognizePage(ctx, page)
	if e != nil || result.Page != 1 {
		t.Fatal("image", e, usage, result.Page)
	}

	env["HHC_AI_EVAL_MODEL"] = "gpt-6.1-terra-2026-10-26"
	evaluator, e := pdf.NewPrivateEvaluator(get)
	if e != nil {
		t.Fatal("eval", e)
	}
	if pageResult, _, err := evaluator.RecognizePage(ctx, page); err != nil || pageResult.Page != 1 {
		t.Fatal("eval response", err)
	}
}
