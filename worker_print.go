package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const printTool = "print-a3-v1"

type workerPrinter struct {
	profile string
	grants  sync.Map // job UUID -> printGrant, local to the authorizing account replica
}

type printGrant struct {
	principal           nativeMCPPrincipal
	file                nasFile
	search, color, mode string
	pages               int
	proof               [32]byte
	command             workerCommand
}

func (g *accessGate) windowsPrint() bool {
	return g.worker != nil && g.worker.print != nil
}

func (p nativeMCPPrincipal) queuePrint(ctx context.Context, prior agentProposal, file nasFile, args map[string]string, proof [32]byte, pages int) (*mcp.CallToolResult, error) {
	printer := p.g.worker.print
	actor := p.g.workerActor(p.session)
	// A fresh approval gets a new source. The second binding spans all
	// options and sessions for this owner while a receipt is unknown.
	session := fmt.Sprintf("%x", agentHash(printTool, actor, proof))
	source := fmt.Sprintf("%x", agentHash(printTool, session, p.workerSession(), prior.digest, prior.printID, prior.expires.Unix()))
	cmd := workerCommand{Action: "print", ID: prior.printID, Source: source, Actor: actor, Session: session, Until: prior.expires.Unix()}
	if !cmd.valid() || !p.active(ctx) || time.Now().Unix() >= cmd.Until {
		return nativeMCPUnavailable()
	}
	r := p.g.desk.workerCall(ctx, cmd)
	if r.Status == 409 || r.Status == 429 || r.Status == 403 {
		return nativeMCPText("未受理列印。工作機忙碌、核准過期或容量不足。請勿自動重送。"), nil
	}
	if r.Status != 200 || !nasTab.MatchString(r.Job.ID) || !p.active(ctx) {
		return printState(cmd.ID, "unknown")
	}
	if r.Job.ID != cmd.ID {
		return p.printJobStatus(ctx, r.Job.ID)
	}
	printer.grants.Store(cmd.ID, printGrant{p, file, args["search_id"], args["color"], args["fold"], pages, proof, cmd})
	time.AfterFunc(time.Until(time.Unix(cmd.Until, 0)), func() { printer.grants.Delete(cmd.ID) })
	return printState(cmd.ID, "queued")
}

func printState(id, state string) (*mcp.CallToolResult, error) {
	if state == "completed" {
		state = "spooled"
	}
	msg := map[string]string{
		"queued":  "已受理，請保持 NAS 搜尋有效至工作機取件。",
		"claimed": "工作機已領取，尚未取得文件。",
		"running": "已進入交付階段，請查詢原工作號。",
		"spooled": "已交給 Windows 列印系統，請現場核對紙本。",
		"failed":  "工作機回報交付前停止。",
		"expired": "核准已過期，未交付文件。",
		"unknown": "結果不明，請現場核對。",
	}[state]
	if msg == "" {
		return nativeMCPUnavailable()
	}
	return nativeBackendResult(map[string]string{"job_id": id, "state": state, "message": msg + " 不可重送。"})
}

func (p nativeMCPPrincipal) printJobStatus(ctx context.Context, id string) (*mcp.CallToolResult, error) {
	cmd := workerCommand{Action: "lookup", ID: id}
	if !cmd.valid() || !p.active(ctx) {
		return nativeMCPUnavailable()
	}
	r := p.g.desk.workerCall(ctx, cmd)
	if r.Status != 200 || r.Job.ID != id || r.Job.PrintUntil == 0 || r.Job.Actor != p.g.workerActor(p.session) || !p.active(ctx) {
		return nativeMCPUnavailable()
	}
	return printState(id, r.Job.State)
}

// The running report is the single authorized fetch. Never send paths, NAS
// credentials or document bytes through the database or model.
func (g *accessGate) printDevice(ctx context.Context, w http.ResponseWriter, j splitJob, claim bool, binding string) {
	stop := func() {
		if claim {
			w.WriteHeader(204)
		} else {
			w.WriteHeader(409)
		}
	}
	if !g.windowsPrint() {
		stop()
		return
	}
	printer := g.worker.print
	v, ok := printer.grants.Load(j.ID)
	if !ok || time.Now().Unix() >= j.PrintUntil {
		stop()
		return
	}
	grant := v.(printGrant)
	c := grant.command
	p := grant.principal
	if c.Source != j.Source || c.Actor != j.Actor || c.Session != j.Session || c.Until != j.PrintUntil ||
		(claim && binding != printer.profile) || (!claim && (binding != j.Source || j.State != "claimed")) ||
		!p.active(ctx) {
		stop()
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	c = workerCommand{ID: j.ID, Actor: j.Actor, Session: j.Session}
	if claim {
		c.Action = "claim"
		r := g.desk.workerCall(ctx, c)
		if r.Status != 200 || r.Job.ID != j.ID || r.Job.Source != j.Source {
			stop()
			return
		}
		workerJSON(w, map[string]any{"jobId": j.ID, "tool": printTool, "sourceId": j.Source, "expiresAt": j.PrintUntil,
			"profile": printer.profile, "guard": j.Session, "color": grant.color, "mode": grant.mode, "pages": grant.pages, "sha256": fmt.Sprintf("%x", grant.proof)})
		return
	}
	sent := false
	g.withNativeNAS(ctx, p, grant.search, func(ctx context.Context, s *nasSession, owner string) (*mcp.CallToolResult, error) {
		ctx, done, err := s.begin(ctx, owner)
		if err != nil {
			return nativeMCPUnavailable()
		}
		defer done()
		if !s.candidate(grant.file) {
			return nativeMCPUnavailable()
		}
		src, err := s.download(ctx, grant.file)
		defer clear(src.Data)
		if err != nil || src.Kind != "pdf" || sha256.Sum256(src.Data) != grant.proof || !s.allowed(ctx) || time.Now().Unix() >= j.PrintUntil {
			return nativeMCPUnavailable()
		}
		c.Action, c.State = "report", "running"
		if g.desk.workerCall(ctx, c).Status != 204 || !s.allowed(ctx) || ctx.Err() != nil || time.Now().Unix() >= j.PrintUntil {
			return nativeMCPUnavailable()
		}
		printer.grants.Delete(j.ID)
		w.Header().Set("Content-Type", "application/pdf")
		w.Header().Set("Content-Length", strconv.Itoa(len(src.Data)))
		w.Header().Set("X-Job", j.ID)
		sent = true
		_, _ = w.Write(src.Data)
		return nil, nil
	})
	if !sent {
		stop()
	}
}
