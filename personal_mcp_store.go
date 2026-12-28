package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"golang.org/x/oauth2"
)

// A separate owner-key namespace within the existing encrypted MCP table.
// Each account has one bounded configuration record, so concurrent additions
// cannot bypass quotas and administrators have no cross-account lookup.
type personalServer struct {
	ID, Name, URL, Auth, Secret   string
	ClientID, ClientSecret, Scope string
	OAuth                         *personalOAuthConfig
	Token                         *oauth2.Token
	Tools                         []personalTool
}

type personalConfigurations struct {
	revision string
	sealed   []byte
	Servers  []personalServer
}

const personalLimit = 8

func (s *linkStore) personalKey(user string) []byte {
	mac := hmac.New(sha256.New, s.index)
	mac.Write([]byte("personal-mcp-config-v1:"))
	mac.Write([]byte(user))
	return mac.Sum(nil)
}

type personalQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (s *linkStore) personalLoad(ctx context.Context, q personalQuery, key []byte, lock bool) (personalConfigurations, error) {
	state := personalConfigurations{revision: "0", Servers: []personalServer{}}
	query := "SELECT generation,sealed FROM ai_mcp_connection WHERE owner_key=$1"
	if lock {
		query += " FOR UPDATE"
	}
	err := q.QueryRowContext(ctx, query, key).Scan(&state.revision, &state.sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return state, nil
	}
	if err != nil || len(state.sealed) == 0 {
		return personalConfigurations{}, ErrUnavailable
	}
	raw, err := s.box.Open(nil, nil, state.sealed, append([]byte(state.revision), key...))
	defer clear(raw)
	if err != nil || json.Unmarshal(raw, &state.Servers) != nil || state.Servers == nil || len(state.Servers) > personalLimit {
		return personalConfigurations{}, ErrUnavailable
	}
	return state, nil
}

func (s *linkStore) personalSeal(key []byte, generation string, servers []personalServer) ([]byte, error) {
	count, menuBytes := 0, 0
	for _, server := range servers {
		for _, tool := range server.Tools {
			count++
			menuBytes += len(server.Name) + len(tool.Name) + len(tool.Description) + 100
		}
	}
	if count > 64 || menuBytes > 24<<10 {
		return nil, ErrUnavailable
	}
	raw, err := json.Marshal(servers)
	defer clear(raw)
	if err != nil || servers == nil || len(servers) > personalLimit || len(raw) > 65536-s.box.Overhead() {
		return nil, ErrUnavailable
	}
	return s.box.Seal(nil, nil, raw, append([]byte(generation), key...)), nil
}

// Update only the version and exact ciphertext read by this request. A refresh
// may rotate token material without changing the configuration generation.
func (s *linkStore) personalSave(ctx context.Context, key []byte, p personalConfigurations) bool {
	gen := opaque()
	sealed, err := s.personalSeal(key, gen, p.Servers)
	if err != nil || !s.acquire(ctx) {
		return false
	}
	defer s.release()
	var res sql.Result
	if p.revision == "0" {
		res, err = s.db.ExecContext(ctx, "INSERT INTO ai_mcp_connection(owner_key,generation,sealed) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING", key, gen, sealed)
	} else {
		res, err = s.db.ExecContext(ctx, "UPDATE ai_mcp_connection SET generation=$2,sealed=$3 WHERE owner_key=$1 AND generation=$4 AND sealed=$5", key, gen, sealed, p.revision, p.sealed)
	}
	if err != nil {
		return false
	}
	n, err := res.RowsAffected()
	return err == nil && n == 1
}

func (p *personalConfigurations) find(id string) *personalServer {
	for i := range p.Servers {
		if p.Servers[i].ID == id {
			return &p.Servers[i]
		}
	}
	return nil
}

func (p personalServer) connected() bool { return p.Auth != "oauth" || p.Token != nil }
func (p personalServer) tool(name string) (personalTool, bool) {
	for _, t := range p.Tools {
		if t.Name == name {
			return t, true
		}
	}
	return personalTool{}, false
}

// The OAuth refresh is serialized at the owner row, even across replicas.
// Other operations cannot overwrite a rotated refresh token with stale data.
func (s *linkStore) personalCredential(ctx context.Context, key []byte, revision, id string, active func() bool) (personalEndpoint, error) {
	if !active() || !s.acquire(ctx) {
		return personalEndpoint{}, ErrUnavailable
	}
	defer s.release()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return personalEndpoint{}, ErrUnavailable
	}
	defer tx.Rollback()
	state, err := s.personalLoad(ctx, tx, key, true)
	if err != nil || state.revision != revision || !active() {
		return personalEndpoint{}, ErrUnavailable
	}
	server := state.find(id)
	if server == nil || !server.connected() {
		return personalEndpoint{}, ErrUnavailable
	}
	ep := personalEndpoint{URL: server.URL, Auth: server.Auth, Secret: server.Secret}
	if server.Auth == "oauth" {
		if server.Token == nil || server.OAuth == nil {
			return personalEndpoint{}, ErrUnavailable
		}
		t := server.Token
		if !t.Valid() || time.Until(t.Expiry) < time.Minute {
			next, e := refreshPersonalOAuth(ctx, *server.OAuth, server.URL, t)
			if errors.Is(e, ErrPersonalGrant) {
				server.Token = nil
				server.Tools = nil
				gen := opaque()
				sealed, se := s.personalSeal(key, gen, state.Servers)
				if se == nil {
					if _, se = tx.ExecContext(ctx, "UPDATE ai_mcp_connection SET generation=$2,sealed=$3 WHERE owner_key=$1", key, gen, sealed); se == nil {
						_ = tx.Commit()
					}
				}
				return personalEndpoint{}, ErrUnavailable
			}
			if e != nil || next == nil {
				return personalEndpoint{}, ErrUnavailable
			}
			server.Token = next
			t = next
			sealed, se := s.personalSeal(key, revision, state.Servers)
			if se != nil {
				return personalEndpoint{}, ErrUnavailable
			}
			if _, se = tx.ExecContext(ctx, "UPDATE ai_mcp_connection SET sealed=$2 WHERE owner_key=$1", key, sealed); se != nil {
				return personalEndpoint{}, ErrUnavailable
			}
		}
		ep.Auth, ep.Secret = "bearer", t.AccessToken
	}
	if tx.Commit() != nil || !active() {
		return personalEndpoint{}, ErrUnavailable
	}
	return ep, nil
}
