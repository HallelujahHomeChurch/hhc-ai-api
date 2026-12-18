package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type memoryDocs map[string][]byte

func (m memoryDocs) list(_ context.Context, p string) ([]object, error) {
	list := []object{}
	for key := range m {
		if strings.HasPrefix(key, p) {
			list = append(list, object{strings.TrimPrefix(key, p), time.Now()})
		}
	}
	return list, nil
}
func (m memoryDocs) get(_ context.Context, k string) ([]byte, error) { return m[k], nil }
func (m memoryDocs) put(_ context.Context, k string, b []byte) error { m[k] = b; return nil }
func (m memoryDocs) remove(_ context.Context, k string) error        { delete(m, k); return nil }

func testDesk(t *testing.T) (*accessGate, *bool) {
	t.Helper()
	active := true
	const id = "11111111-1111-4111-8111-111111111111"
	user := id + "@staff.invalid"
	transport := localIAM(func(r *http.Request) (*http.Response, error) {
		var data string
		switch r.URL.String() {
		case accountBase + "/me":
			data = fmt.Sprintf(`{"id":"%s","is_active":%t,"permissions":["ai:webui:use"]}`, id, active)
		case webuiLocal + "/api/v1/auths/":
			data = fmt.Sprintf(`{"email":"%s","role":"user"}`, user)
		case "http://127.0.0.1:8084/convert":
			if r.Header.Get("Authorization") != "" {
				t.Error("worker received credentials")
			}
			var j job
			json.NewDecoder(r.Body).Decode(&j)
			if j.Kind != "txt" {
				return nil, ErrUnavailable
			}
			if len(j.Data) > 0 {
				j.Text = string(j.Data)
				j.Data = nil
			} else {
				j.Data = []byte(j.Text)
			}
			b, _ := json.Marshal(j)
			data = string(b)
		case "https://ai.invalid" + uiBase + "/chat/completions":
			b, _ := io.ReadAll(r.Body)
			if r.Header.Get("Authorization") != "Bearer fixture" || strings.Contains(string(b), user) || !bytes.Contains(b, []byte("fixture document")) {
				t.Error("wrong AI boundary")
			}
			data = `{"choices":[{"message":{"role":"assistant","content":"updated content"}}]}`
		default:
			return nil, ErrUnavailable
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data))}, nil
	})
	client := &http.Client{Transport: transport}
	d := &desk{master: []byte(opaque()), store: memoryDocs{}, slots: make(chan struct{}, 2), scan: func(context.Context, []byte) error { return nil }, client: client, ai: "https://ai.invalid", token: "fixture"}
	g := &accessGate{origin: "https://hhc-webui.fixture.ts.net", client: client, desk: d, sessions: map[string]accessSession{"session": {expiry: time.Now().Add(time.Minute), access: "account", localToken: "local", user: user, role: "user"}}}
	return g, &active
}
func TestDeskAdmissionAndVersioning(t *testing.T) {
	g, active := testDesk(t)
	digest := sha256.Sum256([]byte("desk:session"))
	tab := hex.EncodeToString(digest[:])
	call := func(op, body, token string, code int) *httptest.ResponseRecorder {
		method := "POST"
		if op == "" {
			method = "GET"
		}
		req := httptest.NewRequest(method, deskPath+op, strings.NewReader(body))
		req.Host = strings.TrimPrefix(g.origin, "https://")
		req.AddCookie(&http.Cookie{Name: sid, Value: "session"})
		req.Header.Set("Origin", g.origin)
		req.Header.Set("X-Document-Session", token)
		req.Header.Set("X-Document-Type", "txt")
		w := httptest.NewRecorder()
		g.ServeHTTP(w, req)
		if w.Code != code {
			t.Fatalf("%s: %d", op, w.Code)
		}
		return w
	}
	page := call("", "", "", 200)
	if !strings.Contains(page.Body.String(), tab) || page.Header().Get("Content-Security-Policy") == "" {
		t.Fatal("missing tab binding")
	}
	call("/upload", "fixture document", "other", 403)
	scan := g.desk.scan
	g.desk.scan = func(context.Context, []byte) error { return ErrUnavailable }
	call("/upload", "fixture document", tab, 422)
	g.desk.scan = scan
	var orig object
	json.Unmarshal(call("/upload", "fixture document", tab, 200).Body.Bytes(), &orig)
	if orig.ID == "" {
		t.Fatal("missing upload")
	}
	for k, v := range g.desk.store.(memoryDocs) {
		if strings.Contains(k, "@") || bytes.Contains(v, []byte("fixture document")) {
			t.Fatal("plaintext")
		}
	}
	b, _ := json.Marshal(command{IDs: []string{orig.ID}, Question: "update", Format: "txt"})
	var updated answer
	json.Unmarshal(call("/ask", string(b), tab, 200).Body.Bytes(), &updated)
	if updated.File == nil || updated.File.ID == orig.ID {
		t.Fatal("version")
	}
	for id, expected := range map[string]string{orig.ID: "fixture document", updated.File.ID: "updated content"} {
		data := fmt.Sprintf(`{"ids":[%q]}`, id)
		if call("/download", data, tab, 200).Body.String() != expected {
			t.Fatal("bad download")
		}
		call("/delete", data, tab, 200)
		call("/download", data, tab, 422)
	}
	if call("/list", "{}", tab, 200).Body.String() != "[]\n" {
		t.Fatal("delete")
	}
	*active = false
	call("/list", "{}", tab, 403)
}

func TestDeskIsolationAndQuota(t *testing.T) {
	g, _ := testDesk(t)
	d := g.desk
	ctx := t.Context()
	f, e := d.save(ctx, "user", "txt", []byte("hello"))
	if e != nil {
		t.Fatal(e)
	}
	raw, _ := d.store.get(ctx, d.prefix("user")+f.ID)
	d.store.put(ctx, d.prefix("admin")+f.ID, raw)
	if _, e = d.load(ctx, "admin", f.ID); e == nil {
		t.Fatal("cross account")
	}
	if _, e = d.load(ctx, "user", "../"+f.ID); e == nil {
		t.Fatal("bad ID")
	}
	for i := 1; i < maxFiles; i++ {
		if _, e = d.save(ctx, "user", "txt", []byte("hello")); e != nil {
			t.Fatal(e)
		}
	}
	if _, e = d.save(ctx, "user", "txt", []byte("hello")); e == nil {
		t.Fatal("quota")
	}
	for _, c := range []command{{Question: "hi", Format: "shell"}, {Question: "hi", History: []turn{{"system", "hi"}, {"user", "hi"}}}, {Question: "hi", IDs: []string{f.ID, f.ID}}} {
		if _, e := d.ask(ctx, "user", c, func() bool { return true }); e == nil {
			t.Fatal("invalid job")
		}
	}
}
func TestDocumentImage(t *testing.T) {
	var buf bytes.Buffer
	png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 3, 3)))
	for _, v := range []any{buf.Bytes(), "https://example.invalid", "not-png"} {
		raw, _ := json.Marshal(map[string]any{"model": alias, "document_png": v, "messages": []turn{{"user", "describe"}}})
		body, _ := chatRequest(raw, 4096)
		m, _ := validate(body, "webui", 4096)
		_, valid := v.([]byte)
		if (m != nil) != valid {
			t.Fatal("png gate")
		}
	}
}
func TestScanProtocol(t *testing.T) {
	for _, v := range []string{"stream: OK\x00", "stream: virus FOUND\x00", "error", ""} {
		var out bytes.Buffer
		rw := struct {
			io.Reader
			io.Writer
		}{strings.NewReader(v), &out}
		e := scanStream(rw, []byte("fixture"))
		if (e == nil) != (v == "stream: OK\x00") || out.String() != "zINSTREAM\x00\x00\x00\x00\x07fixture\x00\x00\x00\x00" {
			t.Fatal("scan protocol")
		}
	}
}
