package main

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const nativeFilesPath = "/api/v1/files/"
const nativeFileSize = 7 << 20
const nativeContextLimit = 220000 // same total extracted bytes as the private document desk

// Bound to one request. Both HHC roles use their own local user.
// Do not accept the broader native read/write grants as proof of ownership.
type nativeFiles struct {
	gate        *accessGate
	request     *http.Request
	session     accessSession
	owner       string
	multipleNew bool
}

func (f *nativeFiles) active() bool {
	g, r, v := f.gate, f.request, f.session
	if g.session(r, false) != v {
		return false
	}
	user, role := g.profile(r.Context(), v.access)
	id, saved, upload, ok := g.localProfile(r.Context(), v)
	return ok && user == v.user && role == v.role && id == f.owner && saved && upload && g.session(r, false) == v
}

// Only project metadata that the native UI needs. In particular a FileModel
// includes its private storage path, arbitrary metadata and parser errors.
type nativeFile struct {
	ID       string `json:"id"`
	Owner    string `json:"user_id"`
	Filename string `json:"filename"`
	Created  int64  `json:"created_at"`
	Updated  int64  `json:"updated_at"`
	Meta     struct {
		Size        int    `json:"size"`
		ContentType string `json:"content_type"`
	} `json:"meta"`
	Data struct {
		Status  string `json:"status,omitempty"`
		Content string `json:"content,omitempty"`
	} `json:"data"`
}

func (f *nativeFiles) owns(row nativeFile) bool {
	return row.Owner == f.owner && row.Owner != "" && chatKey.MatchString(row.ID) &&
		row.Meta.Size > 0 && row.Meta.Size <= nativeFileSize && nativeMedia(row.Filename) != "" && nativeMedia(row.Filename) == row.Meta.ContentType
}

func (row nativeFile) image() bool {
	return row.Meta.ContentType == "image/png" && row.Meta.Size <= nativeImageLimit && row.Data.Status == "" && row.Data.Content == ""
}

func (row nativeFile) ready() bool {
	return !strings.HasPrefix(row.Meta.ContentType, "image/") && row.Data.Status == "completed" && strings.TrimSpace(row.Data.Content) != "" && len(row.Data.Content) <= nativeContextLimit
}

func (f *nativeFiles) call(method, path string, body io.Reader, media string, limit int64) []byte {
	req, err := http.NewRequestWithContext(f.request.Context(), method, webuiLocal+nativeFilesPath+path, body)
	if err != nil {
		return nil
	}
	req.Header.Set("Authorization", "Bearer "+f.session.localToken)
	req.Header.Set(trustedRole, "user")
	req.Header.Set(trustedUser, f.session.user)
	if media != "" {
		req.Header.Set("Content-Type", media)
	}
	client := *f.gate.client
	if method == http.MethodPost {
		client.Timeout = 60 * time.Second
	}
	res, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil
	}
	return data
}

func (f *nativeFiles) lookup(id string) (nativeFile, bool) {
	var row nativeFile
	if !chatKey.MatchString(id) {
		return row, false
	}
	raw := f.call("GET", id, nil, "", 2*nativeFileSize)
	ok := json.Unmarshal(raw, &row) == nil && row.ID == id && f.owns(row)
	return row, ok
}

// The UI submits rich file objects, including caller-supplied text and URLs.
// Rebuild references from the owner's record. Open WebUI loads the actual
// content by ID. Neither the original text nor a storage URL goes into chat.files.
func (f *nativeFiles) references(items []any) ([]map[string]any, bool) {
	if f == nil || len(items) > 4 {
		return nil, false
	}
	result := make([]map[string]any, 0, len(items))
	seen := map[string]bool{}
	total := 0
	for _, item := range items {
		ref, _ := item.(map[string]any)
		id, _ := ref["id"].(string)
		if ref["type"] != "file" || seen[id] || (ref["url"] != nil && ref["url"] != id) {
			return nil, false
		}
		row, ok := f.lookup(id)
		total += len(row.Data.Content)
		if !ok || !row.ready() || total > nativeContextLimit {
			return nil, false
		}
		seen[id] = true
		result = append(result, map[string]any{"type": "file", "id": id, "url": id, "name": row.Filename, "size": row.Meta.Size, "content_type": row.Meta.ContentType, "status": "uploaded", "context": "full"})
	}
	return result, f.active()
}

func attachmentList(v any) ([]any, bool) {
	if v == nil {
		return nil, true
	}
	a, ok := v.([]any)
	return a, ok
}

func (f *nativeFiles) attach(input, out map[string]any, saved bool, chat string) bool {
	user, _ := input["user_message"].(map[string]any)
	all, ok := attachmentList(input["files"])
	current, valid := attachmentList(user["files"])
	if !ok || !valid {
		return false
	}
	if len(all) == 0 && len(current) == 0 {
		return true
	}
	// Chat.svelte sends prior and current documents at the top level, but
	// user_message.files only contains the new upload on that specific turn.
	if saved && f != nil && len(current) > 1 {
		f.multipleNew = true
		return false
	}
	if !saved || f == nil || chat == "" && len(all) > len(current) {
		return false
	}
	var refs []map[string]any
	if len(all) > 0 {
		refs, ok = f.references(all)
		if !ok {
			return false
		}
		out["files"] = refs
	}
	if len(current) == 0 {
		return true
	}
	item, _ := current[0].(map[string]any)
	id, _ := item["id"].(string)
	if item["type"] != "file" || item["url"] != nil && item["url"] != id {
		return false
	}
	for _, ref := range refs {
		if ref["id"] == id {
			out["user_message"].(map[string]any)["files"] = []any{ref}
			return true
		}
	}
	// A raster image is stored on its message only. The native resolver
	// reads the ID with that user's permission when assembling chat history.
	if chat == "" && len(all) != 0 {
		return false
	}
	row, ok := f.lookup(id)
	if !ok || !row.image() || !f.active() {
		return false
	}
	out["user_message"].(map[string]any)["files"] = []any{map[string]any{
		"type": "file", "id": id, "url": id, "name": row.Filename, "size": row.Meta.Size, "content_type": "image/png", "status": "uploaded",
	}}
	return true
}

func personalSearch(q string) bool {
	values, err := url.ParseQuery(q)
	if err != nil || len(values) != 4 {
		return false
	}
	for _, key := range []string{"filename", "skip", "limit", "content"} {
		if len(values[key]) != 1 {
			return false
		}
	}
	pattern := values.Get("filename")
	skip, e := strconv.ParseInt(values.Get("skip"), 10, 32)
	return e == nil && skip >= 0 && values.Get("limit") == "50" && values.Get("content") == "false" &&
		utf8.ValidString(pattern) && len(pattern) <= 512 && !strings.ContainsAny(pattern, "\x00\r\n")
}

func (f *nativeFiles) serve(w http.ResponseWriter) bool {
	r := f.request
	if r.Header.Get("Content-Encoding") != "" || r.URL.ForceQuery || (r.Method != "POST" && r.ContentLength != 0) {
		return false
	}
	path := strings.TrimPrefix(r.URL.Path, nativeFilesPath)
	query := r.URL.RawQuery
	w.Header().Set("X-Content-Type-Options", "nosniff")
	reply := func(data any) bool {
		if !f.active() {
			return false
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(data)
		return true
	}
	if path == "" && r.Method == "POST" && (query == "process=true" || query == "process=false") {
		return f.upload(w)
	}
	// The native Files dialog uses only the explicit user-scoped endpoints.
	if path == "user/count" && r.Method == "GET" && query == "" {
		var n int
		return json.Unmarshal(f.call("GET", path, nil, "", 32), &n) == nil && n >= 0 && reply(n)
	}
	if path == "user/search" && r.Method == "GET" && personalSearch(query) {
		var list []nativeFile
		if json.Unmarshal(f.call("GET", path+"?"+query, nil, "", 256<<10), &list) != nil || list == nil || len(list) > 50 {
			return false
		}
		for i, row := range list {
			if !f.owns(row) {
				return false
			}
			list[i].Data.Content = ""
		}
		return reply(list)
	}
	id, action, sub := strings.Cut(path, "/")
	if !chatKey.MatchString(id) || sub && action == "" {
		return false
	}
	if r.Method == "DELETE" && !sub && query == "" {
		// FilesModal confirms deletion before sending an empty DELETE per file.
		// Removing a reference or deleting a chat must never synthesize a DELETE.
		if _, ok := f.lookup(id); !ok || !f.active() {
			return false
		}
		if f.call("DELETE", id, nil, "", 4096) == nil {
			return false
		}
		return reply(map[string]string{"message": "Deleted"})
	}
	if r.Method != "GET" || query != "" && (action != "content" || query != "attachment=true" && query != "attachment=false") {
		return false
	}
	switch action {
	case "", "process/status", "content", "data/content":
	default:
		return false
	}
	row, ok := f.lookup(id)
	if !ok {
		return false
	}
	switch action {
	case "process/status":
		if !row.ready() {
			return reply(map[string]string{"status": "failed", "error": "文件無法擷取可用文字或超過內容限制。"})
		}
		return reply(map[string]string{"status": "completed"})
	case "content":
		return f.content(w, row, false)
	case "data/content":
		return row.ready() && reply(map[string]string{"content": row.Data.Content})
	default:
		return (row.ready() || row.image()) && reply(row)
	}
}

// Native <img> elements cannot send the per-tab header. Only permit a
// bare owner-scoped image read with the live browser session. No download,
// document preview, arbitrary URLs, or mutations on this path.
func (f *nativeFiles) preview(w http.ResponseWriter) bool {
	r := f.request
	id, ok := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, nativeFilesPath), "/content")
	if !ok || r.Method != "GET" || r.URL.RawQuery != "" || r.URL.ForceQuery || r.ContentLength != 0 || r.Header.Get("Content-Encoding") != "" || !strings.HasPrefix(r.Header.Get("Accept"), "image/") {
		return false
	}
	row, ok := f.lookup(id)
	return ok && row.image() && f.content(w, row, true)
}

func (f *nativeFiles) content(w http.ResponseWriter, row nativeFile, inline bool) bool {
	raw := f.call("GET", row.ID+"/content?attachment=true", nil, "", nativeFileSize)
	if len(raw) != row.Meta.Size || !f.active() {
		return false
	}
	if inline {
		if !validNativePNG(raw) && !(row.Filename == "generated-image.png" && validPythonPNG(raw)) {
			return false
		}
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Type", "image/png")
	} else {
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": row.Filename}))
		w.Header().Set("Content-Type", "application/octet-stream")
	}
	w.Write(raw)
	return true
}

func (f *nativeFiles) upload(w http.ResponseWriter) bool {
	if !f.gate.uploading.CompareAndSwap(false, true) {
		http.Error(w, `{"detail":"正在處理其他文件，請稍後再試。"}`, http.StatusTooManyRequests)
		return true
	}
	defer f.gate.uploading.Store(false)
	body, media, name, size := nativeMultipart(f.request, f.gate.desk)
	if body == nil || !f.active() {
		return false
	}
	raw := f.call("POST", "?"+f.request.URL.RawQuery+"&process_in_background=false", bytes.NewReader(body), media, 2*nativeFileSize)
	var row nativeFile
	if json.Unmarshal(raw, &row) != nil || !f.owns(row) || row.Filename != name || row.Meta.Size != size || !f.active() {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	if !row.ready() && !row.image() {
		http.Error(w, `{"detail":"文件無法擷取可用文字或超過內容限制，請在個人檔案中管理原檔。"}`, http.StatusUnprocessableEntity)
		return true
	}
	row.Data.Content = ""
	json.NewEncoder(w).Encode(row)
	return true
}
