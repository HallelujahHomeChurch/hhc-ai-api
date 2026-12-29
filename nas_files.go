package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const nasFilesName = "nas-files.internal"
const nasFilesURL = "https://" + nasFilesName + ":15444/webapi/entry.cgi"

// The readiness identity never carries a personal request. Missing file
// credentials or an unset dedicated address fail closed without fallback.
func newNASFileTransport() (http.RoundTripper, error) {
	tr, err := nasRelayTransport(nasFilesName, os.Getenv("NAS_FILES_RELAY_IP"), "/run/secrets/nas-files-relay", (&net.Dialer{Timeout: 3 * time.Second}).DialContext)
	if err != nil {
		return nil, err
	}
	return nasFileTransport{tr}, nil
}

type nasFileTransport struct{ transport *http.Transport }

func (t nasFileTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodPost || req.URL.String() != nasFilesURL || req.Host != nasFilesName+":15444" || req.RequestURI != "" || req.URL.Opaque != "" || req.URL.RawPath != "" {
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, ErrUnavailable
	}
	return t.transport.RoundTrip(req)
}

// Only trusted server code supplies the pinned mTLS transport, configured
// root, authenticated user+tab binding, deadline and revocation check.
// Never serialize a session, include it in logs, or share it across tabs.
type nasSession struct {
	service          bool
	mu               sync.Mutex
	tr               http.RoundTripper
	root, owner, sid string
	active           func(context.Context) bool
	life             context.Context
	cancel           context.CancelFunc
	files            map[string]nasFile
	selected         nasFile
	logoutErr        error
}

type nasChoice struct {
	Handle   string `json:"handle"`
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	Modified int64  `json:"modified"`
}

type nasFile struct {
	Path       string
	IsDir      *bool
	Additional struct {
		Mount *string `json:"mount_point_type"`
		Real  string  `json:"real_path"`
		Size  int64
		Time  struct{ Mtime int64 }
	}
}
type nasResult struct {
	Success bool
	Data    struct {
		SID, TaskID string
		Finished    bool
		Files       []nasFile
	}
}

var nasToken = regexp.MustCompile(`^[A-Za-z0-9_.~-]{1,512}$`)
var nasVolume = regexp.MustCompile(`^/volume[0-9]+$`)

func nasPath(p string) bool {
	if len(p) > 4096 || !utf8.ValidString(p) || !strings.HasPrefix(p, "/") || path.Clean(p) != p || strings.Contains(p, "/.") || strings.ContainsAny(p, ",*?\\%") {
		return false
	}
	for _, r := range p {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return p != "/"
}

const nasApp = "HHCDocuments"

func loginNAS(ctx context.Context, tr http.RoundTripper, root, owner, account, password, otp string, expires time.Time, active func(context.Context) bool) (*nasSession, error) {
	return openNAS(ctx, tr, root, owner, account, password, otp, expires, active, false)
}

func (s *nasSession) app() string {
	if s.service {
		return "FileStation"
	}
	return nasApp
}
func (s *nasSession) metadata() []string {
	fields := []string{"real_path", "size", "time"}
	if s.service {
		return append(fields, "mount_point_type")
	}
	return fields
}
func openNAS(ctx context.Context, tr http.RoundTripper, root, owner, account, password, otp string, expires time.Time, active func(context.Context) bool, service bool) (*nasSession, error) {
	if tr == nil || !nasPath(root) || owner == "" || active == nil || account == "" || password == "" || len(account) > 256 || len(password) > 1024 || len(otp) > 32 || !time.Now().Before(expires) {
		return nil, ErrUnavailable
	}
	if maxEnd := time.Now().Add(10 * time.Minute); expires.After(maxEnd) {
		expires = maxEnd
	}
	life, cancel := context.WithDeadline(context.Background(), expires)
	s := &nasSession{service: service, tr: tr, root: root, owner: owner, life: life, cancel: cancel, active: active}
	ctx, done := context.WithTimeout(ctx, 8*time.Second)
	defer done()
	stop := context.AfterFunc(life, done)
	defer stop()
	if s.allowed(ctx) {
		args := map[string]any{"session": s.app(), "account": account, "passwd": password, "format": "sid"}
		if otp != "" {
			args["otp_code"] = otp
		}
		r, err := s.call(ctx, "Auth", "login", args)
		if err == nil && nasToken.MatchString(r.Data.SID) {
			s.sid = r.Data.SID
			if s.allowed(ctx) {
				context.AfterFunc(life, func() { s.close() })
				return s, nil
			}
		}
	}
	s.close()
	return nil, ErrUnavailable
}

// Revocation is terminal even if a later account lookup would succeed.
func (s *nasSession) allowed(ctx context.Context) bool {
	if s.life.Err() != nil || ctx.Err() != nil || !s.active(ctx) || ctx.Err() != nil || s.life.Err() != nil {
		s.cancel()
		return false
	}
	return true
}

func (s *nasSession) close() error {
	s.cancel()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sid != "" {
		s.files = nil
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, s.logoutErr = s.call(ctx, "Auth", "logout", map[string]any{"session": s.app()})
		s.sid = ""
	}
	return s.logoutErr
}

// A single round trip. No redirects, retry after ambiguous failures, cookie
// jar, credentials in the URL, or provider errors returned to callers.
func (s *nasSession) post(ctx context.Context, api, method string, args map[string]any, limit int64) ([]byte, error) {
	if ctx.Err() != nil || (s.sid == "" && method != "login") {
		return nil, ErrUnavailable
	}
	form := url.Values{"method": {method}}
	if api == "Auth" {
		form.Set("api", "SYNO.API.Auth")
		form.Set("version", "6")
		for k, v := range args {
			form.Set(k, v.(string))
		}
	} else {
		form.Set("api", "SYNO.FileStation."+api)
		form.Set("version", "2")
		for k, v := range args {
			b, err := json.Marshal(v)
			if err != nil {
				return nil, ErrUnavailable
			}
			form.Set(k, string(b))
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, nasFilesURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, ErrUnavailable
	}
	req.GetBody = nil
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if s.sid != "" {
		req.AddCookie(&http.Cookie{Name: "id", Value: s.sid})
	}
	res, err := s.tr.RoundTrip(req)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || res.ContentLength > limit || res.Uncompressed || res.Header.Get("Content-Encoding") != "" {
		return nil, ErrUnavailable
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || int64(len(raw)) > limit {
		return nil, ErrUnavailable
	}
	return raw, nil
}
func (s *nasSession) call(ctx context.Context, api, method string, args map[string]any) (nasResult, error) {
	raw, err := s.post(ctx, api, method, args, 2<<20)
	var r nasResult
	if err != nil || !utf8.Valid(raw) || !unique(json.NewDecoder(bytes.NewReader(raw)), 0) || json.Unmarshal(raw, &r) != nil || !r.Success {
		return nasResult{}, ErrUnavailable
	}
	return r, nil
}

func (s *nasSession) begin(ctx context.Context, owner string) (context.Context, func(), error) {
	if owner != s.owner || ctx.Err() != nil || !s.mu.TryLock() {
		return nil, nil, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	stop := context.AfterFunc(s.life, cancel)
	done := func() { stop(); cancel(); s.mu.Unlock() }
	if !s.allowed(ctx) {
		done()
		return nil, nil, ErrUnavailable
	}
	return ctx, done, nil
}

func (s *nasSession) valid(f nasFile) bool {
	return s.candidate(f) && (!s.service || f.Additional.Mount != nil)
}

func (s *nasSession) candidate(f nasFile) bool {
	ext := strings.ToLower(path.Ext(f.Path))
	return (ext == ".pdf" || ext == ".docx") && s.fileCandidate(f)
}

func (s *nasSession) fileCandidate(f nasFile) bool {
	a := f.Additional
	if s.service && (!nasROPath(f.Path) || (a.Mount != nil && *a.Mount != "") || a.Real != "/volume1"+f.Path) {
		return false
	}
	return f.IsDir != nil && !*f.IsDir && nasPath(f.Path) && strings.HasPrefix(f.Path, s.root+"/") &&
		a.Size > 0 && a.Size <= maxFile && a.Time.Mtime > 0 &&
		strings.HasSuffix(a.Real, f.Path) && nasVolume.MatchString(strings.TrimSuffix(a.Real, f.Path))
}

func validNASQuery(q string) bool {
	return len(q) <= 256 && !strings.Contains(q, "/") && nasPath("/"+q)
}

func (s *nasSession) search(ctx context.Context, owner, query string) ([]nasChoice, error) {
	query = strings.TrimSpace(query)
	if !validNASQuery(query) {
		return nil, ErrUnavailable
	}
	ctx, done, err := s.begin(ctx, owner)
	if err != nil {
		return nil, err
	}
	defer done()
	s.files = nil
	r, err := s.call(ctx, "Search", "start", map[string]any{"folder_path": []string{s.root}, "pattern": query, "recursive": true, "filetype": "file"})
	if err != nil || !nasToken.MatchString(r.Data.TaskID) {
		s.cancel()
		return nil, ErrUnavailable
	}
	files, err := s.poll(ctx, r.Data.TaskID)
	if err != nil || !s.allowed(ctx) {
		s.cancel()
		return nil, ErrUnavailable
	}
	out := []nasChoice{}
	verified := map[string]nasFile{}
	for _, f := range files {
		if !s.candidate(f) {
			continue
		}
		// DSM Search.list omits mount_point_type. Require a positive List.getinfo
		// check before revealing even a filename, as well as around download.
		if s.service && !s.unchanged(ctx, f) {
			return nil, ErrUnavailable
		}
		h := rand.Text()
		verified[h] = f
		out = append(out, nasChoice{h, strings.TrimPrefix(f.Path, s.root+"/"), f.Additional.Size, f.Additional.Time.Mtime})
	}
	s.files = verified
	return out, nil
}

func (s *nasSession) poll(ctx context.Context, task string) (files []nasFile, err error) {
	finished := false
	defer func() {
		args := map[string]any{"taskid": task}
		if !finished {
			stop, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_, _ = s.call(stop, "Search", "stop", args)
			cancel()
		}
		clean, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if _, e := s.call(clean, "Search", "clean", args); e != nil {
			files, err = nil, ErrUnavailable
		}
	}()
	for i := 0; i < 12; i++ {
		if i > 0 {
			select {
			case <-ctx.Done():
				return nil, ErrUnavailable
			case <-time.After(time.Second):
			}
		}
		if !s.allowed(ctx) {
			return nil, ErrUnavailable
		}
		r, e := s.call(ctx, "Search", "list", map[string]any{"taskid": task, "limit": 50, "additional": s.metadata()})
		if e != nil || len(r.Data.Files) > 50 {
			return nil, ErrUnavailable
		}
		finished = r.Data.Finished
		if finished || len(r.Data.Files) == 50 {
			return r.Data.Files, nil
		}
	}
	return nil, ErrUnavailable
}

func (s *nasSession) unchanged(ctx context.Context, f nasFile) bool {
	r, err := s.call(ctx, "List", "getinfo", map[string]any{"path": []string{f.Path}, "additional": s.metadata()})
	if err != nil || len(r.Data.Files) != 1 {
		return false
	}
	g := r.Data.Files[0]
	return s.valid(g) && sameNASFile(g, f)
}

func sameNASFile(g, f nasFile) bool {
	return g.Path == f.Path && g.Additional.Real == f.Additional.Real && g.Additional.Size == f.Additional.Size && g.Additional.Time == f.Additional.Time
}

// A handle authorizes a single selection attempt. Metadata checks catch
// changes but are not a version lock. The sandboxed converter validates
// the actual document before any text may leave the application.
func (s *nasSession) read(ctx context.Context, owner, handle string) (job, error) {
	ctx, done, err := s.begin(ctx, owner)
	if err != nil {
		return job{}, err
	}
	defer done()
	f, ok := s.files[handle]
	if !ok {
		return job{}, ErrUnavailable
	}
	delete(s.files, handle)
	return s.download(ctx, f)
}

// Caller holds the session lock returned by begin.
func (s *nasSession) download(ctx context.Context, f nasFile) (job, error) {
	if !s.unchanged(ctx, f) || !s.allowed(ctx) {
		return job{}, ErrUnavailable
	}
	data, err := s.post(ctx, "Download", "download", map[string]any{"path": []string{f.Path}, "mode": "download"}, f.Additional.Size)
	kind := strings.ToLower(path.Ext(f.Path)[1:])
	if err != nil || int64(len(data)) != f.Additional.Size || (kind == "pdf" && !bytes.HasPrefix(data, []byte("%PDF-"))) || (kind == "docx" && !bytes.HasPrefix(data, []byte("PK\x03\x04"))) || !s.allowed(ctx) || !s.unchanged(ctx, f) || !s.allowed(ctx) {
		clear(data)
		return job{}, ErrUnavailable
	}
	s.selected = f
	return job{Kind: kind, Data: data}, nil
}
