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

	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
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
	const otherID = "22222222-2222-4222-8222-222222222222"
	transport := localIAM(func(r *http.Request) (*http.Response, error) {
		var data string
		switch r.URL.String() {
		case accountBase + "/me":
			if r.Header.Get("Authorization") == "Bearer second" {
				data = fmt.Sprintf(`{"id":"%s","is_active":true,"roles":["admin"]}`, otherID)
				break
			}
			data = fmt.Sprintf(`{"id":"%s","is_active":%t,"permissions":["ai:webui:use"]}`, id, active)
		case webuiLocal + "/api/v1/auths/":
			if r.Header.Get("Authorization") == "Bearer admin" {
				data = fmt.Sprintf(`{"email":"%s@staff.invalid","role":"user"}`, otherID)
				break
			}
			data = fmt.Sprintf(`{"email":"%s","role":"user"}`, user)
		case "http://127.0.0.1:8084/convert":
			if r.Header.Get("Authorization") != "" {
				t.Error("worker received credentials")
			}
			var j job
			json.NewDecoder(r.Body).Decode(&j)
			if (j.Kind != "txt" && j.Kind != "pptx") || strings.ContainsRune(string(j.Data), 0) {
				return nil, ErrUnavailable
			}
			if len(j.Data) > 0 {
				j.Text = string(j.Data)
				j.Data = nil
			} else {
				j.Data = []byte(j.Text)
				j.Text = ""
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
	d := &desk{master: []byte(opaque()), store: memoryDocs{}, slots: make(chan struct{}, 2), client: client, ai: "https://ai.invalid", token: "fixture"}
	g := &accessGate{origin: "https://ai.alive.org.tw", client: client, desk: d, sessions: map[string]accessSession{"session": {expiry: time.Now().Add(time.Minute), access: "account", localToken: "local", user: user, role: "user"}}}
	g.sessions["other"] = accessSession{expiry: time.Now().Add(time.Minute), access: "second", localToken: "admin", user: otherID + "@staff.invalid", role: "admin"}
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
	call("", "", "", 403)
	call("/check", "", tab, 200)
	call("/upload", "fixture document", "other", 403)
	call("/upload", "invalid\x00document", tab, 422)
	call("/upload", " ", tab, 422)
	if len(g.desk.store.(memoryDocs)) != 0 {
		t.Fatal("unparsed upload retained")
	}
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
	f, e := d.save(ctx, "user", "txt", []byte("hello"), func() bool { return true })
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
		if _, e = d.save(ctx, "user", "txt", []byte("hello"), func() bool { return true }); e != nil {
			t.Fatal(e)
		}
	}
	if _, e = d.save(ctx, "user", "txt", []byte("hello"), func() bool { return true }); e == nil {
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
		body, _, _ := chatRequest(raw, 4096)
		m, _ := validate(body, "webui", 4096)
		_, valid := v.([]byte)
		if (m != nil) != valid {
			t.Fatal("png gate")
		}
	}
}

type revokeReader struct {
	io.Reader
	active *bool
}

func (r revokeReader) Read(b []byte) (int, error) { *r.active = false; return r.Reader.Read(b) }

func TestDeskTwoAccountsAndRevocation(t *testing.T) {
	g, active := testDesk(t)
	send := func(session, op, tab string, body io.Reader, code int) string {
		req := httptest.NewRequest("POST", deskPath+"/"+op, body)
		req.Host = strings.TrimPrefix(g.origin, "https://")
		req.Header.Set("Origin", g.origin)
		req.AddCookie(&http.Cookie{Name: sid, Value: session})
		sum := sha256.Sum256([]byte("desk:" + tab))
		req.Header.Set("X-Document-Session", hex.EncodeToString(sum[:]))
		w := httptest.NewRecorder()
		g.ServeHTTP(w, req)
		if w.Code != code {
			t.Fatalf("%s %s got %d want %d", session, op, w.Code, code)
		}
		return w.Body.String()
	}
	for owner, peer := range map[string]string{"other": "session", "session": "other"} {
		user := g.sessions[owner].user
		obj, e := g.desk.save(t.Context(), user, "txt", []byte("fixture document"), func() bool { return true })
		if e != nil {
			t.Fatal(e)
		}
		b := fmt.Sprintf(`{"ids":[%q],"question":"compare"}`, obj.ID)
		send(peer, "check", owner, nil, 403)
		if strings.Contains(send(peer, "list", peer, strings.NewReader("{}"), 200), obj.ID) {
			t.Fatal("cross-account listing")
		}
		for _, op := range []string{"ask", "download", "delete"} {
			code := 422
			if op == "delete" {
				code = 200
			}
			send(peer, op, peer, strings.NewReader(b), code)
		}
		send(owner, "download", owner, strings.NewReader(b), 200)
		if owner == "session" {
			send(owner, "delete", owner, revokeReader{strings.NewReader(b), active}, 403)
			*active = true
			send(owner, "download", owner, strings.NewReader(b), 200)
		}
	}
	count := len(g.desk.store.(memoryDocs))
	*active = false
	if _, e := g.desk.save(t.Context(), "user", "txt", []byte("test"), func() bool { return *active }); e == nil || len(g.desk.store.(memoryDocs)) != count {
		t.Fatal("revoked before save")
	}
}

func TestDeskConverterOutage(t *testing.T) {
	g, _ := testDesk(t)
	f, e := g.desk.save(t.Context(), "u", "txt", []byte("fixture document"), func() bool { return true })
	if e != nil {
		t.Fatal(e)
	}
	g.desk.client = &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "127.0.0.1:8084" {
			t.Fatal("model received data during outage")
		}
		return nil, ErrUnavailable
	})}
	if _, e = g.desk.ask(t.Context(), "u", command{IDs: []string{f.ID}, Question: "compare"}, func() bool { return true }); e == nil {
		t.Fatal("converter outage")
	}
}

// Exercise SDK metadata parsing against synthetic Azure responses. An
// inactive owner's expired document must be swept without a login, and
// reads must fail even before the sweep. Unrelated objects stay intact.
func TestDocumentExpiration(t *testing.T) {
	prefix := strings.Repeat("a", 64) + "/"
	old := prefix + opaque() + ".txt"
	fresh := prefix + opaque() + ".pdf"
	expired := time.Now().UTC().Add(-lifetime).Format(http.TimeFormat)
	now := time.Now().UTC().Format(http.TimeFormat)
	var removed []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/documents/")
		if r.URL.Query().Get("comp") == "list" {
			w.Header().Set("Content-Type", "application/xml")
			io.WriteString(w, "<EnumerationResults><Blobs>")
			for name, date := range map[string]string{old: expired, fresh: now, "other/" + opaque() + ".txt": expired} {
				fmt.Fprintf(w, "<Blob><Name>%s</Name><Properties><Creation-Time>%s</Creation-Time></Properties></Blob>", name, date)
			}
			io.WriteString(w, "</Blobs><NextMarker/></EnumerationResults>")
			return
		}
		if r.Method == "DELETE" {
			removed = append(removed, path)
			w.WriteHeader(202)
			return
		}
		if path == old {
			w.Header().Set("x-ms-creation-time", expired)
		} else if path == fresh {
			w.Header().Set("x-ms-creation-time", now)
		}
		io.WriteString(w, "body")
	}))
	defer srv.Close()
	client, err := azblob.NewClientWithNoCredential(srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := blobStore{client}
	for _, name := range []string{old, "missing-metadata"} {
		if _, err := store.get(t.Context(), name); err == nil {
			t.Fatal("expired object admitted")
		}
	}
	if b, err := store.get(t.Context(), fresh); err != nil || string(b) != "body" {
		t.Fatal("fresh object rejected", err)
	}
	items, err := store.list(t.Context(), "")
	if err != nil || len(items) != 0 || len(removed) != 1 || removed[0] != old {
		t.Fatal("unexpected sweep", err, len(items), len(removed))
	}
}
