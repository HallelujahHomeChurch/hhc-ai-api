package main

import (
	_ "embed"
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

func serveNASPage(w http.ResponseWriter, r *http.Request) {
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
	io.WriteString(w, strings.NewReplacer("@@NONCE@@", nonce, "@@SESSION@@", binding, "@@SCRIPT@@", nasJS).Replace(nasHTML))
}
