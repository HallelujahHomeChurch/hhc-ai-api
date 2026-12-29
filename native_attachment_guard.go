package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"encoding/xml"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path"
	"regexp"
	"strings"
	"time"
)

const nativeAttachmentFileLimit = 25 << 20
const nativeAttachmentBodyLimit = 26 << 20

// The native upload endpoint accepts a single file and optional metadata.
// Bound temporary storage to one UI batch and parser concurrency separately.
// The original multipart request is forwarded byte-for-byte after inspection.
type nativeAttachmentGuard struct {
	gate    *accessGate
	uploads chan struct{}
	parsers chan struct{}
}

func newNativeAttachmentGuard(g *accessGate) *nativeAttachmentGuard {
	return &nativeAttachmentGuard{g, make(chan struct{}, 10), make(chan struct{}, 2)}
}

type nativeUploadReader struct {
	ctx context.Context
	r   io.Reader
}

func (c nativeUploadReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// Linux/Mac anonymous temporary inode. os.CreateTemp uses mode 0600; unlink
// immediately, including on failure. No file name, user or content enters logs.
func nativeUploadSpool() (*os.File, error) {
	f, err := os.CreateTemp("", "hhc-native-upload-*")
	if err != nil {
		return nil, ErrUnavailable
	}
	if err = os.Remove(f.Name()); err != nil {
		f.Close()
		return nil, ErrUnavailable
	}
	return f, nil
}

// Mirror the official human session authentication precedence (bearer first,
// then browser token cookie). Only use the fixed existing native identity
// endpoint; never accept a caller-provided subject. Upstream validates the
// same original session again when the upload is forwarded.
func (g *accessGate) nativeUploadSession(r *http.Request) bool {
	if g.client == nil {
		return false
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, webuiLocal+"/api/v1/auths/", nil)
	if err != nil {
		return false
	}
	req.Host = strings.TrimPrefix(uiOrigin, "https://")
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("Accept", "application/json")
	if values := r.Header.Values("Authorization"); len(values) != 0 {
		if token := nativeBearer(values); token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		} else {
			return false
		}
	} else {
		cookies := r.CookiesNamed("token")
		if len(cookies) != 1 || len(cookies[0].Value) == 0 || len(cookies[0].Value) > 8192 || strings.ContainsAny(cookies[0].Value, " \t\r\n,") {
			return false
		}
		req.AddCookie(&http.Cookie{Name: "token", Value: cookies[0].Value})
	}
	var user struct{ ID, Email, Role string }
	return g.read(req, &user) && nativeCanonicalSubject(user.ID) && nativePseudonym(user.Email) != "" &&
		(user.Role == "user" || user.Role == "admin") && r.Context().Err() == nil
}

func nativeAttachmentError(w http.ResponseWriter, status int) {
	message := "無法接受此附件，請檢查檔案格式及大小。"
	switch status {
	case http.StatusUnauthorized:
		message = "請先登入。"
	case http.StatusRequestEntityTooLarge:
		message = "附件不得超過 25 MiB。"
	case http.StatusUnprocessableEntity:
		message = "Excel 檔案格式或工作表範圍超過處理限制。"
	case http.StatusTooManyRequests, http.StatusServiceUnavailable:
		message = "目前無法處理附件，請稍後再試。"
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"detail": message})
}

func (g *nativeAttachmentGuard) serve(w http.ResponseWriter, r *http.Request, next http.Handler) {
	select {
	case g.uploads <- struct{}{}:
		defer func() { <-g.uploads }()
	default:
		nativeAttachmentError(w, http.StatusTooManyRequests)
		return
	}
	if r.URL.RawPath != "" || r.Body == nil || len(r.Header.Values("Content-Type")) != 1 || len(r.Header.Values("Content-Encoding")) != 0 {
		nativeAttachmentError(w, http.StatusBadRequest)
		return
	}
	media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "multipart/form-data" || len(params["boundary"]) == 0 || len(params["boundary"]) > 70 {
		nativeAttachmentError(w, http.StatusBadRequest)
		return
	}
	if r.ContentLength > nativeAttachmentBodyLimit {
		nativeAttachmentError(w, http.StatusRequestEntityTooLarge)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 100*time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	if !g.gate.nativeUploadSession(r) {
		nativeAttachmentError(w, http.StatusUnauthorized)
		return
	}
	raw, err := nativeUploadSpool()
	if err != nil {
		nativeAttachmentError(w, http.StatusServiceUnavailable)
		return
	}
	defer raw.Close()
	body := r.Body
	stop := context.AfterFunc(ctx, func() { _ = body.Close() })
	defer stop()
	defer body.Close()
	n, err := io.Copy(raw, io.LimitReader(nativeUploadReader{ctx, body}, nativeAttachmentBodyLimit+1))
	if err != nil || ctx.Err() != nil || (r.ContentLength >= 0 && r.ContentLength != n) {
		nativeAttachmentError(w, http.StatusBadRequest)
		return
	}
	if n > nativeAttachmentBodyLimit {
		nativeAttachmentError(w, http.StatusRequestEntityTooLarge)
		return
	}
	select {
	case g.parsers <- struct{}{}:
	case <-ctx.Done():
		nativeAttachmentError(w, http.StatusServiceUnavailable)
		return
	}
	status := nativeInspectAttachment(ctx, raw, n, params["boundary"])
	<-g.parsers
	if status != 0 {
		nativeAttachmentError(w, status)
		return
	}
	if ctx.Err() != nil {
		nativeAttachmentError(w, http.StatusServiceUnavailable)
		return
	}
	// SectionReader preserves the original bytes without seeking mutable file
	// state. Preserve Content-Length/transfer encoding, query and all headers.
	r.Body = io.NopCloser(io.NewSectionReader(raw, 0, n))
	next.ServeHTTP(w, r)
}

// Ambiguous RFC2231 name/filename aliases or transfer encodings can be
// interpreted differently by the Go and native multipart parsers. Reject
// these on the exact single-file browser endpoint before inspecting bytes.
var nativeUploadAlias = regexp.MustCompile(`(?i);\s*(?:name|filename)\*`)

func nativeInspectAttachment(ctx context.Context, raw io.ReaderAt, size int64, boundary string) int {
	reader := multipart.NewReader(nativeUploadReader{ctx, io.NewSectionReader(raw, 0, size)}, boundary)
	fileSeen, metadataSeen := false, false
	for {
		part, err := reader.NextRawPart()
		if err == io.EOF {
			if fileSeen {
				return 0
			}
			return http.StatusBadRequest
		}
		if err != nil || len(part.Header.Values("Content-Disposition")) != 1 || len(part.Header.Values("Content-Transfer-Encoding")) != 0 ||
			len(part.Header.Values("Content-Type")) > 1 || nativeUploadAlias.MatchString(part.Header.Get("Content-Disposition")) {
			return http.StatusBadRequest
		}
		kind, params, err := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
		if err != nil || kind != "form-data" {
			return http.StatusBadRequest
		}
		switch params["name"] {
		case "metadata":
			if metadataSeen || len(params) != 1 {
				return http.StatusBadRequest
			}
			metadataSeen = true
			n, err := io.Copy(io.Discard, io.LimitReader(part, (1<<20)+1))
			if err != nil || n > 1<<20 {
				return http.StatusBadRequest
			}
		case "file":
			name := params["filename"]
			if fileSeen || len(params) != 2 || name == "" || strings.ContainsAny(name, "\x00\r\n") {
				return http.StatusBadRequest
			}
			fileSeen = true
			if status := nativeInspectFile(ctx, part, name); status != 0 {
				return status
			}
		default:
			return http.StatusBadRequest
		}
	}
}

func nativeInspectFile(ctx context.Context, part *multipart.Part, name string) int {
	file, err := nativeUploadSpool()
	if err != nil {
		return http.StatusServiceUnavailable
	}
	defer file.Close()
	size, err := io.Copy(file, io.LimitReader(part, nativeAttachmentFileLimit+1))
	if err != nil {
		return http.StatusBadRequest
	}
	if size > nativeAttachmentFileLimit {
		return http.StatusRequestEntityTooLarge
	}
	ext := strings.ToLower(path.Ext(name))
	media, _, _ := mime.ParseMediaType(part.Header.Get("Content-Type"))
	excel := ext == ".xlsx" || ext == ".xls" || ext == ".xlsm" || media == "application/vnd.ms-excel" ||
		media == "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	// Also inspect a recognized spreadsheet ZIP if a caller changes its name
	// or MIME. Other formats keep their original bytes and native parser.
	if !nativeBoundedZipDirectory(file, size) {
		if excel {
			return http.StatusUnprocessableEntity
		}
		return 0
	}
	archive, err := zip.NewReader(file, size)
	if err != nil {
		if excel {
			return http.StatusUnprocessableEntity
		}
		return 0
	}
	for _, entry := range archive.File {
		if strings.EqualFold(entry.Name, "xl/workbook.xml") {
			excel = true
			break
		}
	}
	if !excel {
		return 0
	}
	if !nativeCheckedXLSX(ctx, archive) {
		return http.StatusUnprocessableEntity
	}
	return 0
}

// Cap central-directory entries before archive/zip allocates their metadata.
// Ordinary OOXML archives below 25 MiB do not require ZIP64 or multi-disk
// directories. Cross-check entry count and exact extent, not only EOCD counts.
func nativeBoundedZipDirectory(file io.ReaderAt, size int64) bool {
	if size < 22 {
		return false
	}
	tail := make([]byte, min(size, 22+65535))
	if _, err := file.ReadAt(tail, size-int64(len(tail))); err != nil {
		return false
	}
	i := bytes.LastIndex(tail, []byte{'P', 'K', 5, 6})
	if i < 0 || len(tail)-i < 22 {
		return false
	}
	end := tail[i:]
	u16 := func(off int) uint16 { return binary.LittleEndian.Uint16(end[off:]) }
	u32 := func(off int) int64 { return int64(binary.LittleEndian.Uint32(end[off:])) }
	count := int(u16(10))
	start, extent := u32(16), u32(12)
	if u16(4) != 0 || u16(6) != 0 || u16(8) != u16(10) || count < 1 || count > 4096 || int(u16(20)) != len(end)-22 ||
		start+extent != size-int64(len(tail))+int64(i) {
		return false
	}
	var header [46]byte
	pos := start
	for k := 0; k < count; k++ {
		if pos+46 > start+extent || !nativeZipHeader(file, pos, header[:]) {
			return false
		}
		pos += 46 + int64(binary.LittleEndian.Uint16(header[28:])) + int64(binary.LittleEndian.Uint16(header[30:])) + int64(binary.LittleEndian.Uint16(header[32:]))
	}
	return pos == start+extent
}

func nativeZipHeader(file io.ReaderAt, pos int64, header []byte) bool {
	_, err := file.ReadAt(header, pos)
	return err == nil && bytes.Equal(header[:4], []byte{'P', 'K', 1, 2})
}

func nativeCheckedXLSX(ctx context.Context, archive *zip.Reader) bool {
	seen := map[string]*zip.File{}
	verify := func(part *zip.File) bool {
		key := strings.ToLower(part.Name)
		if seen[key] != nil || part.UncompressedSize64 > nativeAttachmentFileLimit {
			return false
		}
		seen[key] = part
		reader, err := part.Open()
		if err != nil {
			return false
		}
		defer reader.Close()
		n, err := io.Copy(io.Discard, io.LimitReader(nativeUploadReader{ctx, reader}, int64(part.UncompressedSize64)+1))
		return err == nil && uint64(n) == part.UncompressedSize64
	}
	if !nativeOfficeAllowed(archive, ".xlsx", nativeAttachmentFileLimit, verify, func(part *zip.File) int { return worksheetAreaContext(ctx, part) }) {
		return false
	}
	// A workbook can use relationships to disguise a worksheet at an
	// arbitrary archive path. Require the ordinary checked worksheet members.
	return nativeXLSXRelationships(ctx, seen)
}

func nativeXLSXXML(ctx context.Context, part *zip.File, read func(xml.StartElement) bool) bool {
	if part == nil || part.UncompressedSize64 > nativeAttachmentFileLimit {
		return false
	}
	stream, err := part.Open()
	if err != nil {
		return false
	}
	defer stream.Close()
	decoder := xml.NewDecoder(nativeUploadReader{ctx, stream})
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return true
		}
		if err != nil {
			return false
		}
		if element, ok := token.(xml.StartElement); ok && !read(element) {
			return false
		}
	}
}

func nativeXLSXRelationships(ctx context.Context, seen map[string]*zip.File) bool {
	targets := map[string]string{}
	ok := nativeXLSXXML(ctx, seen["xl/_rels/workbook.xml.rels"], func(el xml.StartElement) bool {
		if el.Name.Local != "Relationship" {
			return true
		}
		var id, target, kind, mode string
		attributes := map[string]bool{}
		for _, a := range el.Attr {
			if a.Name.Space != "" {
				continue
			}
			if attributes[a.Name.Local] {
				return false
			}
			attributes[a.Name.Local] = true
			switch a.Name.Local {
			case "Id":
				id = a.Value
			case "Target":
				target = a.Value
			case "Type":
				kind = a.Value
			case "TargetMode":
				mode = a.Value
			}
		}
		if id == "" || len(id) > 256 || len(targets) >= 4096 || targets[id] != "" {
			return false
		}
		// Record all IDs so a worksheet cannot resolve through another type.
		targets[id] = "!"
		if !strings.HasSuffix(kind, "/worksheet") {
			return true
		}
		if mode != "" && mode != "Internal" || strings.ContainsAny(target, "\\%?#") {
			return false
		}
		if strings.HasPrefix(target, "/") {
			target = strings.TrimPrefix(target, "/")
		} else {
			target = "xl/" + target
		}
		if path.Clean(target) != target || !strings.HasPrefix(target, "xl/worksheets/") || !strings.HasSuffix(target, ".xml") || seen[strings.ToLower(target)] == nil || seen[strings.ToLower(target)].Name != target {
			return false
		}
		targets[id] = target
		return true
	})
	if !ok {
		return false
	}
	sheets := map[string]bool{}
	return nativeXLSXXML(ctx, seen["xl/workbook.xml"], func(el xml.StartElement) bool {
		if el.Name.Local != "sheet" {
			return true
		}
		var id string
		for _, a := range el.Attr {
			if a.Name.Local == "id" && (a.Name.Space == "http://schemas.openxmlformats.org/officeDocument/2006/relationships" || a.Name.Space == "http://purl.oclc.org/ooxml/officeDocument/relationships") {
				if id != "" {
					return false
				}
				id = a.Value
			}
		}
		target := targets[id]
		if !strings.HasPrefix(target, "xl/worksheets/") || sheets[target] || len(sheets) >= 4096 {
			return false
		}
		sheets[target] = true
		return true
	}) && len(sheets) > 0
}
