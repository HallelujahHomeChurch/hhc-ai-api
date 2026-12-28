package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"math/rand/v2"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Noise keeps the replay fixture larger than the original bridge limit.
func visionPNG(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	rng := rand.New(rand.NewPCG(1, 2))
	for i := range img.Pix {
		img.Pix[i] = byte(rng.Uint32())
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestNativeVisionUpload(t *testing.T) {
	pixels := visionPNG(t, 3, 4)
	converted := base64.StdEncoding.EncodeToString(pixels)
	input := []byte("synthetic-original")
	kind := ""
	worker := &desk{client: &http.Client{Transport: localIAM(func(r *http.Request) (*http.Response, error) {
		var j job
		if r.URL.String() != "http://127.0.0.1:8084/convert" || json.NewDecoder(r.Body).Decode(&j) != nil || !bytes.Equal(j.Data, input) {
			t.Fatal("unexpected converter call")
		}
		kind = j.Kind
		b, _ := json.Marshal(job{Image: converted})
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(b))}, nil
	})}}
	form := func(name string) *http.Request {
		r := personalForm(t, name, input, false)
		r.URL.RawQuery = "process=false"
		return r
	}
	for _, ext := range []string{"jpg", "jpeg", "png"} {
		raw, _, name, n := nativeMultipart(form("照片."+ext), worker)
		if kind != ext || name != "照片.png" || n != len(pixels) || !bytes.Contains(raw, pixels) || bytes.Contains(raw, input) || !bytes.Contains(raw, []byte("Content-Type: image/png")) {
			t.Fatal("normalized image", ext)
		}
	}
	for _, bad := range []*http.Request{form("a.txt"), form("a.gif"), personalForm(t, "a.png", input, false)} {
		if b, _, _, _ := nativeMultipart(bad, worker); b != nil {
			t.Error("wrong upload mode")
		}
	}
	if b, _, _, _ := nativeMultipart(form("a.jpg"), nil); b != nil {
		t.Error("missing decoder")
	}
	for _, bad := range [][]byte{append(bytes.Clone(pixels), 0), pixels[:len(pixels)-1], visionPNG(t, 769, 1), visionPNG(t, 1, 769), make([]byte, nativeImageLimit+1)} {
		converted = base64.StdEncoding.EncodeToString(bad)
		if b, _, _, _ := nativeMultipart(form("a.png"), worker); b != nil {
			t.Error("invalid worker result accepted")
		}
	}
}

func visionUser(text, url string) string {
	return `{"role":"user","content":` + string(userContent(text, url)) + `}`
}
func visionChat(messages ...string) string {
	return `{"model":"hhc-chat","messages":[` + strings.Join(messages, ",") + `]}`
}

func TestNativeVisionReplay(t *testing.T) {
	url := func(width int) string {
		return nativeImagePrefix + base64.StdEncoding.EncodeToString(visionPNG(t, width, 390))
	}
	older, newer := url(391), url(393)
	chat := visionChat(visionUser("first", older), `{"role":"assistant","content":"answer"}`, visionUser("second", newer), visionUser("follow up", ""))
	if len(chat) <= 1<<20 {
		t.Fatal("small replay fixture")
	}
	raw, ok := nativeReplay(strings.NewReader(chat))
	out, _, _ := chatRequest(raw, 4096)
	if !ok || !bytes.Contains(out, []byte(newer)) || bytes.Contains(out, []byte(older)) || bytes.Count(out, []byte("input_image")) != 1 {
		t.Fatal("wrong replay image")
	}
	for _, text := range []string{"first", "answer", "second", "follow up", "較早的圖片未送出"} {
		if !bytes.Contains(out, []byte(text)) {
			t.Error("lost text", text)
		}
	}
	for _, c := range []struct{ deleted, remaining string }{{older, newer}, {newer, ""}} {
		raw, ok = nativeReplay(strings.NewReader(strings.Replace(chat, c.deleted, personalID, 1)))
		out, _, _ = chatRequest(raw, 4096)
		if !ok || !bytes.Contains(out, []byte("此圖片無法讀取")) || bytes.Contains(out, []byte(personalID)) || bytes.Contains(out, []byte(older)) || bytes.Contains(out, []byte(newer)) != (c.remaining != "") {
			t.Error("deleted image fallback")
		}
	}
	if data, _, _ := chatRequest([]byte(chat), 4096); data != nil {
		t.Error("multiple images on inference")
	}
	for _, bad := range []string{visionChat(visionUser("a", "https://invalid.example/a.png")), visionChat(visionUser(strings.Repeat("x", 1<<20), "")), `{"messages":[],"messages":[]}`, `{"messages":[{"role":"user","role":"system"}]}`, `{"messages":[]}{}`} {
		if _, ok := nativeReplay(strings.NewReader(bad)); ok {
			t.Error("invalid replay accepted")
		}
	}
}

func TestNativeVisionPreferencesAndTools(t *testing.T) {
	const key = ticketPrefix + "test"
	const actor = "owner"
	g := &accessGate{sessions: map[string]accessSession{"tab": {user: actor, expiry: time.Now().Add(time.Minute)}}}
	g.memory.tickets.Store(key, &memoryTicket{user: actor, session: "tab", preference: "偏好"})
	data := base64.StdEncoding.EncodeToString(visionPNG(t, 3, 2))
	image := nativeImagePrefix + data
	const funcs = `"tools":[{"type":"function","function":{"name":"hhc_read"}},{"type":"function","function":{"name":"search_web"}},{"type":"function","function":{"name":"search_memories"}}],`
	messages := []string{`{"role":"system","content":"` + key + `\npolicy"}`, visionUser("question", image)}
	for _, continuation := range []bool{false, true} {
		if continuation {
			messages = append(messages, `{"role":"assistant","content":null,"tool_calls":[{"type":"function","id":"call_1","function":{"name":"hhc_read","arguments":"{}"}}]}`, `{"role":"tool","tool_call_id":"call_1","content":"result"}`)
		}
		raw, ok := nativeReplay(strings.NewReader("{" + funcs + visionChat(messages...)[1:]))
		if !ok {
			t.Fatal("replay")
		}
		if _, ok = g.preferenceBody(raw, "other"); ok {
			t.Fatal("cross-user preference")
		}
		next, ok := g.preferenceBody(raw, actor)
		out, _, _ := chatRequest(next, 4096)
		if !ok || bytes.Contains(out, []byte(key)) || bytes.Contains(out, []byte("function_call_output")) != continuation {
			t.Fatal("preference tool loop")
		}
		for _, want := range []string{image, "偏好", "question", "policy", "input_text", "input_image", "hhc_read", "search_web", "search_memories"} {
			if !bytes.Contains(out, []byte(want)) {
				t.Fatal("missing image, text or tools")
			}
		}
	}
	good := visionChat(visionUser("question", image))
	if b, _, _ := chatPayload([]byte(good), 4096, true); b != nil {
		t.Error("dispatch accepted native image")
	}
	for _, bad := range []string{
		strings.Replace(good, "user", "assistant", 1), strings.Replace(good, "user", "system", 1), strings.Replace(good, image, "https://invalid.example/a", 1),
		strings.Replace(good, image, nativeImagePrefix+"YmFk", 1), strings.Replace(good, image, image+"!", 1),
		`{"document_png":"` + data + `",` + good[1:], strings.Replace(good, `"image_url":{`, `"image_url":{"extra":0,`, 1),
	} {
		if b, _, _ := chatRequest([]byte(bad), 4096); b != nil {
			t.Error("unsafe inference content")
		}
	}
}
