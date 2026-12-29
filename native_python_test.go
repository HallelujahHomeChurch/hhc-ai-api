package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPublicPyodideAssetsOnly(t *testing.T) {
	calls := 0
	g := &accessGate{origin: uiOrigin, backend: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if len(r.Header) != 0 || len(r.Cookies()) != 0 || !pyodideAsset(r) {
			t.Fatal("credentials or non-static request forwarded")
		}
		w.WriteHeader(200)
	})}
	request := func(method, path, origin string) int {
		r := httptest.NewRequest(method, path, nil)
		r.Host = strings.TrimPrefix(uiOrigin, "https://")
		r.Header.Set("Origin", origin)
		r.Header.Set("Authorization", "Bearer untrusted")
		r.Header.Set(trustedUser, "somebody@staff.invalid")
		r.AddCookie(&http.Cookie{Name: sid, Value: "private"})
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r)
		return w.Code
	}
	for _, path := range []string{"/pyodide/pyodide.js", "/pyodide/pyodide.asm.mjs", "/pyodide/pyodide.asm.wasm", "/pyodide/pyodide-lock.json", "/pyodide/python_stdlib.zip", "/pyodide/python_pptx-1.0.2-py3-none-any.whl"} {
		if request("GET", path, "null") != 200 || request("HEAD", path, "") != 200 {
			t.Fatal(path)
		}
	}
	prior := calls
	for _, path := range []string{"/pyodide/", "/pyodide/package.json", "/pyodide/console.html", "/pyodide/pyodide.js.map", "/pyodide/../api/config", "/pyodide/a%2fb.whl", "/pyodide/x.whl?x=1", "/pyodide/x.whl?", "/api/v1/auths/", "/api/v1/files/", "/hhc/nas"} {
		if request("GET", path, "null") != 403 {
			t.Fatal("nonasset", path)
		}
	}
	if request("POST", "/pyodide/x.whl", "null") != 403 || request("GET", "/pyodide/x.whl", "https://other.invalid") != 403 || calls != prior {
		t.Fatal("method or origin bypass")
	}
	for path, media := range map[string]string{"pyodide.js": "text/javascript", "pyodide.asm.wasm": "application/wasm", "pyodide-lock.json": "application/json", "python_stdlib.zip": "application/zip", "x.whl": "application/octet-stream"} {
		res := &http.Response{StatusCode: 200, Request: httptest.NewRequest("GET", "/pyodide/"+path, nil), ContentLength: 10,
			Header: http.Header{"Set-Cookie": {"private=testing"}, "Access-Control-Allow-Credentials": {"true"}}}
		if pyodideResponse(res) != nil || res.Header.Get("Content-Type") != media || res.Header.Get("Set-Cookie") != "" || res.Header.Get("Access-Control-Allow-Credentials") != "" || res.Header.Get("Access-Control-Allow-Origin") != "*" {
			t.Fatal("unsafe asset response", path)
		}
		res.ContentLength = pythonAssetLimit + 1
		if pyodideResponse(res) == nil {
			t.Fatal("unbounded asset")
		}
	}
}

func TestPythonExecutionSocketOwnership(t *testing.T) {
	g := &accessGate{}
	v := accessSession{localToken: "fixture"}
	request := func(owner, socket, method, packet string) *http.Request {
		r := httptest.NewRequest(method, pollingPath+"?EIO=4&transport=polling&sid="+socket, strings.NewReader(packet))
		r.AddCookie(&http.Cookie{Name: sid, Value: owner})
		return r
	}
	const first, second = "engine_one", "engine_two"
	tab := tabID(request("one", first, "GET", ""))
	other := tabID(request("two", second, "GET", ""))
	for _, entry := range []struct{ sid, tab string }{{first, tab}, {second, other}} {
		res := &http.Response{Body: io.NopCloser(strings.NewReader(`0{"sid":"` + entry.sid + `"}`))}
		if g.polls.register(res, entry.tab) != nil {
			t.Fatal("handshake")
		}
	}
	const namespace = "socket_one"
	makeEvent := func(id, eventType, socket, files string) string {
		return `42` + id + `["events",{"chat_id":"temporary:example","message_id":"` + savedID +
			`","data":{"type":"` + eventType + `","data":{"id":"` + savedID + `","code":"2+2","session_id":"` + socket + `","files":` + files + `}}}]`
	}
	observe := func(packet string, reject bool) {
		res := &http.Response{StatusCode: 200, Request: request("one", first, "GET", ""), Body: io.NopCloser(strings.NewReader(packet)), ContentLength: int64(len(packet))}
		if denied := g.polls.observe(res, tab) != nil; denied != reject {
			t.Fatal("observe")
		}
		forwarded, _ := io.ReadAll(res.Body)
		if string(forwarded) != packet {
			t.Fatal("modified upstream event")
		}
	}
	observe(`40{"sid":"`+namespace+`"}`, false)
	if !g.polls.ownsSocket(tab, namespace) || g.polls.ownsSocket(other, namespace) {
		t.Fatal("namespace not tied to Account session")
	}
	const ack = `[{"stdout":"4\n","stderr":null,"result":4}]`
	send := func(id, body string) bool { return g.polling(request("one", first, "POST", "43"+id+body), v) }
	observe(makeEvent("1", "confirmation", namespace, "[]"), false)
	observe(makeEvent("2", "execute:python", "socket_other", "[]"), true)
	observe(makeEvent("3", "execute:python", namespace, `[{"id":"file"}]`), true)
	observe(makeEvent("4", "confirmation", namespace, `["execute:python"]`), false)
	for _, id := range []string{"1", "2", "3", "4"} {
		if send(id, ack) {
			t.Fatal("unissued Python ack", id)
		}
	}
	observe(makeEvent("5", "execute:python", namespace, "[]"), false)
	if g.polling(request("two", first, "POST", "435"+ack), v) || g.polling(request("two", second, "POST", "435"+ack), v) || send("5", `[true]`) || send("5", `[{"stdout":"x","stderr":null,"result":1,"extra":2}]`) {
		t.Fatal("cross-owner or forged ack")
	}
	if g.polling(request("one", first, "POST", "435"+ack+"\x1e42[\"other\",{}]"), v) || !send("5", ack) || send("5", ack) {
		t.Fatal("invalid packet must not consume an ack; replay must fail")
	}
	// A real small synthetic chart may exceed the previous 64 KiB packet cap.
	img := image.NewRGBA(image.Rect(0, 0, 180, 180))
	random := rand.New(rand.NewSource(7))
	for i := range img.Pix {
		img.Pix[i] = byte(random.Intn(256))
	}
	var encoded bytes.Buffer
	if png.Encode(&encoded, img) != nil {
		t.Fatal("synthetic PNG")
	}
	payload, _ := json.Marshal([]any{map[string]any{"stdout": "data:image/png;base64," + base64.StdEncoding.EncodeToString(encoded.Bytes()) + "\n", "stderr": nil, "result": nil}})
	if len(payload) <= 65536 || !validPythonOutput(string(payload)) {
		t.Fatal("fixture must exceed the previous cap")
	}
	observe(makeEvent("6", "execute:python", namespace, "null"), false)
	if !send("6", string(payload)) || send("6", string(payload)) {
		t.Fatal("bounded chart ack or replay")
	}
	observe(makeEvent("7", "execute:python", namespace, "[]"), false)
	for _, invalid := range []string{`[{"stdout":"data:image/png;base64,AAAA","stderr":null,"result":null}]`, `[{"stdout":"` + strings.Repeat("a", pythonTextLimit+1) + `","stderr":null,"result":null}]`, `[{"stdout":null,"stderr":null,"result":{"duplicate":1,"duplicate":2}}]`} {
		if send("7", invalid) {
			t.Fatal("malformed or excessive output")
		}
	}
	if !send("7", ack) {
		t.Fatal("valid ack after rejected payload")
	}
}

func TestPythonNativeFeatureAndFilesPanel(t *testing.T) {
	for _, method := range []string{"GET", "POST"} {
		for _, path := range []string{"/api/v1/code/execute", "/api/v1/terminal/execute", "/api/v1/tether", "/api/v1/automations", "/api/v1/files/"} {
			if !blockedManagement(method, path) {
				t.Fatal("server execution or generic file API opened", method, path)
			}
		}
	}
	const temporary = `{"chat_id":"temporary:abc","model":"hhc-chat","session_id":"socket_one","messages":[{"role":"user","content":"test"}],"features":{"code_interpreter":true,"memory":true,"machine":true}}`
	for _, enabled := range []nativeFeatures{{}, {pythonSession: func(s string) bool { return s == "socket_one" }}, {pythonSession: func(string) bool { return false }}} {
		r := httptest.NewRequest("POST", "/api/chat/completions", strings.NewReader(temporary))
		if !filterChat(r, defaultPolicy, nil, nil, enabled) {
			if enabled.pythonSession == nil || enabled.pythonSession("socket_one") {
				t.Fatal("unexpected rejection")
			}
			continue
		}
		var body struct{ Features map[string]bool }
		if json.NewDecoder(r.Body).Decode(&body) != nil || body.Features["memory"] || body.Features["machine"] || body.Features["code_interpreter"] != (enabled.pythonSession != nil) {
			t.Fatal("feature projection")
		}
	}
	fileTab := `{"id":"` + savedID + `","kind":"files","label":"Files"}`
	for _, pair := range []struct {
		part string
		want bool
	}{
		{fileTab, true}, {strings.Replace(fileTab, `"kind":"files"`, `"kind":"files","machineId":"remote"`, 1), false},
		{strings.Replace(fileTab, `"kind":"files"`, `"kind":"files","path":"/etc/passwd"`, 1), false},
		{fileTab + "," + fileTab, false},
	} {
		body := strings.Replace(chatViewFixture, `"label":"聊天"}]`, `"label":"聊天"},`+pair.part+`]`, 1)
		r := httptest.NewRequest("POST", historyPath+savedID+"/view", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if privateChatView(r) != pair.want {
			t.Fatal("file tab", pair.part)
		}
	}
}
