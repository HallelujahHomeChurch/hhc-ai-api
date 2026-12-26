package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/google/uuid"
	"io"
	"net/http"
	"strings"
)

// The loopback Open WebUI connection carries a synthetic Account identity.
// Never persist the address or forward either identity header to a provider.
func attachActor(req *http.Request, user, token string) {
	id, err := uuid.Parse(strings.TrimSuffix(user, "@staff.invalid"))
	if err != nil || id == uuid.Nil || user != id.String()+"@staff.invalid" {
		return
	}
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write([]byte("hhc-webui-usage-v1\x00" + user))
	req.Header.Set("X-HHC-AI-Actor", hex.EncodeToString(mac.Sum(nil)))
}

func (g *accessGate) usagePanel(w http.ResponseWriter, r *http.Request, v accessSession) {
	if g.desk == nil || !chatOrigin.MatchString(g.desk.ai) || len(r.Header.Values("X-Document-Session")) != 1 || len(r.Header.Values("Origin")) != 1 || r.Header.Get("Content-Type") != "application/json" || !g.isCurrentAdmin(r.Context(), r, v) {
		denyUI(w)
		return
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, 3))
	if err != nil || string(b) != "{}" {
		w.WriteHeader(400)
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), "GET", g.desk.ai+uiBase+"/usage", nil)
	if err != nil {
		w.WriteHeader(503)
		return
	}
	req.Header.Set("Authorization", "Bearer "+g.desk.token)
	res, err := g.client.Do(req)
	if err != nil {
		w.WriteHeader(503)
		return
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20+1))
	var report usageReport
	if err != nil || len(raw) > 1<<20 || res.StatusCode != 200 || json.Unmarshal(raw, &report) != nil || report.Total <= 0 || report.Caps["openai"] <= 0 || report.Caps["azure"] <= 0 {
		w.WriteHeader(503)
		return
	}
	for i, row := range report.Rows {
		if row.Actor != "" {
			if !ownerPrefix.MatchString(row.Actor) || row.Workload != "webui" {
				w.WriteHeader(503)
				return
			}
			report.Rows[i].Actor = row.Actor[:12]
		}
	}
	if !g.isCurrentAdmin(r.Context(), r, v) {
		denyUI(w)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(report)
}
