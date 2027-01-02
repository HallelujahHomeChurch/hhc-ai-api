package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"time"

	"github.com/HallelujahHomeChurch/hhc-ai-api/internal/projector"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type projectorProfile struct {
	Endpoint, ReadToken, ControlToken, CA string
}

type nativeCatalogFile struct {
	Tools      []mcpBinding
	Projectors *projectorProfile
}

// Keep the existing catalog array compatible; a protected new catalog version
// can optionally configure the projector service without a new vault binding.
func decodeNativeCatalog(raw []byte) (nativeCatalogFile, bool) {
	var result nativeCatalogFile
	if len(raw) == 0 || len(raw) > 65536 || !json.Valid(raw) || !unique(json.NewDecoder(bytes.NewReader(raw)), 0) {
		return result, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if bytes.TrimSpace(raw)[0] == '[' {
		err := dec.Decode(&result.Tools)
		return result, err == nil
	}
	if dec.Decode(&result) != nil || result.Tools == nil {
		return result, false
	}
	return result, true
}

func loadProjector(env func(string) string) (*projector.Client, error) {
	raw, err := os.ReadFile(mcpFile)
	if os.IsNotExist(err) {
		return nil, nil
	}
	defer clear(raw)
	if err != nil {
		return nil, ErrUnavailable
	}
	catalog, ok := decodeNativeCatalog(raw)
	if !ok {
		return nil, ErrUnavailable
	}
	profile := catalog.Projectors
	if profile == nil {
		return nil, nil
	}
	if env("WEBUI_MCP_NATIVE_OIDC") != "true" {
		return nil, ErrUnavailable
	}
	return projector.NewClient(profile.Endpoint, projector.Credentials{Read: profile.ReadToken, Control: profile.ControlToken}, []byte(profile.CA))
}

func projectorSnapshot(result *mcp.CallToolResult) (projector.Result, bool) {
	var snapshot projector.Result
	if result == nil || result.IsError || len(result.Content) != 1 {
		return snapshot, false
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok || len(text.Text) > 8192 || json.Unmarshal([]byte(text.Text), &snapshot) != nil || snapshot.Outcome != "observed" || !projector.ValidTarget(snapshot.Target) || snapshot.Power == "unknown" {
		return snapshot, false
	}
	return snapshot, true
}

func (g *accessGate) nativeProjectorTools(server *mcp.Server, p nativeMCPPrincipal) {
	if g.nativeOIDC == nil || g.nativeOIDC.projectors == nil || p.direct == nil {
		return
	}
	client := g.nativeOIDC.projectors
	canControl := p.session.role == "admin" && !p.childReadOnly()
	for _, name := range projector.ToolNames(canControl) {
		write := name != projector.Status
		server.AddTool(&mcp.Tool{Name: name, Title: projector.Title(name), Description: projector.Title(name) + "。left 是左投影機，center 是中央投影機。切換訊源前先查目前可用訊源；mute 只支援影音一起遮蔽或恢復。遇到未知結果先重新查詢，不要重送。", InputSchema: projector.Schema(name, false), Annotations: &mcp.ToolAnnotations{ReadOnlyHint: !write, DestructiveHint: &write}}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			active := func() bool {
				return p.active(ctx) && p.present() && (!write || canControl && !p.childReadOnly() && p.session.role == "admin")
			}
			if req.Params == nil || !active() {
				return nativeMCPUnavailable()
			}
			args, ok := projector.ParseArgs(name, req.Params.Arguments, false)
			if !ok {
				return nativeMCPUnavailable()
			}
			slot, ok := g.nativeMCPSlot()
			if !ok {
				return nativeMCPUnavailable()
			}
			defer slot()
			if !write {
				result, err := client.Call(ctx, name, args.Args, "", time.Time{}, active)
				if err != nil {
					return nativeMCPUnavailable()
				}
				return result, nil
			}
			purpose := "projector:" + name
			if req.Params.RequestState != "" {
				prior, approved, valid := g.nativeConfirmed(p, purpose, req.Params)
				if !valid || !approved || !active() {
					return nativeMCPUnavailable()
				}
				result, err := client.Call(ctx, projector.Status, projector.Args{Target: args.Target}, "", time.Time{}, active)
				if err != nil {
					return nativeMCPUnavailable()
				}
				snapshot, ok := projectorSnapshot(result)
				if !ok || snapshot.Target != args.Target || prior.digest != agentHash(name, args.Args, snapshot.Power, snapshot.Input, snapshot.Mute, snapshot.Inputs) || !active() {
					return nativeMCPUnavailable()
				}
				result, err = client.Call(ctx, name, args.Args, projector.StateKey(snapshot), prior.expires, func() bool { return active() && time.Now().Before(prior.expires) })
				if err != nil {
					return nativeOutcomeUnknown()
				}
				return result, nil
			}
			result, err := client.Call(ctx, projector.Status, projector.Args{Target: args.Target}, "", time.Time{}, active)
			if err != nil {
				return nativeMCPUnavailable()
			}
			snapshot, ok := projectorSnapshot(result)
			if !ok || snapshot.Target != args.Target || !active() {
				return nativeMCPUnavailable()
			}
			message := projector.Title(name) + "\n投影機：" + map[string]string{"left": "左側", "center": "中央"}[args.Target] + "\n目前電源：" + snapshot.Power
			if args.Input != "" {
				message += "\n目標訊源：" + args.Input
			}
			if args.Mute != "" {
				message += "\n影音遮蔽：" + args.Mute
			}
			return g.nativeConfirmation(p, purpose, message, agentProposal{digest: agentHash(name, args.Args, snapshot.Power, snapshot.Input, snapshot.Mute, snapshot.Inputs)})
		})
	}
}
