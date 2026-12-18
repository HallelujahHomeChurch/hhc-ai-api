package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"math/rand"
	"strings"
	"testing"
)

func TestRecognitionReserve(t *testing.T) {
	const terra = "gpt-6.1-terra-2026-10-26"
	im := image.NewRGBA(image.Rect(0, 0, 512, 512))
	_, _ = rand.New(rand.NewSource(8)).Read(im.Pix)
	var b bytes.Buffer
	if err := png.Encode(&b, im); err != nil {
		t.Fatal(err)
	}
	uri := base64.StdEncoding.EncodeToString(b.Bytes())
	block := map[string]any{"type": "input_image", "detail": "high", "image_url": "data:image/png;base64," + uri}
	m := map[string]any{"instructions": strings.Repeat("t", 9000), "input": []any{map[string]any{"role": "user", "content": []any{block}}}}
	body, _ := json.Marshal(m)
	if !inputAllowed(m["input"], "recognition") {
		t.Fatal("invalid fixture")
	}
	p := tariff{CacheWriteLongMicrosPerMillion: 5000000, OutputMicrosPerMillion: 7500000}
	full := int64(len(body)) + 4096
	n := reserveInput("recognition", terra, m, len(body))
	if n != full-int64(len(uri))+262144 || p.reserve(n, 16384) > 5000000 || p.reserve(full, 16384) <= 5000000 {
		t.Fatal(n, full)
	}
	if reserveInput("webui", terra, m, len(body)) != full || reserveInput("recognition", "other", m, len(body)) != full {
		t.Fatal("unrelated route changed")
	}
	block["unknown"] = true
	if reserveInput("recognition", terra, m, len(body)) != full {
		t.Fatal("unexpected field")
	}
	delete(block, "unknown")
	delete(block, "detail")
	if reserveInput("recognition", terra, m, len(body)) != full {
		t.Fatal("unspecified detail")
	}
	block["detail"] = "original"
	if reserveInput("recognition", terra, m, len(body)) != full {
		t.Fatal("unsupported image options")
	}
}
