package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const personalID = "4631ef5f-0106-423a-8f54-9f80eff376c5"
const personalRow = `{"id":"` + personalID + `","user_id":"local","filename":"週報.txt","path":"private-location","meta":{"content_type":"text/plain","size":4,"data":{"hidden":true}},"data":{"status":"completed","content":"test","error":"internal-error"}}`
const personalRef = `{"type":"file","id":"` + personalID + `","url":"` + personalID + `","file":{"data":{"content":"injected"}},"name":"injected","collection_name":"injected","status":"uploaded"}`
const personalFileQuery = "user/search?filename=*&skip=0&limit=50&content=false"

func personalForm(t *testing.T, name string, data []byte, extra bool) *http.Request {
	t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	part, err := w.CreateFormFile("file", name)
	if err != nil {
		t.Fatal(err)
	}
	part.Write(data)
	if extra {
		w.WriteField("metadata", `{"knowledge_id":"not-allowed"}`)
	}
	w.Close()
	r := httptest.NewRequest("POST", nativeFilesPath+"?process=true", &b)
	r.Header.Set("Content-Type", w.FormDataContentType())
	return r
}

func TestNativePersonalUpload(t *testing.T) {
	office := func(root, sheet string) []byte {
		var b bytes.Buffer
		w := zip.NewWriter(&b)
		p, _ := w.Create(root)
		p.Write([]byte("<doc/>"))
		if sheet != "" {
			s, _ := w.Create("xl/worksheets/sheet1.xml")
			s.Write([]byte(sheet))
		}
		if e := w.Close(); e != nil {
			t.Fatal(e)
		}
		return b.Bytes()
	}
	for _, c := range []struct {
		name string
		data []byte
		ok   bool
	}{
		{"週報.txt", []byte("週報"), true}, {"S.MD", []byte("# Test"), true}, {"expenses.csv", []byte("a,b\n1,2"), true},
		{"a.docx", office("word/document.xml", ""), true}, {"a.pptx", office("ppt/presentation.xml", ""), true},
		{"a.xlsx", office("xl/workbook.xml", `<worksheet><c r="A1"/></worksheet>`), true},
		{"sparse.xlsx", office("xl/workbook.xml", `<worksheet><c r="XFD1048576"/></worksheet>`), false},
		{"a.xlsx", office("word/document.xml", ""), false},
		{"x.pdf", append([]byte("%PDF-"), make([]byte, nativeFileSize-5)...), true},
		{"x.pdf", append([]byte("%PDF-"), make([]byte, nativeFileSize-4)...), false},
		{"x.pdf", []byte("plain"), false}, {"x.txt", []byte("a\x00b"), false}, {"x.png", []byte("image"), false}, {"../x.txt", []byte("test"), false}, {"x.csv", nil, false},
	} {
		body, media, name, size := nativeMultipart(personalForm(t, c.name, c.data, false), nil)
		if (body != nil) != c.ok {
			t.Errorf("unexpected multipart decision %s %d", c.name, len(c.data))
		}
		if c.ok && (name != c.name || size != len(c.data) || !strings.HasPrefix(media, "multipart/form-data;")) {
			t.Error(c.name)
		}
	}
	if raw, _, _, _ := nativeMultipart(personalForm(t, "a.txt", []byte("test"), true), nil); raw != nil {
		t.Error("metadata accepted")
	}
}

func TestNativePersonalFiles(t *testing.T) {
	for _, mode := range []struct {
		role      string
		subagents bool
	}{
		{"admin", false}, {"user", false}, {"admin", true}, {"user", true},
	} {
		role := mode.role
		t.Run(fmt.Sprintf("%s/subagents-%t", role, mode.subagents), func(t *testing.T) {
			v := accessSession{access: "account", user: savedID + "@staff.invalid", role: role, localToken: "local-token", expiry: time.Now().Add(time.Minute)}
			g := &accessGate{origin: uiOrigin, subagents: mode.subagents, sessions: map[string]accessSession{"a": v}}
			active, upload, revoked := true, true, false
			row, stored := personalRow, "test"
			writes, deletes := 0, 0
			g.client = &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
				var body string
				if r.URL.String() != accountBase+"/me" && (r.Header.Get("Authorization") != "Bearer local-token" || r.Header.Get(trustedUser) != v.user || r.Header.Get(trustedRole) != "user" || r.Header.Get("Cookie") != "") {
					t.Fatal("local request identity not pinned")
				}
				switch r.URL.String() {
				case accountBase + "/me":
					body = fmt.Sprintf(`{"is_active":%t,"id":%q,"permissions":["ai:webui:use"],"roles":[%q]}`, active, savedID, role)
				case webuiLocal + "/api/v1/auths/":
					body = fmt.Sprintf(`{"email":%q,"role":"user","id":"local","permissions":{"chat":{"temporary_enforced":false,"share":false,"file_upload":%t}}}`, v.user, upload)
				case webuiLocal + historyPath + savedID:
					body = fmt.Sprintf(`{"id":%q,"user_id":"local"}`, savedID)
				case webuiLocal + settingsPath + "?raw=true":
					body = `{"ui":{"memory":false}}`
				case webuiLocal + nativeFilesPath + "?process=true&process_in_background=false":
					if r.Method != "POST" {
						t.Fatal("upload method")
					}
					stream, e := r.MultipartReader()
					if e != nil {
						t.Fatal(e)
					}
					p, e := stream.NextPart()
					if e != nil || p.FileName() != "週報.txt" || p.Header.Get("Content-Type") != "text/plain" {
						t.Fatal("invalid canonical upload")
					}
					b, _ := io.ReadAll(p)
					if _, err := stream.NextPart(); err != io.EOF || string(b) != "test" {
						t.Fatal("extra part")
					}
					writes++
					body = row
				case webuiLocal + nativeFilesPath + personalID:
					if r.Method == "DELETE" {
						deletes++
						body = `{"message":"ok"}`
					} else {
						body = row
					}
					if revoked {
						active = false
					}
				case webuiLocal + nativeFilesPath + personalID + "/content?attachment=true":
					body = stored
				case webuiLocal + nativeFilesPath + personalFileQuery:
					body = "[" + row + "]"
				case webuiLocal + nativeFilesPath + "user/count":
					body = "1"
				default:
					t.Fatal("unexpected upstream", r.URL.Path)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}
			var output, runKey string
			g.backend = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				runKey = r.Header.Get(nativeRunHeader)
				if r.Header.Get(nativeChildHeader) != "" {
					t.Fatal("client-provided child token forwarded")
				}
				data, _ := io.ReadAll(r.Body)
				output = string(data)
				if r.Header.Get("Authorization") != "Bearer local-token" || r.Header.Get(trustedRole) != "user" || strings.Contains(output, "injected") {
					t.Fatal("client-provided file content or wrong identity")
				}
				w.WriteHeader(204)
			})
			send := func(r *http.Request, status int) *httptest.ResponseRecorder {
				t.Helper()
				r.Host = "ai.alive.org.tw"
				r.AddCookie(&http.Cookie{Name: sid, Value: "a"})
				r.Header.Set("Origin", uiOrigin)
				if r.Header.Get("X-Document-Session") == "" && r.Header.Get("Accept") == "" {
					r.Header.Set("X-Document-Session", tabID(r))
				}
				if r.Header.Get("Content-Type") == "" {
					r.Header.Set("Content-Type", "application/json")
				}
				w := httptest.NewRecorder()
				g.ServeHTTP(w, r)
				if w.Code != status {
					t.Fatalf("%s %s status %d expected %d", r.Method, r.URL.Path, w.Code, status)
				}
				if strings.Contains(w.Body.String(), "private-location") || strings.Contains(w.Body.String(), "internal-error") || strings.Contains(w.Body.String(), "hidden") {
					t.Error("private metadata leaked")
				}
				return w
			}
			file := func(method, path string) *http.Request { return httptest.NewRequest(method, nativeFilesPath+path, nil) }
			uploadReq := func() *http.Request { return personalForm(t, "週報.txt", []byte("test"), false) }
			post := func(path, body string) *http.Request {
				return httptest.NewRequest("POST", path, strings.NewReader(body))
			}
			const chat = "/api/chat/completions"
			const refs = "[" + personalRef + "]"
			first := `{"files":` + refs + `,` + strings.Replace(fixtureTurn[1:], `"user_message":{`, `"user_message":{"files":`+refs+`,`, 1)
			next := `{"files":` + refs + `,"chat_id":"` + savedID + `",` + strings.ReplaceAll(fixtureTurn[1:], "null", `"460711b8-78b8-4b1d-87d0-fc5ff67eb82b"`)
			save := `{"chat":{"files":` + refs + `}}`
			upload = false
			send(uploadReq(), 403)
			send(post(chat, first), 403)
			upload = true
			const banners = "/api/v1/configs/banners"
			send(httptest.NewRequest("GET", banners, nil), 204)
			missingTab := httptest.NewRequest("GET", banners, nil)
			missingTab.Header.Set("X-Document-Session", "stale")
			send(missingTab, 403)
			send(post(banners, "{}"), 403)
			send(httptest.NewRequest("GET", banners+"?a=1", nil), 403)
			send(httptest.NewRequest("GET", banners+"/", nil), 403)
			send(httptest.NewRequest("GET", "/api/v1/configs/export", nil), 403)
			stale := file("GET", personalID)
			stale.Header.Set("X-Document-Session", "stale")
			send(stale, 403)
			auth := file("GET", personalID)
			auth.Header.Set("Authorization", "Bearer local-token")
			send(auth, 403)
			send(personalForm(t, "a.txt", []byte("test"), true), 403)
			g.uploading.Store(true)
			send(uploadReq(), 429)
			g.uploading.Store(false)
			if w := send(uploadReq(), 200); strings.Contains(w.Body.String(), `"content":`) {
				t.Error("upload duplicated text")
			}
			for _, p := range []string{personalID, personalID + "/process/status", personalID + "/data/content", "user/count", personalFileQuery} {
				send(file("GET", p), 200)
			}
			if w := send(file("GET", personalID+"/content"), 200); w.Body.String() != "test" || w.Header().Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment") {
				t.Error("unsafe download")
			}
			firstRequest := post(chat, first)
			fakeRun := strings.Repeat("z", 43)
			firstRequest.Header.Set(nativeRunHeader, fakeRun)
			firstRequest.Header.Set(nativeChildHeader, "forged")
			send(firstRequest, 204)
			if runKey == fakeRun || (runKey != "") != mode.subagents {
				t.Fatal("parent delegation grant lost or browser capability forwarded")
			}
			var result struct {
				Files []map[string]any
				User  struct{ Files []map[string]any } `json:"user_message"`
			}
			if json.Unmarshal([]byte(output), &result) != nil || len(result.Files) != 1 || len(result.User.Files) != 1 || result.Files[0]["context"] != "full" || result.User.Files[0]["id"] != personalID {
				t.Error("missing file references")
			}
			for _, pair := range [][2]string{{"週報.txt", "text/plain"}, {"numbers.csv", "text/csv"}, {"sheet.xlsx", nativeMedia("sheet.xlsx")}} {
				row = strings.NewReplacer("週報.txt", pair[0], "text/plain", pair[1]).Replace(personalRow)
				send(post(chat, first), 204)
				if json.Unmarshal([]byte(output), &result) != nil {
					t.Fatal("bad output")
				}
				refs, _ := json.Marshal(result.Files)
				r := file("GET", personalID+"/content")
				r.AddCookie(&http.Cookie{Name: sid, Value: "a"})
				f := &nativeFiles{gate: g, request: r, session: v, owner: "local"}
				if !pythonOwnedFiles(refs, f) || pythonOwnedFiles(refs, nil) {
					t.Fatal("bad Python file owner")
				}
				for _, invalid := range []string{strings.Replace(string(refs), pair[0], "../wrong.txt", 1), strings.Replace(string(refs), `"type":`, `"filename":"other","type":`, 1), `[` + personalRef + `]`} {
					if pythonOwnedFiles([]byte(invalid), f) {
						t.Fatal("forged Python file ref")
					}
				}
				row = strings.Replace(row, `"local"`, `"other"`, 1)
				if pythonOwnedFiles(refs, f) {
					t.Fatal("foreign file mounted")
				}
			}
			row = personalRow
			send(post(chat, next), 204)
			send(post(historyPath+savedID, save), 204)
			send(post(historyPath+savedID, `{"chat":{"files":[]}}`), 204)
			for _, bad := range []string{
				strings.Replace(first, `"type":"file"`, `"type":"url"`, 1), strings.Replace(first, `"url":"`+personalID+`"`, `"url":"https://invalid.example"`, 1),
				strings.Replace(first, personalID, "unknown", 1), strings.Replace(fixtureTurn, `"user_message":{`, `"user_message":{"files":`+refs+`,`, 1),
				`{"model":"hhc-chat","chat_id":"temporary:a","messages":[{"role":"user","content":"test"}],"files":` + refs + `}`,
			} {
				send(post(chat, bad), 403)
			}
			for _, path := range []string{"", "all", "search", personalFileQuery + "&content=true", personalID + "/content?url=anything", personalID + "/content/html", personalID + "/process/status?stream=true"} {
				send(file("GET", path), 403)
			}
			send(file("DELETE", "all"), 403)
			send(file("POST", personalID+"/data/content/update"), 403)
			row = strings.Replace(personalRow, "completed", "failed", 1)
			send(uploadReq(), 422)
			send(post(chat, first), 403)
			row = strings.Replace(personalRow, `"local"`, `"other"`, 1)
			for _, path := range []string{personalID, personalID + "/process/status", personalID + "/content", personalFileQuery} {
				send(file("GET", path), 403)
			}
			send(file("DELETE", personalID), 403)
			send(post(chat, first), 403)
			send(post(chat, next), 403)
			send(post(historyPath+savedID, save), 403)
			if writes != 2 || deletes != 0 {
				t.Fatal("unrequested write or delete")
			}
			// Native previews are plain img elements and cannot set a tab
			// header. They still require the live owner and a verified PNG.
			preview := func() *http.Request {
				r := file("GET", personalID+"/content")
				r.Header.Set("Accept", "image/png,*/*")
				return r
			}
			row = personalRow
			send(preview(), 403)
			stored = string(visionPNG(t, 2, 1))
			row = fmt.Sprintf(`{"id":%q,"user_id":"local","filename":"photo.png","meta":{"content_type":"image/png","size":%d}}`, personalID, len(stored))
			photo := strings.Replace(fixtureTurn, `"user_message":{`, `"user_message":{"files":`+refs+`,`, 1)
			send(post(chat, photo), 204)
			if json.Unmarshal([]byte(output), &result) != nil || len(result.User.Files) != 1 || result.User.Files[0]["content_type"] != "image/png" || result.User.Files[0]["url"] != personalID || strings.Contains(output, "injected") {
				t.Fatal("image reference")
			}
			if w := send(post(chat, strings.Replace(photo, refs, "["+personalRef+","+personalRef+"]", 1)), 400); !strings.Contains(w.Body.String(), "最新一張") {
				t.Fatal("unclear multiple image warning")
			}
			send(post(chat, strings.Replace(photo, `"url":"`+personalID+`"`, `"url":"https://invalid.example"`, 1)), 403)
			send(post(chat, first), 403) // documents only in top-level files
			send(post(historyPath+savedID, save), 403)
			if w := send(preview(), 200); w.Body.String() != stored || w.Header().Get("Content-Type") != "image/png" || w.Header().Get("Cross-Origin-Resource-Policy") != "same-origin" || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
				t.Fatal("unsafe inline response")
			}
			stored = string(visionPNG(t, 900, 2))
			row = fmt.Sprintf(`{"id":%q,"user_id":"local","filename":"photo.png","meta":{"content_type":"image/png","size":%d}}`, personalID, len(stored))
			send(preview(), 403)
			row = strings.Replace(row, "photo.png", "generated-image.png", 1)
			send(preview(), 200)
			staleImage := preview()
			staleImage.Header.Set("X-Document-Session", "stale")
			send(staleImage, 403)
			send(file("GET", personalID+"/data/content"), 403)
			validPNG := stored
			stored = strings.Repeat("x", len(stored))
			send(preview(), 403)
			stored = validPNG
			upload = false
			send(preview(), 403)
			send(post(chat, photo), 403)
			upload = true
			row = strings.Replace(row, `"local"`, `"other"`, 1)
			send(preview(), 403)
			send(post(chat, photo), 403)
			row = strings.Replace(row, `"other"`, `"local"`, 1)
			revoked = true
			send(preview(), 403)
			active = true
			revoked = false
			row = personalRow
			send(file("DELETE", personalID), 200)
			revoked = true
			send(file("DELETE", personalID), 403)
			if deletes != 1 {
				t.Fatal("delete after revocation")
			}
			active = true
			send(post(chat, first), 403)
			active = true
			send(file("GET", personalID+"/data/content"), 403)
		})
	}
}
