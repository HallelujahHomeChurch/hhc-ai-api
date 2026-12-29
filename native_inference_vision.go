package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	_ "image/jpeg"
	"image/png"
	"strings"
)

// Official Open WebUI's image compression keeps the original JPEG/PNG MIME.
// Normalize the newest user image at the inference boundary, without trusting
// browser compression or fetching URLs. Older attached images are pruned by
// the shared bounded replay reader.
const directImageLimit = 7 << 20
const directImageURLLimit = len("data:image/jpeg;base64,") + ((directImageLimit+2)/3)*4

func directNativeContent(raw json.RawMessage) (string, string, bool) {
	if len(raw) == 0 || raw[0] != '[' {
		return nativeContent(raw)
	}
	var blocks []struct {
		Type  string          `json:"type"`
		Text  *string         `json:"text"`
		Image json.RawMessage `json:"image_url"`
	}
	if !strictChatDecode(raw, &blocks) || len(blocks) < 1 || len(blocks) > 64 {
		return "", "", false
	}
	var text strings.Builder
	var imageURL string
	for _, b := range blocks {
		switch {
		case b.Type == "text" && b.Text != nil && len(b.Image) == 0:
			text.WriteString(*b.Text)
		case b.Type == "image_url" && b.Text == nil && len(b.Image) != 0 && imageURL == "":
			if json.Unmarshal(b.Image, &imageURL) != nil {
				var obj struct{ URL, Detail string }
				if !strictChatDecode(b.Image, &obj) || obj.Detail != "" && obj.Detail != "auto" && obj.Detail != "low" && obj.Detail != "high" {
					return "", "", false
				}
				imageURL = obj.URL
			}
			if imageURL == "" {
				return "", "", false
			}
		default:
			return "", "", false
		}
	}
	return text.String(), imageURL, true
}

func directImageURL(url string) bool {
	return len(url) <= directImageURLLimit && (strings.HasPrefix(url, nativeImagePrefix) || strings.HasPrefix(url, "data:image/jpeg;base64,"))
}

func normalizeDirectImage(url string) string {
	if !directImageURL(url) {
		return ""
	}
	prefix, encoded, ok := strings.Cut(url, ",")
	if !ok || strings.ContainsAny(encoded, "\r\n") {
		return ""
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || len(raw) == 0 || len(raw) > directImageLimit {
		return ""
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	const maxPixels = 16_000_000
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxPixels/cfg.Height || prefix != "data:image/"+format+";base64" {
		return ""
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil || img.Bounds().Dx() != cfg.Width || img.Bounds().Dy() != cfg.Height {
		return ""
	}
	for _, limit := range []int{768, 512, 384} {
		width, height := cfg.Width, cfg.Height
		if longest := max(width, height); longest > limit {
			width, height = max(1, width*limit/longest), max(1, height*limit/longest)
		}
		// Resampling is only needed when browser compression was absent or
		// insufficient. Re-encode all images to strip metadata.
		scaled := img
		if width != cfg.Width || height != cfg.Height {
			out := image.NewNRGBA(image.Rect(0, 0, width, height))
			bounds := img.Bounds()
			for y := 0; y < height; y++ {
				for x := 0; x < width; x++ {
					out.Set(x, y, img.At(bounds.Min.X+x*cfg.Width/width, bounds.Min.Y+y*cfg.Height/height))
				}
			}
			scaled = out
		}
		var b bytes.Buffer
		if png.Encode(&b, scaled) != nil {
			return ""
		}
		if b.Len() <= nativeImageLimit {
			return nativeImagePrefix + base64.StdEncoding.EncodeToString(b.Bytes())
		}
	}
	return ""
}
