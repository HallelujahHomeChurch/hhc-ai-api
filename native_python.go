package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image/png"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

const (
	pythonAckLimit   = 512 << 10
	pythonImageLimit = 256 << 10
	pythonTextLimit  = 24 << 10
	pythonAssetLimit = 64 << 20
)

// The opaque Pyodide frame has no Account cookie. Only immutable upstream
// runtime files and package wheels are public; no HTML or arbitrary paths.
var pyodideAssetPath = regexp.MustCompile(`^/pyodide/(?:pyodide(?:\.asm)?\.(?:js|mjs|wasm)|pyodide-lock\.json|python_stdlib\.zip|[A-Za-z0-9][A-Za-z0-9_.+-]{0,200}\.whl)$`)

func pyodideAsset(r *http.Request) bool {
	return (r.Method == http.MethodGet || r.Method == http.MethodHead) && r.URL.RawQuery == "" && !r.URL.ForceQuery &&
		r.ContentLength == 0 && len(r.TransferEncoding) == 0 && pyodideAssetPath.MatchString(r.URL.Path)
}

func (g *accessGate) servePyodide(w http.ResponseWriter, r *http.Request) bool {
	if !strings.HasPrefix(r.URL.Path, "/pyodide/") {
		return false
	}
	origin := r.Header.Get("Origin")
	if !pyodideAsset(r) || g.backend == nil || (origin != "" && origin != "null" && origin != g.origin) {
		denyUI(w)
		return true
	}
	// The static runtime never receives user headers, cookies or credentials.
	r = r.Clone(r.Context())
	r.Header = make(http.Header)
	w.Header().Del("Cache-Control")
	w.Header().Del("Referrer-Policy")
	g.backend.ServeHTTP(w, r)
	return true
}

func pyodideResponse(res *http.Response) error {
	if res.StatusCode != http.StatusOK {
		return ErrUnavailable
	}
	if res.ContentLength < 0 || res.ContentLength > pythonAssetLimit || res.Header.Get("Content-Encoding") != "" {
		return ErrUnavailable
	}
	path := res.Request.URL.Path
	typ := "application/octet-stream"
	switch {
	case strings.HasSuffix(path, ".js"), strings.HasSuffix(path, ".mjs"):
		typ = "text/javascript"
	case strings.HasSuffix(path, ".wasm"):
		typ = "application/wasm"
	case strings.HasSuffix(path, ".json"):
		typ = "application/json"
	case strings.HasSuffix(path, ".zip"):
		typ = "application/zip"
	}
	// The filenames of core runtime files are reused across releases. Leave
	// them short-lived; Python wheel filenames include their package version.
	maxAge := "300"
	if strings.HasSuffix(path, ".whl") {
		maxAge = "3600"
	}
	res.Header = http.Header{}
	res.Header.Set("Content-Type", typ)
	res.Header.Set("Content-Length", strconv.FormatInt(res.ContentLength, 10))
	res.Header.Set("Cache-Control", "public, max-age="+maxAge+", no-transform")
	res.Header.Set("Access-Control-Allow-Origin", "*")
	res.Header.Set("Cross-Origin-Resource-Policy", "cross-origin")
	res.Header.Set("X-Content-Type-Options", "nosniff")
	res.Header.Set("Referrer-Policy", "no-referrer")
	return nil
}

// A Python callback is the upstream frontend's exact stdout/stderr/result
// object. Permit small JSON values and actual bounded PNGs from matplotlib.
func validPythonOutput(raw string) bool {
	var payload []struct {
		Stdout json.RawMessage `json:"stdout"`
		Stderr json.RawMessage `json:"stderr"`
		Result json.RawMessage `json:"result"`
	}
	if len(raw) > pythonAckLimit || !strictChatDecode([]byte(raw), &payload) || len(payload) != 1 {
		return false
	}
	output := payload[0]
	if len(output.Stdout) == 0 || len(output.Stderr) == 0 || len(output.Result) == 0 {
		return false
	}
	for i, value := range []json.RawMessage{output.Stdout, output.Stderr, output.Result} {
		if string(value) == "null" {
			continue
		}
		var text string
		if json.Unmarshal(value, &text) == nil {
			if !validPythonText(text) {
				return false
			}
		} else if i != 2 || len(value) > pythonTextLimit {
			return false
		}
	}
	return true
}

func validPythonText(text string) bool {
	plain, images := 0, 0
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, "data:image/png;base64,") {
			plain += len(line) + 1
			if plain > pythonTextLimit {
				return false
			}
			continue
		}
		images++
		encoded := strings.TrimPrefix(line, "data:image/png;base64,")
		if images > 2 || base64.StdEncoding.DecodedLen(len(encoded)) > pythonImageLimit {
			return false
		}
		reader := base64.NewDecoder(base64.StdEncoding.Strict(), strings.NewReader(encoded))
		data, err := io.ReadAll(io.LimitReader(reader, pythonImageLimit+1))
		if err != nil || len(data) > pythonImageLimit {
			return false
		}
		if !validPythonPNG(data) {
			return false
		}
	}
	return true
}

// Graphs returned by the native interpreter share the owner-scoped File API.
// A larger canvas is allowed for display only; inference still enforces P2.
func validPythonPNG(data []byte) bool {
	if len(data) > pythonImageLimit {
		return false
	}
	config, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || config.Width < 1 || config.Height < 1 || config.Width > 2048 || config.Height > 2048 {
		return false
	}
	src := bytes.NewReader(data)
	_, err = png.Decode(src)
	return err == nil && src.Len() == 0
}
