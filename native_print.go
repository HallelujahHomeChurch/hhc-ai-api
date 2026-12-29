package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func (g *accessGate) nativePrintTool(server *mcp.Server, p nativeMCPPrincipal) {
	fields := map[string]string{"search_id": "nas_search 搜尋識別碼", "handle": "尚未閱讀的 PDF handle", "color": "mono 黑白或 color 彩色", "fold": "none 一般 A4、a3 單面、a3_short 短邊雙面（皆限 A3 橫向平張）、flat 拼版平張、each 各張對折、set 兩張合折為小冊子"}
	server.AddTool(&mcp.Tool{Name: "hhc_print_preview", Title: "教會列印校樣（不送印）",
		Description: "依本人要求預覽 NAS PDF。一般 A4 直式單面或 A3 橫向單面／短邊雙面 1–80 頁，或 8 頁 A4 拼版、4 面已拼版 A3 短邊雙面。一份、無裝訂。確認只核對校樣，不會出紙。",
		InputSchema: nativeMCPStringSchema(fields)}, g.printHandler(p, false))
	if g.nativeOIDC.delivery == nil && !g.windowsPrint() {
		return
	}
	title, modes := "送印一份彩色小冊子", "僅 color、set。"
	if g.windowsPrint() {
		title, modes = "送印一份 A3 平張", "僅 1–12 頁 a3 或 a3_short、mono 或 color。取件前勿關閉 NAS 搜尋。"
	}
	server.AddTool(&mcp.Tool{Name: "hhc_print_submit", Title: title,
		Description: "僅限本人明確要求實際送印，使用未用過的 nas_search PDF handle。" + modes + "將先顯示完整設定要求本人確認。不可重送。", InputSchema: nativeMCPStringSchema(fields)}, g.printHandler(p, true))
	server.AddTool(&mcp.Tool{Name: "hhc_print_status", Title: "查詢本人送印收據", Description: "只查本人工作。已傳送不代表已出紙。", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}, InputSchema: nativeMCPStringSchema(map[string]string{"job_id": "本人送印工作 ID"})}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if req.Params == nil {
			return nativeMCPUnavailable()
		}
		a, ok := nativeStringArgs(req.Params.Arguments, "job_id")
		if !ok || !nasTab.MatchString(a["job_id"]) {
			return nativeMCPUnavailable()
		}
		if g.windowsPrint() {
			return p.printJobStatus(ctx, a["job_id"])
		}
		return p.printReceipt(ctx, "status", a["job_id"], nil, time.Time{})
	})
}

func (g *accessGate) printHandler(p nativeMCPPrincipal, send bool) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		params := req.Params
		if params == nil || !p.active(ctx) {
			return nativeMCPUnavailable()
		}
		args, ok := nativeStringArgs(params.Arguments, "search_id", "handle", "color", "fold")
		color := map[string]string{"mono": "黑白", "color": "彩色"}[args["color"]]
		a3 := args["fold"] == "a3" || args["fold"] == "a3_short"
		fold := map[string]string{"a3": "平張不折", "a3_short": "平張不折", "none": "不折", "flat": "平張", "each": "每張各自對折", "set": "兩張整組自動對折為 1 份 A4 小冊子"}[args["fold"]]
		if !ok || !nasTab.MatchString(args["search_id"]) || !nasToken.MatchString(args["handle"]) || color == "" || fold == "" {
			return nativeMCPUnavailable()
		}
		purpose, profile := "print-proof-v1", ""
		if send && g.windowsPrint() {
			if !a3 || g.nativeOIDC.delivery != nil {
				return nativeMCPUnavailable()
			}
			purpose, profile = printTool, g.worker.print.profile
		} else if send {
			if args["color"] != "color" || args["fold"] != "set" || g.nativeOIDC.delivery == nil {
				return nativeMCPUnavailable()
			}
			profile = g.nativeOIDC.delivery.profile
			purpose = "print-C-v1"
		}
		var prior agentProposal
		if params.RequestState != "" {
			var accepted, valid bool
			prior, accepted, valid = g.nativeConfirmed(p, purpose, params)
			if !valid {
				return nativeMCPUnavailable()
			}
			if !accepted {
				return nativeMCPText("已取消校樣，未送印。"), nil
			}
		} else if len(params.InputResponses) != 0 {
			return nativeMCPUnavailable()
		}

		return g.withNativeNAS(ctx, p, args["search_id"], func(ctx context.Context, s *nasSession, owner string) (*mcp.CallToolResult, error) {
			deliveryCtx := ctx
			ctx, done, err := s.begin(ctx, owner)
			if err != nil {
				return nativeMCPUnavailable()
			}
			defer done()
			file := s.selected
			if params.RequestState == "" {
				file = s.files[args["handle"]]
				delete(s.files, args["handle"])
			}
			if !s.candidate(file) || !strings.HasSuffix(strings.ToLower(file.Path), ".pdf") {
				return nativeMCPUnavailable()
			}
			binding := agentHash(purpose, profile, p.direct.nativeUserID, args, file)
			if params.RequestState != "" && prior.operation != fmt.Sprintf("%x", binding) {
				return nativeMCPUnavailable()
			}
			src, err := s.download(ctx, file)
			if err != nil {
				return nativeMCPUnavailable()
			}
			defer clear(src.Data)
			plain := args["fold"] == "none" || a3
			src.Kind = "print-pdf"
			if plain {
				src.Kind = "print-a4"
				if a3 {
					src.Kind = "print-a3"
				}
			}
			var result job
			err = g.desk.post(ctx, "http://127.0.0.1:8084/convert", src, &result)
			defer clear(result.Data)
			if err != nil || len(result.Data) > maxFile || !bytes.HasPrefix(result.Data, []byte("%PDF-")) ||
				!s.allowed(ctx) || !s.unchanged(ctx, file) || !p.active(ctx) || !s.allowed(ctx) {
				return nativeMCPUnavailable()
			}
			layout := "8 頁 A4 → 8｜1、2｜7、6｜3、4｜5"
			sheets, pages := 2, 0
			if plain {
				count, e := strconv.Atoi(result.Text)
				if result.Kind != strings.TrimPrefix(src.Kind, "print-") || e != nil || count < 1 || count > 80 || (send && count > 12) || !bytes.Equal(src.Data, result.Data) {
					return nativeMCPUnavailable()
				}
				pages, sheets = count, count
				layout = fmt.Sprintf("A4 直式單面 %d 張，原頁序", sheets)
				if a3 {
					mode := "單面"
					if args["fold"] == "a3_short" {
						mode = "短邊雙面"
						sheets = (count + 1) / 2
					}
					layout = fmt.Sprintf("A3 橫向%s %d 頁、%d 張，原頁序", mode, count, sheets)
				}
			} else if result.Kind == "preimposed" && bytes.Equal(src.Data, result.Data) {
				layout = "4 面已拼版 A3，保留原順序，請自行核對頁碼"
			} else if result.Kind != "booklet" {
				return nativeMCPUnavailable()
			}
			if !plain {
				layout += "，A3 橫向 2 張，短邊雙面"
			}
			hash := sha256.Sum256(result.Data)
			digest := agentHash(binding, sha256.Sum256(src.Data), hash, result.Kind, layout)
			if params.RequestState == "" {
				summary := fmt.Sprintf("文件 %q\n%s\n%s，%s。1 份，不裝訂、不打孔。\n校樣摘要 %x", strings.TrimPrefix(file.Path, s.root+"/"), layout, color, fold, hash[:8])
				message := "僅確認校樣，不會送印。進紙盤與換盤保護待驗收。\n" + summary
				proposal := agentProposal{digest: digest, operation: fmt.Sprintf("%x", binding)}
				if send {
					proposal.printID = uuid.NewString()
					action := "確認後立即送印，僅此一份。教會指定設備，固定紙盤 3 白紙，禁止換盤。"
					if a3 {
						action = "確認後由 Windows 工作機取件一次。C4571，固定 3 號盤白色薄紙，禁止換盤。以 150 dpi 等倍輸出，邊緣可能裁切。取件前請保持搜尋有效，逾期不執行。"
					}
					message = fmt.Sprintf("%s工作 %s。\n", action, proposal.printID) + summary
				}
				return g.nativeConfirmation(p, purpose, message, proposal)
			}
			if digest != prior.digest || !time.Now().Before(prior.expires) {
				return nativeMCPUnavailable()
			}
			if send {
				if a3 {
					return p.queuePrint(ctx, prior, file, args, hash, pages)
				}
				return p.printReceipt(deliveryCtx, "submit", prior.printID, result.Data, prior.expires)
			}
			return nativeBackendResult(map[string]any{"state": "proof_checked", "dispatchAllowed": false, "sheets": sheets, "copies": 1, "color": args["color"], "fold": args["fold"], "layout": layout, "proof": fmt.Sprintf("%x", hash[:8]), "message": "已核對校樣，未排入佇列，未送印。"})
		})
	}
}
