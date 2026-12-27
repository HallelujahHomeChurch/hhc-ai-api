package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	azpolicy "github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/google/uuid"
)

// Only the account process can offer a newly generated file. Never accept a
// caller-provided drive, folder, URL, binary, or file selected from uploads.
type slidesDrive struct {
	credential           azcore.TokenCredential
	client               *http.Client
	drive, folder, label string
	mu                   sync.Mutex
	drafts               map[string]slideDraft
}

type slideDraft struct {
	owner, id, ticket string
	digest, filename  [32]byte
	expires           time.Time
}

var graphID = regexp.MustCompile(`^[a-zA-Z0-9_!.-]{5,180}$`)
var slideTitle = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N} _（）()、，。！＋「」『』·－-]{0,79}$`)
var reservedTitle = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[0-9]|lpt[0-9])$`)

const slidesCertificate = "/run/secrets/slides/client.pem"

func (d *desk) initSlides(readFile func(string) ([]byte, error)) error {
	tenant := os.Getenv("HHC_SLIDES_TENANT_ID")
	client, drive, folder, label := os.Getenv("HHC_SLIDES_CLIENT_ID"), os.Getenv("HHC_SLIDES_DRIVE_ID"), os.Getenv("HHC_SLIDES_FOLDER_ID"), os.Getenv("HHC_SLIDES_FOLDER_NAME")
	if tenant == "" && client == "" && drive == "" && folder == "" && label == "" {
		return nil
	}
	tenantID, err := uuid.Parse(tenant)
	if err != nil || tenantID == uuid.Nil || tenantID.String() != tenant {
		return ErrUnavailable
	}
	id, err := uuid.Parse(client)
	if d == nil || err != nil || id == uuid.Nil || client != id.String() || strings.EqualFold(client, os.Getenv("AZURE_CLIENT_ID")) ||
		!graphID.MatchString(drive) || !graphID.MatchString(folder) || (label != "詩歌投影片" && label != "詩歌投影片驗收") {
		return ErrUnavailable
	}
	// A container-app managed identity would also be callable by other main
	// containers. Only the account sidecar mounts the pinned certificate.
	raw, err := readFile(slidesCertificate)
	if err != nil || len(raw) > 32768 {
		return ErrUnavailable
	}
	certs, key, err := azidentity.ParseCertificates(raw, nil)
	clear(raw)
	now := time.Now()
	if err != nil || len(certs) != 1 || now.Before(certs[0].NotBefore) || !now.Before(certs[0].NotAfter) {
		return ErrUnavailable
	}
	cred, err := azidentity.NewClientCertificateCredential(tenant, client, certs, key, nil)
	if err != nil {
		return ErrUnavailable
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	d.slides = &slidesDrive{credential: cred, drive: drive, folder: folder, label: label, drafts: make(map[string]slideDraft),
		client: &http.Client{Transport: tr, Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	return nil
}

// One draft per authenticated browser session. Account restarts discard all tickets.
func (s *slidesDrive) offer(tab, user, id string, digest [32]byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for k, v := range s.drafts {
		if !now.Before(v.expires) {
			delete(s.drafts, k)
		}
	}
	if _, exists := s.drafts[tab]; !exists && len(s.drafts) >= 256 {
		return false
	}
	s.drafts[tab] = slideDraft{owner: user, id: id, digest: digest, expires: now.Add(10 * time.Minute)}
	return true
}

func (s *slidesDrive) take(tab, user, id, name, ticket string) (slideDraft, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	draft, ok := s.drafts[tab]
	now := time.Now()
	if !ok || draft.owner != user || draft.id != id || !now.Before(draft.expires) {
		return slideDraft{}, false
	}
	key := sha256.Sum256([]byte(name))
	if ticket == "" {
		draft.ticket = opaque()
		draft.filename = key
		draft.expires = now.Add(2 * time.Minute)
		s.drafts[tab] = draft
	} else {
		if ticket != draft.ticket || key != draft.filename {
			return slideDraft{}, false
		}
		delete(s.drafts, tab) // One attempt, even if Graph loses the response.
	}
	return draft, true
}

func (g *accessGate) publishSlides(ctx context.Context, w http.ResponseWriter, r *http.Request, v accessSession) {
	d := g.desk
	s := d.slides
	active := func() bool { return g.isCurrentAdmin(ctx, r, v) }
	if s == nil || len(r.Header.Values("Origin")) != 1 || len(r.Header.Values("X-Document-Session")) != 1 || len(r.Header.Values("Authorization")) != 0 || !active() {
		denyUI(w)
		return
	}
	fields, ok := workerBody(r)
	id, title, ticket := workerString(fields, "id"), workerString(fields, "title"), workerString(fields, "ticket")
	_, confirm := fields["ticket"]
	if !ok || (!confirm && len(fields) != 2) || (confirm && (len(fields) != 3 || ticket == "")) ||
		!objectID.MatchString(id) || extension(id) != "pptx" || !slideTitle.MatchString(title) ||
		strings.TrimSpace(title) != title || reservedTitle.MatchString(title) || strings.Contains(strings.ToLower(title), "_vti_") {
		w.WriteHeader(400)
		return
	}
	name := title + ".pptx"
	draft, ok := s.take(tabID(r), v.user, id, name, ticket)
	if !ok {
		w.WriteHeader(409)
		return
	}
	data, err := d.load(ctx, v.user, id)
	if err != nil || len(data) == 0 || sha256.Sum256(data) != draft.digest {
		w.WriteHeader(409)
		return
	}
	if !confirm {
		workerJSON(w, map[string]any{"name": name, "bytes": len(data), "folder": s.label, "ticket": draft.ticket, "until": draft.expires.Unix()})
		return
	}
	outcome := s.create(ctx, name, data, func() bool { return active() && time.Now().Before(draft.expires) })
	if !active() {
		denyUI(w)
		return
	}
	workerJSON(w, map[string]string{"outcome": outcome})
}

type driveItem struct {
	ID, Name        string
	Size            int
	ParentReference struct{ DriveID, DriveType, ID, Path string }
	Folder, File    *struct{}
}

// Verify the pinned business folder before each write. A conflict never
// triggers an update, rename, sharing link, or second PUT.
func (s *slidesDrive) create(ctx context.Context, name string, data []byte, active func() bool) string {
	token, err := s.credential.GetToken(ctx, azpolicy.TokenRequestOptions{Scopes: []string{"https://graph.microsoft.com/.default"}})
	if err != nil || token.Token == "" {
		return "blocked"
	}
	base := "https://graph.microsoft.com/v1.0/drives/" + s.drive + "/items/" + s.folder
	do := func(req *http.Request) (int, driveItem) {
		req.Header.Set("Authorization", "Bearer "+token.Token)
		res, e := s.client.Do(req)
		if e != nil {
			return 0, driveItem{}
		}
		defer res.Body.Close()
		var item driveItem
		if res.StatusCode == 200 || res.StatusCode == 201 {
			raw, e := io.ReadAll(io.LimitReader(res.Body, 65537))
			if e != nil || len(raw) > 65536 || json.Unmarshal(raw, &item) != nil {
				return 0, driveItem{}
			}
		}
		return res.StatusCode, item
	}
	get, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"?$select=id,name,folder,parentReference", nil)
	if err != nil {
		return "blocked"
	}
	status, parent := do(get)
	ref := parent.ParentReference
	path, err := url.PathUnescape(ref.Path)
	_, dir, found := strings.Cut(path, "root:/")
	if err != nil || !found || !(strings.EqualFold(dir, "Documents") || dir == "文件") ||
		status != 200 || parent.ID != s.folder || parent.Name != s.label || ref.DriveID != s.drive ||
		ref.DriveType != "business" || parent.Folder == nil || !active() {
		return "blocked"
	}
	put, err := http.NewRequestWithContext(ctx, http.MethodPut, base+":/"+url.PathEscape(name)+":/content?@microsoft.graph.conflictBehavior=fail", bytes.NewReader(data))
	if err != nil {
		return "blocked"
	}
	put.GetBody = nil
	put.Header.Set("If-None-Match", "*")
	put.Header.Set("Content-Type", "application/vnd.openxmlformats-officedocument.presentationml.presentation")
	status, item := do(put)
	if status == 409 || status == 412 {
		return "conflict"
	}
	if status != 201 || item.ID == "" || item.Name != name || item.Size != len(data) || item.File == nil || item.ParentReference.DriveID != s.drive || item.ParentReference.ID != s.folder {
		return "unknown"
	}
	return "created"
}
