package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

type nativeInferenceTransport func(*http.Request) (*http.Response, error)

func (f nativeInferenceTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func nativeInferenceEnv(t *testing.T) map[string]string {
	env := configFixture()
	env["AI_WEBUI_TOKEN"] = strings.Repeat("w", 64)
	env["AI_WEBUI_NATIVE_TOKEN"] = strings.Repeat("n", 64)
	env["AI_WEBUI_NATIVE_JWT_SECRET"] = strings.Repeat("j", 64)
	env["AI_WEBUI_ACCOUNT_ADMISSION_TOKEN"] = strings.Repeat("a", 64)
	env["AI_ROUTES_JSON"] = tierFixture(t, env["AI_ROUTES_JSON"])
	return env
}

func testSignedNativeUser(subject, key string, when int64) string {
	return testSignedNativeUserWithID(subject, uuid.NewString(), key, when)
}

func testSignedNativeUserWithID(subject, nativeID, key string, when int64) string {
	encode := base64.RawURLEncoding.EncodeToString
	claims, _ := json.Marshal(map[string]any{"sub": nativeID, "email": subject + "@staff.invalid", "name": "Fixture", "role": "user", "iss": "open-webui", "iat": when, "exp": when + 300})
	unsigned := encode([]byte(`{"alg":"HS256","typ":"JWT"}`)) + "." + encode(claims)
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(unsigned))
	return unsigned + "." + encode(mac.Sum(nil))
}

func TestNativeInferenceActivation(t *testing.T) {
	env := nativeInferenceEnv(t)
	s, err := configure(func(k string) string { return env[k] }, &fakeLedger{})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"AI_WEBUI_NATIVE_TOKEN", "AI_WEBUI_NATIVE_JWT_SECRET", "AI_WEBUI_ACCOUNT_ADMISSION_TOKEN"} {
		value := env[key]
		env[key] = ""
		if _, err := nativeInferenceHandler(s, func(k string) string { return env[k] }); err == nil {
			t.Fatal("partial activation accepted", key)
		}
		env[key] = value
	}
	value := env["AI_WEBUI_NATIVE_TOKEN"]
	env["AI_WEBUI_NATIVE_TOKEN"] = env["AI_WEBUI_TOKEN"]
	if _, err := nativeInferenceHandler(s, func(k string) string { return env[k] }); err == nil {
		t.Fatal("reused legacy token")
	}
	env["AI_WEBUI_NATIVE_TOKEN"] = value
	for _, key := range []string{"AI_WEBUI_NATIVE_TOKEN", "AI_WEBUI_NATIVE_JWT_SECRET", "AI_WEBUI_ACCOUNT_ADMISSION_TOKEN"} {
		delete(env, key)
	}
	if handler, err := nativeInferenceHandler(s, func(k string) string { return env[k] }); err != nil || handler != s {
		t.Fatal("legacy activation changed", err)
	}
}

func TestNativeInferenceBoundaries(t *testing.T) {
	env := nativeInferenceEnv(t)
	ledger := &nativeVectorLedger{}
	s, err := configure(func(k string) string { return env[k] }, ledger)
	if err != nil {
		t.Fatal(err)
	}
	const userA = "f006a66d-8d96-4b22-84fa-3c5b81b5ad51"
	const userB = "8c5c577b-9823-4d85-8ebb-4fd4a0e2ddc2"
	nativeToken := env["AI_WEBUI_NATIVE_TOKEN"]
	legacyToken := env["AI_WEBUI_TOKEN"]
	validJWT := testSignedNativeUser(userA, env["AI_WEBUI_NATIVE_JWT_SECRET"], time.Now().Unix())
	wrongJWT := testSignedNativeUser(userB, env["AI_WEBUI_NATIVE_JWT_SECRET"], time.Now().Unix())
	expiredJWT := testSignedNativeUser(userA, env["AI_WEBUI_NATIVE_JWT_SECRET"], time.Now().Add(-10*time.Minute).Unix())
	wantActor := func(subject string) string {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		attachActor(r, subject+"@staff.invalid", legacyToken)
		return r.Header.Get("X-HHC-AI-Actor")
	}
	var actualPayload map[string]any
	for _, tier := range chatTiers {
		rt := s.routes[tier.Key]
		rt.send = func(_ context.Context, provider string, body []byte) (Result, error) {
			if err := json.Unmarshal(body, &actualPayload); err != nil {
				t.Fatal(err)
			}
			if provider == "openai" {
				return Result{Status: 429, Body: []byte(`{"error":{"code":"insufficient_quota"}}`)}, nil
			}
			return Result{Status: 200, Body: []byte(`{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"fixture"}]}],"usage":{"input_tokens":5,"output_tokens":1}}`)}, nil
		}
		s.routes[tier.Key] = rt
	}
	vector := s.routes["embedding"]
	vector.send = func(_ context.Context, _ string, body []byte) (Result, error) {
		var input map[string]any
		if json.Unmarshal(body, &input) != nil || input["model"] != embeddingModel {
			t.Fatal("embedding route")
		}
		embedding := make([]float32, 1536)
		embedding[0] = 1
		reply, _ := json.Marshal(map[string]any{"model": embeddingModel, "usage": map[string]int{"prompt_tokens": 10, "total_tokens": 10}, "data": []any{map[string]any{"index": 0, "embedding": embedding}}})
		return Result{Status: 200, Body: reply}, nil
	}
	s.routes["embedding"] = vector
	h, err := nativeInferenceHandler(s, func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	a := h.(*nativeInference)
	userInfoOK, eligibleOK := true, true
	infoCalls, eligibilityCalls := 0, 0
	a.client.Transport = nativeInferenceTransport(func(r *http.Request) (*http.Response, error) {
		status := 200
		var body []byte
		switch r.URL.String() {
		case nativeUserInfoURL:
			infoCalls++
			if r.Method != http.MethodGet || r.Header.Get(nativeUserJWTHeader) != "" {
				t.Fatal("identity endpoint received native metadata or wrong method")
			}
			if !userInfoOK || r.Header.Get("Authorization") != "Bearer native-user-access" {
				status = 401
				break
			}
			body, _ = json.Marshal(map[string]any{"sub": userA, "email": "fixture@example.invalid", "email_verified": true, "hhc_webui_email": userA + "@staff.invalid", "auth_version": 1, "roles": []string{"user"}, "name": "Fixture"})
		case nativeEligibilityURL:
			eligibilityCalls++
			if r.Method != http.MethodPost || r.Header.Get("Authorization") != "" || r.Header.Get("X-HHC-Account-Service-Token") != env["AI_WEBUI_ACCOUNT_ADMISSION_TOKEN"] || r.Header.Get("X-HHC-Account-Service-Caller") != "hhc-webui" {
				t.Fatal("private eligibility contract")
			}
			var req map[string]any
			if json.NewDecoder(r.Body).Decode(&req) != nil || req["userId"] != userA || len(req) != 2 {
				t.Fatal("eligibility request")
			}
			if !eligibleOK {
				status = 401
				break
			}
			body, _ = json.Marshal(map[string]any{"version": 1, "userId": userA, "role": "user", "allowed": true})
		default:
			t.Fatal("unapproved identity destination")
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(bytes.NewReader(body))}, nil
	})
	invoke := func(path, method, bearer, signed, body string, extra func(*http.Request)) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		if signed != "" {
			r.Header.Set(nativeUserJWTHeader, signed)
		}
		if method == http.MethodPost {
			r.Header.Set("Content-Type", "application/json")
		}
		if extra != nil {
			extra(r)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := invoke(nativeInferenceBase+"/models", http.MethodGet, nativeToken, "", "", nil); w.Code != 200 || !strings.Contains(w.Body.String(), chatTiers[3].ID) || infoCalls != 0 {
		t.Fatal("service model list", w.Code)
	}
	validChat := `{"model":"hhc-chat","messages":[{"role":"user","content":"fixture"}],"stream":true}`
	if w := invoke(nativeInferenceBase+"/chat/completions", http.MethodPost, "native-user-access", validJWT, validChat, nil); w.Code != 200 || !strings.Contains(w.Body.String(), "[DONE]") || len(ledger.record) != 2 {
		t.Fatal("native SSE completion", w.Code)
	}
	for _, entry := range ledger.record {
		if entry.Workload != "webui" || entry.Actor != wantActor(userA) || entry.Reserve <= 0 {
			t.Fatal("ledger continuity", entry)
		}
	}
	if w := invoke(nativeInferenceBase+"/chat/completions", http.MethodPost, "native-user-access", "", strings.Replace(validChat, "true", "false", 1), nil); w.Code == 200 || len(ledger.record) != 2 {
		t.Fatal("native model without signed context accepted", w.Code)
	}
	for _, tc := range []struct {
		name, path, bearer, jwt string
		extra                   func(*http.Request)
	}{
		{"missing token", nativeInferenceBase + "/chat/completions", "", validJWT, nil},
		{"service-only completion", nativeInferenceBase + "/chat/completions", nativeToken, validJWT, nil},
		{"wrong signing key", nativeInferenceBase + "/chat/completions", "native-user-access", testSignedNativeUser(userA, legacyToken, time.Now().Unix()), nil},
		{"wrong user", nativeInferenceBase + "/chat/completions", "other-user-access", validJWT, nil},
		{"mismatched JWT", nativeInferenceBase + "/chat/completions", "native-user-access", wrongJWT, nil},
		{"expired JWT", nativeInferenceBase + "/chat/completions", "native-user-access", expiredJWT, nil},
		{"spoofed actor", nativeInferenceBase + "/chat/completions", "native-user-access", validJWT, func(r *http.Request) { r.Header.Set("X-HHC-AI-Actor", strings.Repeat("0", 64)) }},
		{"plaintext fallback", nativeInferenceBase + "/chat/completions", "native-user-access", "", func(r *http.Request) { r.Header.Set("X-OpenWebUI-User-Email", userA+"@staff.invalid") }},
		{"multiple signed context", nativeInferenceBase + "/chat/completions", "native-user-access", validJWT, func(r *http.Request) { r.Header.Add(nativeUserJWTHeader, validJWT) }},
		{"multiple bearer", nativeInferenceBase + "/chat/completions", "native-user-access", validJWT, func(r *http.Request) { r.Header.Add("Authorization", "Bearer native-user-access") }},
		{"legacy chat native token", uiBase + "/chat/completions", nativeToken, validJWT, nil},
		{"native dispatch", nativeInferenceBase + "/dispatch", "native-user-access", validJWT, nil},
		{"native worker", nativeInferenceBase + "/worker", "native-user-access", validJWT, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(ledger.record)
			w := invoke(tc.path, http.MethodPost, tc.bearer, tc.jwt, validChat, tc.extra)
			if w.Code < 400 || len(ledger.record) != before || strings.Contains(w.Body.String(), "native-user-access") || strings.Contains(w.Body.String(), nativeToken) {
				t.Fatal("rejected request used provider or leaked identity", w.Code)
			}
		})
	}
	userInfoOK = false
	if w := invoke(nativeInferenceBase+"/chat/completions", http.MethodPost, "native-user-access", validJWT, validChat, nil); w.Code != 401 || len(ledger.record) != 2 {
		t.Fatal("revoked user admitted", w.Code)
	}
	userInfoOK = true
	// Title-generation requests use the same API and budget; model metadata stays in WebUI.
	title := `{"model":"hhc-chat","messages":[{"role":"user","content":"generate title"}],"stream":false,"max_tokens":1000}`
	if w := invoke(nativeInferenceBase+"/chat/completions", http.MethodPost, "native-user-access", validJWT, title, nil); w.Code != 200 || actualPayload["max_output_tokens"] != float64(1000) {
		t.Fatal("native title request contract", w.Code)
	}
	tools := `{"model":"hhc-chat","messages":[{"role":"user","content":"test"},{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"fixture_tool","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call_1","content":"fixture result"}],"stream":true,"tools":[{"type":"function","function":{"name":"fixture_tool","description":"test","parameters":{"type":"object","properties":{}}}}],"tool_choice":"auto","parallel_tool_calls":false}`
	if w := invoke(nativeInferenceBase+"/chat/completions", http.MethodPost, "native-user-access", validJWT, tools, nil); w.Code != 200 || actualPayload["tools"] == nil {
		t.Fatal("native tool loop", w.Code)
	}
	ledger.deny = "openai"
	before := len(ledger.record)
	if w := invoke(nativeInferenceBase+"/chat/completions", http.MethodPost, "native-user-access", validJWT, validChat, nil); w.Code != 429 || len(ledger.record) != before {
		t.Fatal("native credit bypass", w.Code)
	}
	ledger.deny = ""
	validEmbedding := `{"input":["fixture"],"model":"text-embedding-3-small"}`
	if w := invoke(nativeInferenceBase+"/embeddings", http.MethodPost, nativeToken, validJWT, validEmbedding, nil); w.Code != 200 || ledger.record[len(ledger.record)-1].Actor != wantActor(userA) || eligibilityCalls != 1 {
		t.Fatal("attributed native embedding", w.Code)
	}
	if w := invoke(nativeInferenceBase+"/embeddings", http.MethodPost, nativeToken, "", validEmbedding, nil); w.Code != 200 || ledger.record[len(ledger.record)-1].Actor != "" || eligibilityCalls != 1 || ledger.record[len(ledger.record)-1].Workload != "webui" {
		t.Fatal("service-only embedding", w.Code)
	}
	eligibleOK = false
	before = len(ledger.record)
	if w := invoke(nativeInferenceBase+"/embeddings", http.MethodPost, nativeToken, validJWT, validEmbedding, nil); w.Code != 401 || eligibilityCalls != 2 || len(ledger.record) != before {
		t.Fatal("revoked vector eligibility", w.Code)
	}
	if w := invoke(nativeInferenceBase+"/embeddings", http.MethodPost, nativeToken, "", validEmbedding, func(r *http.Request) { r.Header.Set("X-OpenWebUI-User-Id", uuid.NewString()) }); w.Code != 401 || len(ledger.record) != before {
		t.Fatal("plaintext vector identity dropped silently", w.Code)
	}
}

func TestDirectNativeVisionReplay(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 1024, 768))
	img.Set(1, 1, color.RGBA{R: 255, A: 255})
	var raw bytes.Buffer
	if jpeg.Encode(&raw, img, nil) != nil {
		t.Fatal("fixture image")
	}
	url := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(raw.Bytes())
	content := []any{map[string]string{"type": "text", "text": "fixture image"}, map[string]any{"type": "image_url", "image_url": map[string]string{"url": url, "detail": "auto"}}}
	messages := []any{map[string]any{"role": "user", "content": content}, map[string]string{"role": "assistant", "content": "old answer"}, map[string]any{"role": "user", "content": content}}
	body, _ := json.Marshal(map[string]any{"model": alias, "messages": messages, "stream": true})
	converted, ok := nativeReplayInput(bytes.NewReader(body), true)
	if !ok || bytes.Count(converted, []byte(nativeImagePrefix)) != 1 || bytes.Contains(converted, []byte("data:image/jpeg")) || !bytes.Contains(converted, []byte("較早的圖片未送出")) {
		t.Fatal("latest JPEG was not normalized")
	}
	request, _, _ := chatRequest(converted, 4096)
	if request == nil || bytes.Count(request, []byte("input_image")) != 1 {
		t.Fatal("provider rejected normalized vision")
	}
	if _, ok := nativeReplay(bytes.NewReader(body)); ok {
		t.Fatal("legacy accepted raw JPEG")
	}
	bad := bytes.ReplaceAll(body, []byte(url), []byte("https://example.invalid/image.jpg"))
	if _, ok := nativeReplayInput(bytes.NewReader(bad), true); ok {
		t.Fatal("remote URL permitted")
	}
	bad = bytes.ReplaceAll(body, []byte(url), []byte("data:image/jpeg;base64,aW52YWxpZA=="))
	if _, ok := nativeReplayInput(bytes.NewReader(bad), true); ok {
		t.Fatal("invalid JPEG permitted")
	}
}
