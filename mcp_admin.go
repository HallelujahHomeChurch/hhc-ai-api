package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// The protected catalog is the upper bound. Only fingerprints and the
// narrower role are persisted. A changed profile requires fresh activation.
type mcpSelection struct {
	profiles []mcpBinding
	roles    map[string]string
	version  int64
	revision string
}

func fingerprint(b mcpBinding) string { return fmt.Sprintf("%x", agentHash(b)) }

func (reg *mcpRegistry) selection(ctx context.Context) *mcpSelection {
	s := &mcpSelection{profiles: reg.catalog(), roles: map[string]string{}}
	if s.profiles == nil || reg.links == nil {
		return nil
	}
	var raw []byte
	if reg.links.db.QueryRowContext(ctx, "SELECT revision,enabled FROM ai_mcp_registry WHERE singleton").Scan(&s.version, &raw) != nil {
		return nil
	}
	var saved map[string]string
	if json.Unmarshal(raw, &saved) != nil || saved == nil {
		return nil
	}
	for _, b := range s.profiles {
		key := fingerprint(b)
		if role := saved[key]; role == "admin" || role == "user" && b.Role == "user" {
			s.roles[key] = role
		}
	}
	s.revision = fmt.Sprintf("%x", agentHash(s.version, s.profiles, s.roles))
	return s
}

func (reg *mcpRegistry) current(ctx context.Context, b mcpBinding) bool {
	s := reg.selection(ctx)
	return s != nil && s.revision == b.Revision
}

func (s *mcpSelection) render(w http.ResponseWriter) {
	items := []map[string]any{}
	for _, b := range s.profiles {
		role, enabled := s.roles[fingerprint(b)]
		if !enabled {
			role = b.Role
		}
		auth := "Bearer"
		if b.OAuth != nil {
			auth = "OAuth · " + b.OAuth.Provider
		} else if b.Auth == "api-key" {
			auth = "X-API-Key"
		}
		items = append(items, map[string]any{"id": b.ID, "label": b.Label, "endpoint": b.Endpoint, "auth": auth, "skill": b.Skill, "tool": b.Tool, "minRole": b.Role, "role": role, "enabled": enabled})
	}
	workerJSON(w, map[string]any{"revision": s.revision, "items": items})
}

// Persist a reviewed effective selection using the same CAS for both the
// previous management page and native MCP. The protected catalog is the
// upper bound, and a concurrent catalog or registry change invalidates it.
func (reg *mcpRegistry) commitSelection(ctx context.Context, selection *mcpSelection, actor []byte) int {
	if agentHash(reg.catalog()) != agentHash(selection.profiles) {
		return http.StatusConflict
	}
	raw, err := json.Marshal(selection.roles)
	if err != nil {
		return http.StatusInternalServerError
	}
	res, err := reg.links.db.ExecContext(ctx, `UPDATE ai_mcp_registry SET revision=revision+1, enabled=$1, changed_by=$2, changed_at=now()
 WHERE singleton AND revision=$3`, raw, actor, selection.version)
	if err != nil {
		return http.StatusServiceUnavailable
	}
	if n, e := res.RowsAffected(); e != nil || n != 1 {
		return http.StatusConflict
	}
	return 0
}

func (g *accessGate) manageMCP(w http.ResponseWriter, r *http.Request, v accessSession, d map[string]json.RawMessage) {
	if v.role != "admin" {
		denyUI(w)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	reg := g.mcp
	s := reg.selection(ctx)
	if s == nil {
		w.WriteHeader(503)
		return
	}
	active := func() bool { return g.isCurrentAdmin(ctx, r, v) }
	if !active() {
		denyUI(w)
		return
	}
	if len(d) == 0 {
		s.render(w)
		return
	}
	if workerString(d, "revision") != s.revision {
		w.WriteHeader(409)
		return
	}
	var b mcpBinding
	for _, p := range s.profiles {
		if p.ID == workerString(d, "id") {
			b = p
			break
		}
	}
	action, role := workerString(d, "action"), workerString(d, "role")
	if b.ID == "" || !(action == "enable" && len(d) == 4 && (role == "admin" || role == b.Role) ||
		(action == "disable" || action == "test") && len(d) == 3) {
		w.WriteHeader(400)
		return
	}
	key := fingerprint(b)
	if action == "disable" {
		delete(s.roles, key)
	} else {
		if _, ok := g.mcpSkill(ctx, v, b); !ok {
			w.WriteHeader(409)
			return
		}
		source := "profile"
		if b.OAuth == nil {
			select {
			case g.desk.slots <- struct{}{}:
				defer func() { <-g.desk.slots }()
			default:
				w.WriteHeader(429)
				return
			}
			call := mcpHTTP{reg.transport, b, fmt.Sprintf("%x", g.desk.key(v.user, "mcp:"+b.ID)), v.role, opaque()}
			if _, ok := call.read(ctx, nil, active); !ok {
				w.WriteHeader(502)
				return
			}
			source = "remote"
		}
		if action == "test" {
			if !active() {
				denyUI(w)
				return
			}
			workerJSON(w, map[string]string{"tool": b.Tool, "source": source})
			return
		}
		s.roles[key] = role
	}
	if !active() {
		denyUI(w)
		return
	}
	if status := reg.commitSelection(ctx, s, g.desk.key(v.user, "mcp-admin")); status != 0 {
		w.WriteHeader(status)
		return
	}
	next := reg.selection(ctx)
	if next == nil {
		w.WriteHeader(503)
		return
	}
	if !active() {
		denyUI(w)
		return
	}
	next.render(w)
}
