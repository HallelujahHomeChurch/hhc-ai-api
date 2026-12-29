package main

import (
	"archive/zip"
	"bytes"
	"context"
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
	return err == nil && nativeOfficeAllowed(z, ext, nativeFileSize, nil, worksheetArea)
}

func nativeOfficeAllowed(z *zip.Reader, ext string, maximum uint64, verify func(*zip.File) bool, area func(*zip.File) int) bool {
	if len(z.File) > 4096 {
		return false
	}
	root := map[string]string{".xlsx": "xl/workbook.xml", ".docx": "word/document.xml", ".pptx": "ppt/presentation.xml"}[ext]
	seen := map[string]bool{}
	remaining := maximum
	cells := 250000
	for _, part := range z.File {
		key := part.Name
		if seen[key] || path.Clean(key) != strings.TrimSuffix(key, "/") || strings.HasPrefix(key, "../") || strings.HasPrefix(key, "/") || strings.Contains(key, "\\") ||
			part.Flags&1 != 0 || strings.HasSuffix(strings.ToLower(key), "vbaproject.bin") || part.UncompressedSize64 > remaining || (verify != nil && !verify(part)) {
			return false
		}
		remaining -= part.UncompressedSize64
		seen[key] = true
		if ext == ".xlsx" && strings.HasPrefix(key, "xl/worksheets/") && strings.HasSuffix(key, ".xml") {
			n := area(part)
			if n < 0 || n > cells {
				return false
			}
			cells -= n
		}
	}
	return root != "" && seen[root]
}

func worksheetArea(part *zip.File) int {
	return worksheetAreaContext(context.Background(), part)
}

func worksheetCell(ref string) (int, int, bool) {
	col, i := 0, 0
	for i < len(ref) && ref[i] >= 'A' && ref[i] <= 'Z' && i < 3 {
		col = 26*col + int(ref[i]-'A') + 1
		i++
	}
	row, err := strconv.Atoi(ref[i:])
	return row, col, err == nil && col > 0 && col <= 16384 && row > 0 && row <= 1048576
}

func worksheetAreaContext(ctx context.Context, part *zip.File) int {
	stream, err := part.Open()
	if err != nil {
		return -1
	}
	defer stream.Close()
	dec := xml.NewDecoder(nativeUploadReader{ctx, stream})
	rows, cols, rowIndex, physicalRows := 0, 0, 0, 0
	for {
		t, e := dec.Token()
		if e == io.EOF {
			return rows * cols
		}
		if e != nil {
			return -1
		}
		start, ok := t.(xml.StartElement)
		if !ok || (start.Name.Local != "c" && start.Name.Local != "dimension" && start.Name.Local != "row") {
			continue
		}
		var ref string
		foundRef := false
		for _, a := range start.Attr {
			if a.Name.Space == "" && (a.Name.Local == "r" && start.Name.Local != "dimension" || a.Name.Local == "ref" && start.Name.Local == "dimension") {
				if foundRef {
					return -1
				}
				foundRef, ref = true, a.Value
			}
		}
		if start.Name.Local == "row" {
			physicalRows++
			if ref == "" {
				rowIndex++
			} else {
				row, err := strconv.Atoi(ref)
				if err != nil || row < 1 || row > 1048576 {
					return -1
				}
				rowIndex = row
			}
			if rowIndex > 1048576 {
				return -1
			}
			rows, cols = max(rows, rowIndex, physicalRows), max(cols, 1)
		} else {
			if start.Name.Local == "dimension" {
				first, last, rangeRef := strings.Cut(ref, ":")
				firstRow, firstCol, ok := worksheetCell(first)
				if !ok {
					return -1
				}
				if rangeRef {
					lastRow, lastCol, ok := worksheetCell(last)
					if !ok || lastRow < firstRow || lastCol < firstCol {
						return -1
					}
					ref = last
				}
			}
			row, col, ok := worksheetCell(ref)
			if !ok {
				return -1
			}
			rows, cols = max(rows, row), max(cols, col)
		}
		if int64(rows)*int64(cols) > 250000 {
			return -1
		}
	}
}
