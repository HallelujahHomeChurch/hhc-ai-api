package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const sharedOwner = "hhc-skill-library@staff.invalid"
const sharedPrefix = "hhc-shared-"

var sharedID = regexp.MustCompile("^hhc-shared-[a-z0-9_-]{24}$")

type publication struct {
	Action      string `json:"action"`
	ID          string `json:"id"`
	Version     string `json:"version"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Content     string `json:"content"`
	Confirm     bool   `json:"confirm"`
}

func publishRequest(r *http.Request) (publication, bool) {
	var p publication
	kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if kind != "application/json" || r.Body == nil || len(r.Header.Values("Authorization")) > 0 || len(r.Header.Values("X-Document-Session")) != 1 || tabID(r) == "" {
		return p, false
	}
	raw, e := io.ReadAll(io.LimitReader(r.Body, 65537))
	var keys map[string]json.RawMessage
	if e != nil || len(raw) > 65536 || !utf8.Valid(raw) || !unique(json.NewDecoder(bytes.NewReader(raw)), 0) || json.Unmarshal(raw, &keys) != nil || json.Unmarshal(raw, &p) != nil || !p.Confirm {
		return p, false
	}
	for k := range keys {
		switch k {
		case "action", "id", "version", "name", "description", "content", "confirm":
		default:
			return p, false
		}
	}
	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" || reservedName(p.Name) || len(p.Name) > 192 || len(p.Description) > 512 || len(p.Content) > 32000 || strings.TrimSpace(p.Content) == "" || strings.ContainsRune(p.Name+p.Description+p.Content, 0) {
		return p, false
	}
	if p.Action == "publish" {
		return p, p.ID == "" && p.Version == ""
	}
	return p, (p.Action == "update" || p.Action == "retire") && sharedID.MatchString(p.ID) && p.Version != "" && len(p.Version) <= 128
}

// Only the service-owned publisher can set a fixed read grant. The native
// account is never exposed to a browser. Edits run as the unprivileged owner.
func (g *accessGate) publishSkill(w http.ResponseWriter, r *http.Request, v accessSession) {
	p, ok := publishRequest(r)
	if !ok {
		http.Error(w, "invalid skill", 400)
		return
	}
	g.seedMu.Lock()
	defer g.seedMu.Unlock()
	role := "user"
	path := "/id/" + p.ID + "/update"
	data := map[string]any{"name": "共用 · " + p.Name, "description": p.Description, "is_active": p.Action != "retire"}
	file := map[string]string{"path": "SKILL.md", "content": p.Content}
	if p.Action == "publish" {
		role = "admin"
		path = "/create"
		p.ID = sharedPrefix + strings.ToLower(opaque()[:24])
		data["access_grants"] = []map[string]string{{"principal_type": "user", "principal_id": "*", "permission": "read"}}
		data["files"] = []any{file}
	} else {
		if p.Action == "retire" {
			data["name"] = "已下架 · " + opaque()
			data["description"] = ""
			file["content"] = "此共用技能已下架。"
		}
		file["op"] = "put"
		data["operations"] = []any{file}
		data["expected_version_id"] = p.Version
	}
	data["id"] = p.ID
	b, _ := json.Marshal(data)
	ctx := r.Context()
	// Reading the request and waiting for the publisher lock can outlive
	// the administrator's session. Check again before acting as the owner.
	currentAdmin := func() bool { return g.isCurrentAdmin(ctx, r, v) }
	if !currentAdmin() {
		denyUI(w)
		return
	}
	token := g.syncRole(ctx, sharedOwner, role)
	var saved struct {
		ID      string
		Active  bool   `json:"is_active"`
		Version string `json:"version_id"`
		Grants  []struct {
			Type       string `json:"principal_type"`
			Principal  string `json:"principal_id"`
			Permission string
		} `json:"access_grants"`
	}
	if token != "" && role == "user" {
		current, _ := http.NewRequestWithContext(ctx, "GET", webuiLocal+skillsPath+"/id/"+p.ID, nil)
		current.Header.Set("Authorization", "Bearer "+token)
		current.Header.Set(trustedUser, sharedOwner)
		current.Header.Set(trustedRole, role)
		var prior struct {
			Active  bool   `json:"is_active"`
			Version string `json:"version_id"`
			Write   bool   `json:"write_access"`
		}
		if !g.read(current, &prior) || !prior.Write || !prior.Active || prior.Version != p.Version {
			http.Error(w, "check current version", 409)
			return
		}
	}
	// Recheck after owner sign-in or version lookup. A denied publication
	// must still demote the owner before returning.
	denied := token != "" && !currentAdmin()
	if denied {
		token = ""
	}
	// Revoke first. Inactive records alone still expose native version history.
	// Finish the bounded cleanup even if the browser closes after confirmation.
	if token != "" && p.Action == "retire" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		revoke, _ := http.NewRequestWithContext(ctx, "POST", webuiLocal+skillsPath+"/id/"+p.ID+"/access/update", strings.NewReader(`{"access_grants":[]}`))
		revoke.Header.Set("Authorization", "Bearer "+token)
		revoke.Header.Set(trustedUser, sharedOwner)
		revoke.Header.Set(trustedRole, role)
		revoke.Header.Set("Content-Type", "application/json")
		var result struct {
			ID     string
			Grants []any `json:"access_grants"`
		}
		if !g.read(revoke, &result) || result.ID != p.ID || result.Grants == nil || len(result.Grants) != 0 {
			http.Error(w, "check access", 503)
			return
		}
	}
	if token != "" {
		req, _ := http.NewRequestWithContext(ctx, "POST", webuiLocal+skillsPath+path, bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set(trustedUser, sharedOwner)
		req.Header.Set(trustedRole, role)
		ok = g.read(req, &saved)
	} else {
		ok = false
	}
	if role == "admin" {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		if g.syncRole(cleanup, sharedOwner, "user") == "" {
			http.Error(w, "publisher unavailable", 503)
			return
		}
	}
	if denied {
		denyUI(w)
		return
	}
	granted := len(saved.Grants) == 1 && saved.Grants[0].Principal == "*" && saved.Grants[0].Type == "user" && saved.Grants[0].Permission == "read"
	if p.Action == "retire" {
		granted = saved.Grants != nil && len(saved.Grants) == 0
	}
	if !ok || saved.ID != p.ID || saved.Active != (p.Action != "retire") || !granted {
		http.Error(w, "check current version", 409)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"id": p.ID, "version": saved.Version})
}

func (g *accessGate) isCurrentAdmin(ctx context.Context, r *http.Request, v accessSession) bool {
	if ctx.Err() != nil || v.role != "admin" || g.session(r, false) != v || !g.currentRole(ctx, v) {
		return false
	}
	user, role := g.profile(ctx, v.access)
	return user == v.user && role == "admin" && ctx.Err() == nil && g.session(r, false) == v
}
