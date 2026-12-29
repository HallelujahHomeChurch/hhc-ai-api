package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/openai/openai-go/v4/option"
)

type imageLedgerFixture struct {
	a                     attempt
	reserveErr, finishErr error
	state                 string
	cost                  int64
}

func (l *imageLedgerFixture) reserve(_ context.Context, a attempt) error {
	l.a = a
	return l.reserveErr
}
func (l *imageLedgerFixture) finish(ctx context.Context, a attempt, state string, in, out, cost int64, status int) error {
	if ctx.Err() != nil || a.ID != l.a.ID {
		return ErrUnavailable
	}
	l.state, l.cost = state, cost
	return l.finishErr
}

func TestNativeImageGeneration(t *testing.T) {
	env := nativeInferenceEnv(t)
	lookup := func(k string) string { return env[k] }
	l := &imageLedgerFixture{}
	s, e := configure(lookup, l)
	if e != nil {
		t.Fatal(e)
	}
	const path = nativeInferenceBase + "/images/generations"
	const payload = `{"model":"gpt-image-2.6-flare","quality":"low","size":"1024x1024","n":1,"prompt":"fixture"}`
	h, e := nativeInferenceHandler(s, lookup)
	if e != nil {
		t.Fatal(e)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", path, nil))
	if w.Code != 404 {
		t.Fatal("enabled by default")
	}
	env["AI_WEBUI_NATIVE_IMAGES"] = "other"
	if _, e = nativeInferenceHandler(s, lookup); e == nil {
		t.Fatal("invalid activation")
	}
	env["AI_WEBUI_NATIVE_IMAGES"] = "true"
	h, e = nativeInferenceHandler(s, lookup)
	if e != nil {
		t.Fatal(e)
	}
	a := h.(*nativeInference)
	id := uuid.NewString()
	token := env["AI_WEBUI_NATIVE_TOKEN"]
	sign := func(id string) string {
		return testSignedNativeUser(id, env["AI_WEBUI_NATIVE_JWT_SECRET"], time.Now().Unix())
	}
	jwt := sign(id)
	role := "user"
	a.client.Transport = nativeInferenceTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != nativeEligibilityURL || r.Header.Get("X-HHC-Account-Service-Token") != env["AI_WEBUI_ACCOUNT_ADMISSION_TOKEN"] {
			t.Fatal("admission")
		}
		return imageHTTPResult(200, `{"version":1,"userId":"`+id+`","role":"`+role+`","allowed":true}`), nil
	})
	var safety string
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, image.NewGray(image.Rect(0, 0, 1024, 1024))); err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString(pngBuf.Bytes())
	const usage = `"usage":{"input_tokens":5,"input_tokens_details":{"text_tokens":5,"image_tokens":0},"output_tokens":824,"total_tokens":829}`
	good := `{"data":[{"b64_json":"` + encoded + `","revised_prompt":"private"}],` + usage + `}`
	var reply string
	var status, calls int
	var disconnect context.CancelFunc
	a.images.provider.primary = responseService("https://api.openai.com/v1/", &http.Client{Transport: nativeInferenceTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if l.a.ID == "" || r.Method != "POST" || r.URL.String() != "https://api.openai.com/v1/images/generations" || r.Header.Get("Authorization") != "Bearer fixture" || r.Header.Get(nativeUserJWTHeader) != "" || r.Header.Get("X-HHC-AI-Actor") != "" || r.Header.Get("x-policy-id") != "" {
			t.Fatal("upstream isolation")
		}
		var m map[string]any
		if json.NewDecoder(r.Body).Decode(&m) != nil || len(m) != 7 || m["model"] != nativeImageModel || m["n"] != float64(1) || m["quality"] != "low" || m["size"] != "1024x1024" || m["output_format"] != "png" || m["prompt"] != "fixture" {
			t.Fatal("unexpected provider payload")
		}
		safety, _ = m["safety_identifier"].(string)
		if len(safety) != 64 || safety != nativeImageSafetyID(l.a.Actor) || safety == l.a.Actor || strings.Contains(safety, id) {
			t.Fatal("invalid or identifying safety field")
		}
		if disconnect != nil {
			disconnect()
			return nil, context.Canceled
		}
		return imageHTTPResult(status, reply), nil
	})}, option.WithAPIKey("fixture"))
	run := func(bearer, j, body, actor string, code int) {
		t.Helper()
		req := httptest.NewRequest("POST", path, strings.NewReader(body))
		if disconnect != nil {
			ctx, cancel := context.WithCancel(req.Context())
			defer cancel()
			disconnect = cancel
			req = req.WithContext(ctx)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+bearer)
		if j != "" {
			req.Header.Set(nativeUserJWTHeader, j)
		}
		if actor != "" {
			req.Header.Set("X-HHC-AI-Actor", actor)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != code {
			t.Fatalf("status %d want %d", w.Code, code)
		}
		if code == 200 {
			if strings.TrimSpace(w.Body.String()) != `{"data":[{"b64_json":"`+encoded+`"}]}` {
				t.Fatal("unsafe result")
			}
		} else if strings.Contains(w.Body.String(), "private") || strings.Contains(w.Body.String(), "b64_json") {
			t.Fatal("leaked image")
		}
	}
	run(token, "", payload, "", 403)
	run("wrong", jwt, payload, "", 403)
	run(token, jwt, payload, "forged", 400)
	run(token, sign(uuid.NewString()), payload, "", 401)
	run(token, jwt+"!", payload, "", 401)
	role = "disabled"
	run(token, jwt, payload, "", 401)
	role = "admin"
	for _, body := range []string{strings.Replace(payload, "1024x1024", "auto", 1), strings.Replace(payload, "flare", "sunburst", 1), strings.Replace(payload, "low", "high", 1), strings.Replace(payload, ":1", ":2", 1), strings.Replace(payload, "fixture", strings.Repeat("x", 4097), 1), strings.Replace(payload, "fixture", "  ", 1), payload[:len(payload)-1] + `,"image":"https://invalid"}`, payload[:len(payload)-1] + `,"n":1}`, payload[:len(payload)-1] + `,"safety_identifier":"injected"}`} {
		run(token, jwt, body, "", 400)
	}
	slots := s.routes["webui"].slots
	for len(slots) < cap(slots) {
		slots <- struct{}{}
	}
	run(token, jwt, payload, "", 429)
	for len(slots) > 0 {
		<-slots
	}
	if calls != 0 || l.a.ID != "" {
		t.Fatal("charged before admission")
	}
	l.reserveErr = errCap
	run(token, jwt, payload, "", 429)
	if calls != 0 || l.state != "" {
		t.Fatal("provider used despite cap")
	}
	*l = imageLedgerFixture{}
	reply, status = good, 200
	run(token, jwt, payload, "", 200)
	stable := safety
	run(token, sign(id), payload, "", 200)
	if stable != safety {
		t.Fatal("unstable safety ID")
	}
	original := id
	id = uuid.NewString()
	run(token, sign(id), payload, "", 200)
	if stable == safety {
		t.Fatal("shared safety ID")
	}
	id = original
	expected := httptest.NewRequest("POST", "/", nil)
	attachActor(expected, id+"@staff.invalid", env["AI_WEBUI_TOKEN"])
	for _, tc := range []struct {
		name, body       string
		httpStatus, want int
		state            string
		cost             int64
	}{
		{"success", good, 200, 200, "settled", 24745},
		{"invalid png", strings.Replace(good, encoded, "AAAA", 1), 200, 502, "settled", 24745},
		{"url", strings.Replace(good, "revised_prompt", "url", 1), 200, 502, "settled", 24745},
		{"too large", strings.Replace(good, encoded, strings.Repeat("A", base64.StdEncoding.EncodedLen(nativeGeneratedPNGLimit)+4), 1), 200, 502, "settled", 24745},
		{"over hold", strings.NewReplacer("824", "10000", "829", "10005").Replace(good), 200, 502, "settled", 300025},
		{"missing usage", `{"data":[]}`, 200, 502, "unknown", 0},
		{"conflict", strings.Replace(good, "829", "840", 1), 200, 502, "unknown", 0},
		{"unavailable", "{}", 503, 502, "unknown", 0},
		{"exhausted", `{"error":{"code":"insufficient_quota"}}`, 429, 429, "rejected", 0},
		{"settlement failed", good, 200, 503, "settled", 24745},
		{"disconnect", "", 0, 503, "unknown", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			*l = imageLedgerFixture{}
			reply, status, calls = tc.body, tc.httpStatus, 0
			if tc.name == "disconnect" {
				disconnect = func() {}
			}
			if tc.name == "settlement failed" {
				l.finishErr = errors.New("fixture")
			}
			run(token, jwt, payload, "", tc.want)
			if calls != 1 || l.a.Workload != "webui" || l.a.Provider != "openai" || l.a.Model != nativeImageModel || l.a.Actor != expected.Header.Get("X-HHC-AI-Actor") || l.a.Cap != s.caps["openai"] || l.a.Reserve != 286720 || l.state != tc.state || l.cost != tc.cost {
				t.Fatalf("calls %d state %s charge %d", calls, l.state, l.cost)
			}
		})
	}
}
func imageHTTPResult(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
}

func TestNativeImageSharedPostgresCap(t *testing.T) {
	db := testDB(t)
	env := nativeInferenceEnv(t)
	env["AI_WEBUI_NATIVE_IMAGES"] = "true"
	env["AI_OPENAI_MONTHLY_MICROS"] = "286720"
	lookup := func(k string) string { return env[k] }
	s, err := configure(lookup, db)
	if err != nil {
		t.Fatal(err)
	}
	h, err := nativeInferenceHandler(s, lookup)
	if err != nil {
		t.Fatal(err)
	}
	a := h.(*nativeInference)
	id := uuid.NewString()
	a.client.Transport = nativeInferenceTransport(func(r *http.Request) (*http.Response, error) {
		return imageHTTPResult(200, `{"version":1,"userId":"`+id+`","role":"user","allowed":true}`), nil
	})
	calls := 0
	a.images.provider.primary = responseService("https://api.openai.com/v1/", &http.Client{Transport: nativeInferenceTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		return nil, io.ErrUnexpectedEOF
	})}, option.WithAPIKey("fixture"))
	for _, status := range []int{502, 429} {
		req := httptest.NewRequest("POST", nativeInferenceBase+"/images/generations", strings.NewReader(`{"model":"gpt-image-2.6-flare","quality":"low","size":"1024x1024","n":1,"prompt":"fixture"}`))
		req.Header.Set("Authorization", "Bearer "+env["AI_WEBUI_NATIVE_TOKEN"])
		req.Header.Set(nativeUserJWTHeader, testSignedNativeUser(id, env["AI_WEBUI_NATIVE_JWT_SECRET"], time.Now().Unix()))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		a.ServeHTTP(w, req)
		if w.Code != status || calls != 1 {
			t.Fatalf("status %d calls %d", w.Code, calls)
		}
	}
	rows, err := db.report(t.Context())
	if err != nil || len(rows) != 1 || rows[0].State != "unknown" || rows[0].HeldMicros != 286720 || rows[0].Workload != "webui" || rows[0].Provider != "openai" {
		t.Fatal("missing image hold")
	}
	if db.reserve(t.Context(), attempt{ID: uuid.NewString(), Provider: "openai", Workload: "webui", Model: "hhc-chat", Reserve: 1, Cap: 286720}) != errCap {
		t.Fatal("chat did not share held cap")
	}
}
