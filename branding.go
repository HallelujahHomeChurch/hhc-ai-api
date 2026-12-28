package main

import (
	"bytes"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
)

const siteTitle = "助理｜哈利路亞家教會"
const iconVersion = "6c5ed2f5"

//go:embed brand-icon.ico
var brandICO []byte

//go:embed brand-icon.png
var brandPNG []byte

//go:embed brand-icon-96.png
var brandPNG96 []byte

//go:embed brand-icon-apple.png
var brandApple []byte

var brandSVG = []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="128" height="128" viewBox="0 0 128 128"><image width="128" height="128" href="data:image/png;base64,` + base64.StdEncoding.EncodeToString(brandPNG) + `"/></svg>`)

// These fixed public bytes match the church website's existing branding.
func serveSiteIcon(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	var data []byte
	kind := "image/png"
	switch r.URL.Path {
	case "/favicon.ico", "/static/favicon.ico":
		data, kind = brandICO, "image/x-icon"
	case "/static/favicon.png":
		data = brandPNG
	case "/static/favicon-96x96.png":
		data = brandPNG96
	case "/static/favicon.svg":
		data, kind = brandSVG, "image/svg+xml"
	case "/static/apple-touch-icon.png":
		data = brandApple
	default:
		return false
	}
	w.Header().Set("Content-Type", kind)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Method == http.MethodGet {
		w.Write(data)
	}
	return true
}

// The native SPA takes its runtime title from /api/config after hydration.
func brandConfig(res *http.Response) error {
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, (2<<20)+1))
	var config map[string]json.RawMessage
	var name string
	if err != nil || len(raw) > 2<<20 || json.Unmarshal(raw, &config) != nil || json.Unmarshal(config["name"], &name) != nil || name == "" {
		return ErrUnavailable
	}
	config["name"], _ = json.Marshal(siteTitle)
	raw, err = json.Marshal(config)
	if err != nil {
		return ErrUnavailable
	}
	res.Body = io.NopCloser(bytes.NewReader(raw))
	res.ContentLength = int64(len(raw))
	res.Header.Set("Content-Length", strconv.Itoa(len(raw)))
	res.Header.Del("ETag")
	res.Header.Del("Last-Modified")
	return nil
}

func brandShell(raw []byte) []byte {
	raw = bytes.Replace(raw, []byte("<title>Open WebUI</title>"), []byte("<title>"+siteTitle+"</title>"), 1)
	for _, icon := range []string{"favicon.png", "favicon-96x96.png", "favicon.svg", "favicon.ico", "apple-touch-icon.png"} {
		url := `href="/static/` + icon
		raw = bytes.ReplaceAll(raw, []byte(url+`"`), []byte(url+`?v=`+iconVersion+`"`))
	}
	return raw
}
