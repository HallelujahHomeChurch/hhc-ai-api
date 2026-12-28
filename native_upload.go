package main

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"path"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

func nativeMedia(name string) string {
	if len(name) > 240 || !utf8.ValidString(name) || strings.TrimSpace(name) != name || strings.HasPrefix(name, ".") ||
		strings.ContainsAny(name, "/\\") || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return ""
	}
	const office = "application/vnd.openxmlformats-officedocument."
	switch strings.ToLower(path.Ext(name)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".txt":
		return "text/plain"
	case ".md":
		return "text/markdown"
	case ".csv":
		return "text/csv"
	case ".pdf":
		return "application/pdf"
	case ".docx":
		return office + "wordprocessingml.document"
	case ".xlsx":
		return office + "spreadsheetml.sheet"
	case ".pptx":
		return office + "presentationml.presentation"
	}
	return ""
}

// Support the single file part emitted by v0.14.2. Rebuild it so caller
// metadata cannot select a knowledge base, channel, hash or media processor.
func nativeMultipart(r *http.Request, worker *desk) ([]byte, string, string, int) {
	const limit = nativeFileSize + (64 << 10)
	if r.Body == nil || r.ContentLength > limit || len(r.Header.Values("Content-Type")) != 1 {
		return nil, "", "", 0
	}
	r.Body = http.MaxBytesReader(nil, r.Body, limit)
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" {
		return nil, "", "", 0
	}
	reader, err := r.MultipartReader()
	if err != nil {
		return nil, "", "", 0
	}
	part, err := reader.NextRawPart()
	if err != nil || len(part.Header.Values("Content-Disposition")) != 1 || part.Header.Get("Content-Transfer-Encoding") != "" {
		return nil, "", "", 0
	}
	kind, params, err := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
	name := params["filename"]
	media := nativeMedia(name)
	if err != nil || kind != "form-data" || params["name"] != "file" || media == "" {
		return nil, "", "", 0
	}
	data, err := io.ReadAll(io.LimitReader(part, nativeFileSize+1))
	if err != nil || len(data) == 0 || len(data) > nativeFileSize {
		return nil, "", "", 0
	}
	if _, err = reader.NextRawPart(); err != io.EOF {
		return nil, "", "", 0
	}
	if r.URL.RawQuery == "process=false" {
		if worker == nil || (media != "image/png" && media != "image/jpeg") {
			return nil, "", "", 0
		}
		// Use the same isolated decoder as the document desk. Store only its
		// orientation-corrected PNG, never the original EXIF or embedded data.
		ext := path.Ext(name)
		result, err := worker.convert(r.Context(), job{Kind: strings.ToLower(ext[1:]), Data: data})
		if err != nil {
			return nil, "", "", 0
		}
		data = nativePNG(result.Image)
		if data == nil {
			return nil, "", "", 0
		}
		name, media = strings.TrimSuffix(name, ext)+".png", "image/png"
	} else if strings.HasPrefix(media, "image/") || !nativeUploadAllowed(data, name) {
		return nil, "", "", 0
	}
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	// Keep UTF-8 filenames on the wire. Browsers use the quoted filename field.
	p, err := w.CreatePart(textproto.MIMEHeader{"Content-Disposition": {`form-data; name="file"; filename="` + strings.ReplaceAll(name, `"`, `\"`) + `"`}, "Content-Type": {media}})
	if err != nil {
		return nil, "", "", 0
	}
	if _, err = p.Write(data); err != nil || w.Close() != nil {
		return nil, "", "", 0
	}
	return body.Bytes(), w.FormDataContentType(), name, len(data)
}

func nativeUploadAllowed(data []byte, name string) bool {
	ext := strings.ToLower(path.Ext(name))
	switch ext {
	case ".txt", ".md", ".csv":
		return len(data) <= nativeContextLimit && utf8.Valid(data) && bytes.IndexByte(data, 0) < 0 && len(bytes.TrimSpace(data)) > 0
	case ".pdf":
		return bytes.HasPrefix(data, []byte("%PDF-"))
	}
	// The native loader handles extraction. Bound the ZIP and spreadsheet
	// expansion before sending it to pandas, which materializes sparse ranges.
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(z.File) > 4096 {
		return false
	}
	root := map[string]string{".xlsx": "xl/workbook.xml", ".docx": "word/document.xml", ".pptx": "ppt/presentation.xml"}[ext]
	seen := map[string]bool{}
	remaining := uint64(nativeFileSize)
	cells := 250000
	for _, part := range z.File {
		key := part.Name
		if seen[key] || path.Clean(key) != strings.TrimSuffix(key, "/") || strings.HasPrefix(key, "../") || strings.HasPrefix(key, "/") || strings.Contains(key, "\\") ||
			part.Flags&1 != 0 || strings.HasSuffix(strings.ToLower(key), "vbaproject.bin") || part.UncompressedSize64 > remaining {
			return false
		}
		remaining -= part.UncompressedSize64
		seen[key] = true
		if ext == ".xlsx" && strings.HasPrefix(key, "xl/worksheets/") && strings.HasSuffix(key, ".xml") {
			n := worksheetArea(part)
			if n < 0 || n > cells {
				return false
			}
			cells -= n
		}
	}
	return root != "" && seen[root]
}

func worksheetArea(part *zip.File) int {
	stream, err := part.Open()
	if err != nil {
		return -1
	}
	defer stream.Close()
	dec := xml.NewDecoder(stream)
	rows, cols := 0, 0
	for {
		t, e := dec.Token()
		if e == io.EOF {
			return rows * cols
		}
		if e != nil {
			return -1
		}
		start, ok := t.(xml.StartElement)
		if !ok || start.Name.Local != "c" {
			continue
		}
		var ref string
		for _, a := range start.Attr {
			if a.Name.Local == "r" {
				ref = a.Value
			}
		}
		col, i := 0, 0
		for i < len(ref) && ref[i] >= 'A' && ref[i] <= 'Z' && i < 3 {
			col = 26*col + int(ref[i]-'A') + 1
			i++
		}
		row, e := strconv.Atoi(ref[i:])
		if e != nil || col == 0 || col > 16384 || row < 1 || row > 1048576 {
			return -1
		}
		rows = max(rows, row)
		cols = max(cols, col)
	}
}
