package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const attachmentExcel = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"

func attachmentWorkbook(t *testing.T, cell, dimension, target string, padding int, method uint16) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	add := func(name, data string) {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = io.WriteString(w, data); err != nil {
			t.Fatal(err)
		}
	}
	add("xl/workbook.xml", `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="Fixture" sheetId="1" r:id="rId1"/></sheets></workbook>`)
	add("xl/_rels/workbook.xml.rels", `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="`+target+`"/></Relationships>`)
	add("xl/"+target, `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><dimension ref="`+dimension+`"/><sheetData><row><c r="`+cell+`" t="inlineStr"><is><t>SyntheticFixture</t></is></c></row></sheetData></worksheet>`)
	w, err := z.CreateHeader(&zip.FileHeader{Name: "xl/media/fixture.bin", Method: method})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = io.CopyN(w, repeatingAttachmentByte{}, int64(padding)); err != nil || z.Close() != nil {
		t.Fatal("zip padding", err)
	}
	return b.Bytes()
}

type repeatingAttachmentByte struct{}

func (repeatingAttachmentByte) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'x'
	}
	return len(p), nil
}

type attachmentFixture struct {
	gate    *accessGate
	proxy   http.Handler
	auth    atomic.Int32
	forward atomic.Int32
}

func attachmentUser(token string) string {
	switch token {
	case "fixture-alice":
		return nativeFixtureAlice
	case "fixture-bob":
		return nativeFixtureBob
	}
	return ""
}

func attachmentSessionToken(r *http.Request) string {
	if token := nativeBearer(r.Header.Values("Authorization")); token != "" {
		return token
	}
	if cookie, err := r.Cookie("token"); err == nil {
		return cookie.Value
	}
	return ""
}

func setupAttachmentGuard(t *testing.T, forward func(http.ResponseWriter, *http.Request)) *attachmentFixture {
	t.Helper()
	fixture := &attachmentFixture{}
	fixture.gate = &accessGate{client: &http.Client{Transport: nativeInferenceTransport(func(r *http.Request) (*http.Response, error) {
		fixture.auth.Add(1)
		if r.URL.String() != webuiLocal+"/api/v1/auths/" || r.Method != "GET" || r.Header.Get("X-HHC-User-ID") != "" || r.Header.Get("X-Forwarded-Proto") != "https" || r.Body != nil {
			t.Error("unexpected native identity lookup")
		}
		user := attachmentUser(attachmentSessionToken(r))
		if user == "" {
			return nativeFixtureReply(401, "{}")
		}
		return nativeFixtureReply(200, fmt.Sprintf(`{"id":%q,"email":%q,"role":"user"}`, user, user+"@staff.invalid"))
	})}}
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fixture.forward.Add(1)
		forward(w, r)
	}))
	t.Cleanup(host.Close)
	local, _ := url.Parse(host.URL)
	fixture.proxy = gatewayOnly(fixture.gate.nativeIngress(local, http.DefaultTransport))
	return fixture
}

func attachmentMultipart(t *testing.T, name, contentType string, data []byte, metadata bool, extraFile bool) ([]byte, string) {
	t.Helper()
	var b bytes.Buffer
	m := multipart.NewWriter(&b)
	if metadata {
		if err := m.WriteField("metadata", `{"foo":"verbatim metadata"}`); err != nil {
			t.Fatal(err)
		}
	}
	// CreateFormFile uses octet-stream; put the exact fixture Content-Type on
	// the original part instead of allowing MIME inference in the test.
	part, err := m.CreatePart(map[string][]string{"Content-Disposition": {fmt.Sprintf(`form-data; name="file"; filename="%s"`, name)}, "Content-Type": {contentType}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = part.Write(data); err != nil {
		t.Fatal(err)
	}
	if extraFile {
		p, err := m.CreateFormFile("file", "duplicate.xlsx")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = p.Write([]byte("duplicate")); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes(), m.FormDataContentType()
}

func attachmentRequest(body []byte, media, token, cookie string) *http.Request {
	r := httptest.NewRequest("POST", nativeFilesPath+"?process=true&process_in_background=false", bytes.NewReader(body))
	r.Header.Set("Content-Type", media)
	r.Header.Set("X-HHC-WebUI-Origin", uiOrigin)
	r.Header.Set("Origin", uiOrigin)
	r.Header.Set("X-WebUI-Client", "browser")
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if cookie != "" {
		r.Header.Set("Cookie", "token="+cookie+"; oauth_session_id=synthetic")
	}
	return r
}

func TestNativeAttachmentGuardPreservesUpload(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	var expected []byte
	var contentType, auth, cookie string
	var expectedMu sync.Mutex
	fixture := setupAttachmentGuard(t, func(w http.ResponseWriter, r *http.Request) {
		expectedMu.Lock()
		defer expectedMu.Unlock()
		raw, err := io.ReadAll(r.Body)
		if err != nil || !bytes.Equal(raw, expected) || r.Header.Get("Content-Type") != contentType || r.ContentLength != int64(len(expected)) ||
			r.URL.RequestURI() != nativeFilesPath+"?process=true&process_in_background=false" || r.Header.Get("Authorization") != auth || r.Header.Get("Cookie") != cookie ||
			r.Host != "ai.alive.org.tw" || r.Header.Get("X-Forwarded-Proto") != "https" || r.Header.Get("Origin") != uiOrigin || r.Header.Get("X-WebUI-Client") != "browser" {
			t.Error("original upload or session changed")
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Set-Cookie", "token=updated; Secure; HttpOnly")
		_ = json.NewEncoder(w).Encode(map[string]string{"result": "native"})
	})
	valid := attachmentWorkbook(t, "B2", "A1:B2", "worksheets/sheet1.xml", 0, zip.Store)
	for _, item := range []struct {
		name, media, token, cookie string
		body                       []byte
	}{
		{"fixture.xlsx", attachmentExcel, "fixture-alice", "fixture-bob", valid}, // native bearer precedence
		{"fixture.XLSX", "application/octet-stream", "", "fixture-bob", valid},   // browser cookie
		{"fixture.pdf", "application/pdf", "fixture-alice", "fixture-alice", []byte("not an XLSX fixture")},
		{"fixture.txt", "text/plain", "fixture-bob", "", []byte("unchanged \x00 body handed to native")},
	} {
		expectedMu.Lock()
		expected, contentType = attachmentMultipart(t, item.name, item.media, item.body, true, false)
		r := attachmentRequest(expected, contentType, item.token, item.cookie)
		auth, cookie = r.Header.Get("Authorization"), r.Header.Get("Cookie")
		expectedMu.Unlock()
		w := httptest.NewRecorder()
		fixture.proxy.ServeHTTP(w, r)
		if w.Code != 200 || w.Body.String() != "{\"result\":\"native\"}\n" || w.Header().Get("Set-Cookie") == "" {
			t.Fatal("native response changed", item.name, w.Code, w.Body.String())
		}
	}
	if fixture.auth.Load() != 4 || fixture.forward.Load() != 4 {
		t.Fatal("auth or upload forwarding count")
	}
	if entries, err := os.ReadDir(os.TempDir()); err != nil || len(entries) != 0 {
		t.Fatal("visible spool remained", err)
	}
}

func TestNativeAttachmentGuardRejectsSparseAndMalformed(t *testing.T) {
	fixture := setupAttachmentGuard(t, func(w http.ResponseWriter, r *http.Request) { t.Error("invalid attachment reached native service") })
	sparse := attachmentWorkbook(t, "AZ5000", "A1:AZ5000", "worksheets/sheet1.xml", 0, zip.Store)
	for _, test := range []struct {
		name, media string
		data        []byte
		want        int
		duplicate   bool
	}{
		{"fixture.xlsx", attachmentExcel, sparse, 422, false},
		{"fixture.XLSX", "application/octet-stream", sparse, 422, false},
		{"fixture.txt", "text/plain", sparse, 422, false}, // disguised workbook ZIP
		{"fixture.txt", attachmentExcel, []byte("not a spreadsheet"), 422, false},
		{"fixture.xlsx", attachmentExcel, attachmentWorkbook(t, "A1", "A1:AZ5000", "worksheets/sheet1.xml", 0, zip.Store), 422, false},
		{"fixture.xlsx", attachmentExcel, attachmentWorkbook(t, "XFD1048576", "A1", "worksheets/sheet1.xml", 0, zip.Store), 422, false},
		{"fixture.xlsx", attachmentExcel, attachmentWorkbook(t, "AZ5000", "A1", "hidden.xml", 0, zip.Store), 422, false},
		{"fixture.xlsx", attachmentExcel, attachmentWorkbook(t, "A1", "A1", "worksheets/sheet1.xml", nativeAttachmentFileLimit+1, zip.Deflate), 422, false},
		{"fixture.xlsx", attachmentExcel, []byte("malformed zip"), 422, false},
		{"fixture.txt", "text/plain", []byte("valid first part"), 400, true},
		{"fixture.xlsx", attachmentExcel, bytes.Repeat([]byte{'x'}, nativeAttachmentFileLimit+1), 413, false},
	} {
		body, media := attachmentMultipart(t, test.name, test.media, test.data, false, test.duplicate)
		w := httptest.NewRecorder()
		fixture.proxy.ServeHTTP(w, attachmentRequest(body, media, "fixture-alice", ""))
		if w.Code != test.want || strings.Contains(w.Body.String(), "SyntheticFixture") || strings.Contains(w.Body.String(), test.name) {
			t.Fatal("unexpected rejection", test.name, w.Code, test.want, w.Body.String())
		}
	}
	if fixture.forward.Load() != 0 {
		t.Fatal("rejected upload forwarded")
	}
}

func TestNativeAttachmentGuardPreciseLimits(t *testing.T) {
	base := attachmentWorkbook(t, "A1", "A1", "worksheets/sheet1.xml", 0, zip.Store)
	valid := attachmentWorkbook(t, "A1", "A1", "worksheets/sheet1.xml", nativeAttachmentFileLimit-len(base), zip.Store)
	if len(valid) != nativeAttachmentFileLimit {
		t.Fatal("fixture must be exact size", len(valid))
	}
	fixture := setupAttachmentGuard(t, func(w http.ResponseWriter, r *http.Request) {
		p, err := r.MultipartReader()
		if err != nil {
			t.Error(err)
			return
		}
		f, err := p.NextPart()
		if err != nil {
			t.Error(err)
			return
		}
		n, err := io.Copy(io.Discard, f)
		if err != nil || n != nativeAttachmentFileLimit {
			t.Error("boundary file not forwarded", n, err)
		}
		w.WriteHeader(200)
	})
	body, typ := attachmentMultipart(t, "boundary.xlsx", attachmentExcel, valid, false, false)
	w := httptest.NewRecorder()
	r := attachmentRequest(body, typ, "fixture-alice", "")
	fixture.proxy.ServeHTTP(w, r)
	if w.Code != 200 || fixture.forward.Load() != 1 {
		t.Fatal("exact limit rejected", w.Code, w.Body.String())
	}
	// Reject declared oversized and streamed oversized requests without
	// forwarding or making the native parser inspect any bytes.
	w = httptest.NewRecorder()
	r = attachmentRequest(nil, typ, "fixture-alice", "")
	r.ContentLength = nativeAttachmentBodyLimit + 1
	fixture.proxy.ServeHTTP(w, r)
	if w.Code != 413 || fixture.forward.Load() != 1 {
		t.Fatal("known overlimit", w.Code)
	}
	w = httptest.NewRecorder()
	r = attachmentRequest(nil, typ, "fixture-alice", "")
	r.ContentLength = -1
	r.Body = io.NopCloser(io.LimitReader(repeatingAttachmentByte{}, nativeAttachmentBodyLimit+1))
	fixture.proxy.ServeHTTP(w, r)
	if w.Code != 413 || fixture.forward.Load() != 1 {
		t.Fatal("stream overlimit", w.Code)
	}
}

type attachmentBlockingBody struct {
	read      chan struct{}
	close     chan struct{}
	once      sync.Once
	closeOnce sync.Once
}

func (b *attachmentBlockingBody) Read([]byte) (int, error) {
	b.once.Do(func() { close(b.read) })
	<-b.close
	return 0, io.ErrClosedPipe
}

func (b *attachmentBlockingBody) Close() error {
	b.closeOnce.Do(func() { close(b.close) })
	return nil
}

func TestNativeAttachmentGuardAnonymousAndCancellation(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	fixture := setupAttachmentGuard(t, func(http.ResponseWriter, *http.Request) { t.Error("interrupted upload reached native") })
	for _, token := range []string{"", "invalid-session"} {
		body := &attachmentBlockingBody{read: make(chan struct{}), close: make(chan struct{})}
		r := attachmentRequest(nil, "multipart/form-data; boundary=fixture", token, "")
		r.Body, r.ContentLength = body, -1
		w := httptest.NewRecorder()
		fixture.proxy.ServeHTTP(w, r)
		if w.Code != 401 {
			t.Fatal("anonymous upload accepted", w.Code)
		}
		select {
		case <-body.read:
			t.Fatal("anonymous body read")
		default:
		}
	}
	body := &attachmentBlockingBody{read: make(chan struct{}), close: make(chan struct{})}
	r := attachmentRequest(nil, "multipart/form-data; boundary=fixture", "fixture-alice", "")
	r.Body, r.ContentLength = body, -1
	ctx, cancel := context.WithCancel(r.Context())
	done := make(chan struct{})
	go func() { fixture.proxy.ServeHTTP(httptest.NewRecorder(), r.WithContext(ctx)); close(done) }()
	select {
	case <-body.read:
	case <-time.After(time.Second):
		t.Fatal("body did not start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("interrupted request did not finish")
	}
	if entries, err := os.ReadDir(os.TempDir()); err != nil || len(entries) != 0 || fixture.forward.Load() != 0 {
		t.Fatal("interrupted spool or forwarding", err)
	}
}

func TestNativeAttachmentGuardConcurrentBatchAndOtherRoutes(t *testing.T) {
	arrived, release := make(chan struct{}, 10), make(chan struct{})
	fixture := setupAttachmentGuard(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == nativeFilesPath && r.Method == "POST" {
			p, err := r.MultipartReader()
			if err != nil {
				t.Error(err)
				return
			}
			f, err := p.NextPart()
			if err != nil {
				t.Error(err)
				return
			}
			raw, err := io.ReadAll(f)
			if err != nil || string(raw) != attachmentSessionToken(r) {
				t.Error("concurrent upload received another user's data")
			}
			arrived <- struct{}{}
			<-release
		}
		w.WriteHeader(204)
	})
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		token := "fixture-alice"
		if i%2 != 0 {
			token = "fixture-bob"
		}
		body, media := attachmentMultipart(t, "fixture.txt", "text/plain", []byte(token), false, false)
		wg.Go(func() {
			w := httptest.NewRecorder()
			fixture.proxy.ServeHTTP(w, attachmentRequest(body, media, token, ""))
			if w.Code != 204 {
				t.Error("batch upload denied", w.Code)
			}
		})
	}
	for i := 0; i < 10; i++ {
		select {
		case <-arrived:
		case <-time.After(5 * time.Second):
			close(release)
			wg.Wait()
			t.Fatal("ten uploads did not reach native")
		}
	}
	body, media := attachmentMultipart(t, "fixture.txt", "text/plain", []byte("another"), false, false)
	w := httptest.NewRecorder()
	fixture.proxy.ServeHTTP(w, attachmentRequest(body, media, "fixture-alice", ""))
	if w.Code != 429 {
		t.Error("batch bound", w.Code)
	}
	close(release)
	wg.Wait()
	for _, item := range []struct{ method, path string }{{"GET", nativeFilesPath}, {"POST", "/api/v1/files"}, {"POST", "/api/v1/files/upload/dir"}} {
		r := httptest.NewRequest(item.method, item.path+"?fixture=1", strings.NewReader("unchanged"))
		r.Header.Set("X-HHC-WebUI-Origin", uiOrigin)
		w := httptest.NewRecorder()
		fixture.proxy.ServeHTTP(w, r)
		if w.Code != 204 {
			t.Fatal("other route changed", item.path, w.Code)
		}
	}
	if fixture.auth.Load() != 10 || fixture.forward.Load() != 13 {
		t.Fatal("unexpected auth or forwarding", fixture.auth.Load(), fixture.forward.Load())
	}
}
