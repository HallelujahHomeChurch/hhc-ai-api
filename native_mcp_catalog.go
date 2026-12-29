package main

import (
	"context"
	"fmt"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Native catalog administration uses only the current global HHC role. The
// official Open WebUI user's local role has no authority over church tools.
func (g *accessGate) nativeCatalogTools(server *mcp.Server, p nativeMCPPrincipal) {
	if p.direct == nil || p.session.role != "admin" || g.desk == nil {
		return
	}
	reg := g.mcp
	active := func(ctx context.Context) bool { return p.session.role == "admin" && p.active(ctx) }
	server.AddTool(&mcp.Tool{
		Name: "hhc_mcp_catalog", Title: "教會共用 MCP 登錄",
		Description: "列出已核准的共用工具、開通狀態、用途及角色（限全域管理員）。",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false},
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if req.Params == nil || !active(ctx) {
			return nativeMCPUnavailable()
		}
		selection := reg.selection(ctx)
		if selection == nil {
			return nativeMCPUnavailable()
		}
		items := []map[string]any{}
		for _, b := range selection.profiles {
			role, enabled := selection.roles[fingerprint(b)]
			if !enabled {
				role = b.Role
			}
			provider := ""
			if b.OAuth != nil {
				provider = b.OAuth.Provider
			}
			items = append(items, map[string]any{"id": b.ID, "name": b.Label, "tool": b.Tool, "provider": provider, "enabled": enabled, "minRole": b.Role, "role": role})
		}
		if !active(ctx) {
			return nativeMCPUnavailable()
		}
		return nativeBackendResult(map[string]any{"tools": items})
	})
	server.AddTool(&mcp.Tool{
		Name: "hhc_mcp_configure", Title: "開通或停用教會共用 MCP",
		Description: "全域管理員可在本人確認後，啟用或停用已核准登錄的工具。id 來自 hhc_mcp_catalog，action 為 enable 或 disable；role 為 user、admin（停用時空白）。",
		InputSchema: nativeMCPStringSchema(map[string]string{"id": "已核准工具 ID", "action": "enable 或 disable", "role": "user、admin，停用時空白"}),
	}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if req.Params == nil || !active(ctx) {
			return nativeMCPUnavailable()
		}
		args, ok := nativeConnectionArgs(req.Params.Arguments, "id", "action", "role")
		if !ok {
			return nativeMCPUnavailable()
		}
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		selection := reg.selection(ctx)
		if selection == nil {
			return nativeMCPUnavailable()
		}
		var b mcpBinding
		for _, item := range selection.profiles {
			if item.ID == args["id"] {
				b = item
				break
			}
		}
		action, role := args["action"], args["role"]
		if b.ID == "" || !(action == "enable" && (role == "admin" || role == b.Role) || action == "disable" && role == "") {
			return nativeMCPUnavailable()
		}
		key := fingerprint(b)
		digest := agentHash(selection.revision, b, action, role)
		purpose := "catalog-configure:" + b.ID
		if req.Params.RequestState == "" {
			message := "停用 " + b.Label + " 的共用工具？現有個人授權會保留。"
			if action == "enable" {
				message = "啟用 " + b.Label + " 的共用工具 " + b.Tool + "，開通角色：" + role + "？"
				if b.OAuth != nil {
					message += "\n供應商 OAuth 範圍：" + b.OAuth.provider().scope
				}
			}
			return g.nativeConfirmation(p, purpose, message, agentProposal{digest: digest})
		}
		prior, approved, valid := g.nativeConfirmed(p, purpose, req.Params)
		if !valid || !approved || prior.digest != digest || !active(ctx) {
			return nativeMCPUnavailable()
		}
		if action == "disable" {
			delete(selection.roles, key)
		} else {
			// A service-authenticated remote binding must still pass its
			// existing read-only tool discovery check. Personal OAuth profiles
			// cannot access a provider until each user grants authorization.
			if b.OAuth == nil {
				release, ok := g.nativeMCPSlot()
				if !ok {
					return nativeMCPUnavailable()
				}
				defer release()
				call := mcpHTTP{reg.transport, b, fmt.Sprintf("%x", g.desk.key(p.session.user, "mcp:"+b.ID)), p.session.role, opaque()}
				if _, ok := call.read(ctx, nil, func() bool { return active(ctx) }); !ok {
					return nativeMCPUnavailable()
				}
			}
			selection.roles[key] = role
		}
		if !active(ctx) || reg.commitSelection(ctx, selection, g.desk.key(p.session.user, "mcp-admin")) != 0 {
			return nativeMCPUnavailable()
		}
		if !active(ctx) {
			return nativeOutcomeUnknown()
		}
		return nativeBackendResult(map[string]any{"id": b.ID, "enabled": action == "enable", "role": role})
	})
}
