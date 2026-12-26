package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"strings"
)

// The reader is a separate top-level document. It loads neither the WebUI
// runtime nor third-party assets and never navigates with a NAS credential.
//
//go:embed nas.html
var nasHTML string

//go:embed nas.js
var nasJS string

func serveNASPage(w http.ResponseWriter, r *http.Request, ro *nasRO) {
	binding := tabID(r)
	if len(binding) != 64 {
		denyUI(w)
		return
	}
	nonce := opaque()
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'; connect-src 'self'; script-src 'nonce-"+nonce+"'; style-src 'nonce-"+nonce+"'")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Cache-Control", "private, no-store")
	h.Set("Referrer-Policy", "no-referrer")
	page := nasMarkup(ro)
	if page == "" {
		denyUI(w)
		return
	}
	io.WriteString(w, strings.NewReplacer("@@NONCE@@", nonce, "@@SESSION@@", binding, "@@SCRIPT@@", nasJS).Replace(page))
}

func nasMarkup(ro *nasRO) string {
	page := nasHTML
	if ro != nil {
		before, rest, ok := strings.Cut(page, "<!-- credentials -->")
		_, after, end := strings.Cut(rest, "<!-- end credentials -->")
		if !ok || !end {
			return ""
		}
		var options strings.Builder
		for _, root := range ro.roots {
			options.WriteString(`<option value="` + html.EscapeString(root) + `">` + html.EscapeString(root[1:]) + `</option>`)
		}
		hints, _ := json.Marshal(ro.guide.Hints)
		page = before + `<h1>開啟 NAS 文件</h1>
<p>使用同工身分唯讀存取核准的共用資料夾。無須輸入 NAS 帳密。</p>
<form id="login" method="post" autocomplete="off" hidden>
<label>想找什麼？<input type="search" id="topic" maxlength="128" spellcheck="false" placeholder="例如，週報、詩歌、年會"></label>
<small>依目錄主題提供建議。選定資料夾後，可再按檔名搜尋。</small>
<div id="suggestions" role="status" data-hints="` + html.EscapeString(string(hints)) + `"></div>
<label>共用資料夾<select id="root" required><option value="">請選擇資料夾</option>` + options.String() + `</select></label>
<button class="primary" id="enter">開啟資料夾</button>
` + after
		page = strings.Replace(page, "登出 NAS", "切換資料夾或結束", 1)
	}
	remove := "ask"
	if ro != nil {
		remove = "personal-note"
	}
	before, rest, ok := strings.Cut(page, "<!-- "+remove+" -->")
	_, after, end := strings.Cut(rest, "<!-- end "+remove+" -->")
	if !ok || !end {
		return ""
	}
	return before + after
}

// Embed only server-rendered controls and the same reader code in a closed
// shadow root. No user-entered queries, NAS credentials or files enter the shell.
func withNASChat(source []byte, n *nasWorkspace) []byte {
	if n == nil || n.ro == nil {
		return source
	}
	page := nasMarkup(n.ro)
	_, rest, ok := strings.Cut(page, `<style nonce="@@NONCE@@">`)
	style, _, end := strings.Cut(rest, "</style>")
	_, rest, main := strings.Cut(page, "<main ")
	reader, _, last := strings.Cut(rest, "</main>")
	if !ok || !end || !main || !last {
		return source
	}
	markup, _ := json.Marshal("<style>" + style + "</style><main " + reader + "</main>")
	return bytes.Replace(source, []byte("/*nas-reader*/null"), []byte("["+string(markup)+","+nasJS+"]"), 1)
}
