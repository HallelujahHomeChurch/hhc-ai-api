package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"image/png"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	nativeImageModel        = "gpt-image-2.6-flare"
	nativeImageSize         = "1024x1024"
	nativeGeneratedPNGLimit = 6 << 20
	nativeImageEnvelope     = 9 << 20
)

// Only reachable after native service authentication AND signed user admission.
// It is deliberately absent from the legacy route table and the chat model list.
type nativeImages struct {
	s        *service
	provider *Client
}

// Separate the provider safety namespace from the internal pseudonymous ledger.
// The input is always the server-derived HMAC, never an end-user field.
func nativeImageSafetyID(actor string) string {
	digest := sha256.Sum256([]byte("hhc-openai-images-v1\x00" + actor))
	return hex.EncodeToString(digest[:])
}

func nativeImagePayload(r io.Reader, actor string) []byte {
	const limit = 32 << 10
	raw, err := io.ReadAll(io.LimitReader(r, limit+1))
	var form map[string]json.RawMessage
	if err != nil || len(raw) > limit || !strictChatDecode(raw, &form) || len(form) != 5 {
		return nil
	}
	var model, size, prompt, quality string
	if json.Unmarshal(form["model"], &model) != nil || model != nativeImageModel ||
		json.Unmarshal(form["size"], &size) != nil || size != nativeImageSize ||
		json.Unmarshal(form["quality"], &quality) != nil || quality != "low" || string(form["n"]) != "1" ||
		json.Unmarshal(form["prompt"], &prompt) != nil || len(prompt) > 4096 || strings.TrimSpace(prompt) == "" || strings.ContainsRune(prompt, 0) {
		return nil
	}
	// Construct a fresh request. No caller URL, headers, credentials or extension parameters.
	body, _ := json.Marshal(map[string]any{"model": nativeImageModel, "size": nativeImageSize, "quality": "low", "prompt": prompt, "n": 1, "output_format": "png", "safety_identifier": nativeImageSafetyID(actor)})
	return body
}

type nativeImageTokens struct {
	Text  *int64 `json:"text_tokens"`
	Image *int64 `json:"image_tokens"`
}
type nativeImageResponse struct {
	Model   string `json:"model"`
	Size    string `json:"size"`
	Quality string `json:"quality"`
	Format  string `json:"output_format"`
	SVG     any    `json:"svg_usage"`
	Data    []struct {
		Image string `json:"b64_json"`
		URL   string `json:"url"`
	} `json:"data"`
	Usage struct {
		In     int64              `json:"input_tokens"`
		Out    int64              `json:"output_tokens"`
		Total  int64              `json:"total_tokens"`
		Input  nativeImageTokens  `json:"input_tokens_details"`
		Output *nativeImageTokens `json:"output_tokens_details"`
	} `json:"usage"`
}

func (v *nativeImageResponse) validUsage() bool {
	u := v.Usage
	return (v.Model == "" || v.Model == nativeImageModel) && v.SVG == nil &&
		u.In > 0 && u.In <= 100_000_000 && u.Out > 0 && u.Out <= 100_000_000 && u.In+u.Out == u.Total &&
		u.Input.Text != nil && *u.Input.Text == u.In && u.Input.Image != nil && *u.Input.Image == 0 &&
		(u.Output == nil || (u.Output.Image != nil && *u.Output.Image == u.Out && u.Output.Text != nil && *u.Output.Text == 0))
}

// Discard provider metadata, external URLs and any extra results. Validate the
// complete PNG stream after bounding dimensions, preserving provenance bytes.
func (v *nativeImageResponse) png() string {
	if len(v.Data) != 1 || v.Data[0].URL != "" || v.Size != "" && v.Size != nativeImageSize ||
		v.Quality != "" && v.Quality != "low" || v.Format != "" && v.Format != "png" {
		return ""
	}
	s := v.Data[0].Image
	if len(s) > base64.StdEncoding.EncodedLen(nativeGeneratedPNGLimit) || strings.ContainsAny(s, "\r\n") {
		return ""
	}
	b, err := base64.StdEncoding.Strict().DecodeString(s)
	if err != nil || len(b) > nativeGeneratedPNGLimit {
		return ""
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(b))
	if err != nil || cfg.Width != 1024 || cfg.Height != 1024 {
		return ""
	}
	r := bytes.NewReader(b)
	if _, err := png.Decode(r); err != nil || r.Len() != 0 {
		return ""
	}
	return s
}

func (i *nativeImages) generate(w http.ResponseWriter, r *http.Request) {
	actor := r.Header.Get("X-HHC-AI-Actor")
	if actor == "" {
		reject(w, 403)
		return
	}
	slots := i.s.routes["webui"].slots
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	default:
		reject(w, 429)
		return
	}
	payload := nativeImagePayload(r.Body, actor)
	if payload == nil {
		reject(w, 400)
		return
	}
	// Direct Images API: text input $5/M, image output $30/M. The hold is
	// conservative headroom, NOT a guaranteed provider-side output limit.
	price := tariff{Model: nativeImageModel, InputMicrosPerMillion: 5_000_000, OutputMicrosPerMillion: 30_000_000}
	a := attempt{ID: uuid.NewString(), Provider: "openai", Workload: "webui", Model: price.Model, Actor: actor, Cap: i.s.caps["openai"], Reserve: price.reserve(8192, 8192)}
	ctx, cancel := context.WithTimeout(r.Context(), 100*time.Second)
	defer cancel()
	if err := i.s.ledger.reserve(ctx, a); err != nil {
		if err == errCap {
			reject(w, 429)
		} else {
			reject(w, 503)
		}
		return
	}
	w.Header().Del("X-AI-Outcome")
	result, err := callAPI(ctx, i.provider.primary, payload, nativeImageEnvelope, "images/generations")
	var v nativeImageResponse
	var cost, in, out int64
	state := "unknown"
	if err == nil && result.Status == 200 && unique(json.NewDecoder(bytes.NewReader(result.Body)), 0) && json.Unmarshal(result.Body, &v) == nil && v.validUsage() {
		state = "settled"
		in, out = v.Usage.In, v.Usage.Out
		cost = price.reserve(in, out)
	} else if err == nil && (result.Status == 401 || result.Status == 403 || result.Status == 429) {
		state = "rejected"
	}
	finalize, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer stop()
	if i.s.ledger.finish(finalize, a, state, in, out, cost, result.Status) != nil || ctx.Err() != nil {
		reject(w, 503)
		return
	}
	if state == "rejected" {
		w.Header().Set("X-AI-Outcome", "unbilled")
		if result.Status == 429 {
			reject(w, 429)
			return
		}
	}
	if state != "settled" || cost > a.Reserve {
		reject(w, 502)
		return
	}
	image := v.png()
	if image == "" {
		reject(w, 502)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{{"b64_json": image}}})
}
