package main

import (
	"context"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

const weeklyNASRoot = "/文字事工"

func validWeeklyNASPath(name string) bool {
	return nasROPath(name) && strings.HasPrefix(name, weeklyNASRoot+"/") &&
		strings.Count(name, "/") >= 3 && path.Base(name) == "published.json"
}

// This lookup never uses general NAS search or expands its PDF/DOCX handles.
// The broker supplies the one reviewed publisher-owned data file by config.
func (s *nasSession) weeklyFileInfo(ctx context.Context, name string) (nasFile, bool) {
	r, err := s.call(ctx, "List", "getinfo", map[string]any{"path": []string{name}, "additional": s.metadata()})
	if err != nil || len(r.Data.Files) != 1 {
		return nasFile{}, false
	}
	f := r.Data.Files[0]
	return f, f.Path == name && s.fileCandidate(f) && f.Additional.Mount != nil && *f.Additional.Mount == ""
}

func (s *nasSession) readWeeklySnapshot(ctx context.Context, owner, name string) ([]byte, error) {
	if !s.service || s.root != weeklyNASRoot || !validWeeklyNASPath(name) {
		return nil, ErrUnavailable
	}
	ctx, done, err := s.begin(ctx, owner)
	if err != nil {
		return nil, err
	}
	defer done()
	f, ok := s.weeklyFileInfo(ctx, name)
	if !ok || !s.allowed(ctx) {
		return nil, ErrUnavailable
	}
	raw, err := s.post(ctx, "Download", "download", map[string]any{"path": []string{name}, "mode": "download"}, f.Additional.Size)
	if err != nil || int64(len(raw)) != f.Additional.Size || !s.allowed(ctx) {
		clear(raw)
		return nil, ErrUnavailable
	}
	current, ok := s.weeklyFileInfo(ctx, name)
	if !ok || !sameNASFile(current, f) || !s.allowed(ctx) {
		clear(raw)
		return nil, ErrUnavailable
	}
	return raw, nil
}

func (g *accessGate) publishedWeeklySnapshot(ctx context.Context, p nativeMCPPrincipal, name string) ([]byte, error) {
	n := g.nas
	if n == nil || n.ro == nil || !n.admits(p.session) || !slices.Contains(n.ro.roots, weeklyNASRoot) ||
		!validWeeklyNASPath(name) || !p.active(ctx) {
		return nil, ErrUnavailable
	}
	select {
	case n.slots <- struct{}{}:
		defer func() { <-n.slots }()
	default:
		return nil, ErrUnavailable
	}
	password, err := n.ro.password()
	if err != nil {
		return nil, ErrUnavailable
	}
	owner := p.session.user + "|native-weekly|" + uuid.NewString()
	session, err := openNAS(ctx, n.tr, weeklyNASRoot, owner, "svc-hhc-ai-ro", password, "", time.Now().Add(time.Minute), p.active, true)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer session.close()
	raw, err := session.readWeeklySnapshot(ctx, owner, name)
	if err != nil || session.close() != nil || !p.active(ctx) {
		clear(raw)
		return nil, ErrUnavailable
	}
	return raw, nil
}
