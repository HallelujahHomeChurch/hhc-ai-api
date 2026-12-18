package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/text/unicode/norm"
)

const (
	newsWrite     = "cms:news:read cms:news:write"
	newsPub       = "cms:news:read cms:news:publish"
	pagesPub      = "cms:pages:read cms:pages:publish"
	recRead       = "cms:recordings:read"
	recPub        = recRead + " cms:recordings:publish"
	bulletinRead  = "cms:bulletins:read"
	bulletinWrite = bulletinRead + " cms:bulletins:write"
	meetings      = "operations:meetings:read|meeting_manager operations:meetings:write|meeting_manager"
	bookings      = "operations:reservations:read|reservation_approver operations:reservations:approve|reservation_approver"
	memberships   = "memberships:read|church_membership_manager memberships:manage|church_membership_manager"
	resources     = "operations:resources:read|resource_manager operations:resources:write|resource_manager"
)

var agentTools = []agentTool{
	{"news.create", "新增消息草稿", "title date body", newsWrite},
	{"news.update", "修改消息草稿", "id title body", newsWrite},
	{"news.translate", "預覽消息簡中翻譯（可能付費）", "id", newsWrite},
	{"news.foreign", "預覽外語翻譯（可能付費）", "id target", newsWrite},
	{"news.publish", "發布消息並寄送通知", "id", newsPub + " campaigns:send"},
	{"news.withdraw", "下架消息", "id", newsPub},
	{"pages.publish", "發布網站頁面", "id", pagesPub},
	{"pages.withdraw", "下架網站頁面", "id", pagesPub},
	{"legal.inspect", "核對條款草稿版本", "scope", "cms:pages:read"},
	{"bulletins.inspect", "檢查週報 PDF 進度", "pdf", bulletinRead},
	{"bulletins.retry", "重試週報 PDF 掃描", "pdf", bulletinWrite},
	{"bulletins.update", "更改週報 PDF 草稿標題", "pdf title", bulletinWrite},
	{"paper_trace.inspect", "查看週報調查件數", "", "cms:bulletins:investigate"},
	{"recordings.update", "修改錄影標題", "id title", recRead + " cms:recordings:write"},
	{"recordings.publish", "發布錄影", "id", recPub},
	{"recordings.withdraw", "取消發布錄影", "id", recPub},
	{"analytics.inspect", "查看影音統計", "origin from to", recRead},
	{"video_trace.inspect", "核對影音調查權限", "", recRead + " cms:recordings:investigate"},
	{"live.create", "建立預定直播草稿", "id title description time", recPub + " cms:recordings:write"},
	{"notifications.create", "建立通知草稿", "name channel subject body", "campaigns:read campaigns:write"},
	{"schedules.inspect", "核對通知排程", "id", "campaigns:read"},
	{"meetings.enable", "恢復聚會", "id", meetings},
	{"meetings.disable", "暫停聚會", "id", meetings},
	{"bookings.approve", "核准預約申請", "id", bookings},
	{"bookings.reject", "駁回預約申請", "id", bookings},
	{"resources.update", "更改場地或車輛名稱", "id name", resources},
	{"rosters.update", "更改值班表名稱", "id name", "operations:resources:write|"},
	{"members.approve", "核准入會申請", "id", memberships},
	{"members.reject", "駁回入會申請", "id", memberships},
	{"units.update", "更改組織名稱", "id name", memberships},
	{"files.retry", "重試 LINE 檔案處理", "id", "admin"},
	{"groups.disable", "暫停 LINE 群組", "id", "admin"},
	{"users.disable", "核對停用帳號條件", "id", "users:read users:manage"},
	{"users.enable", "核對啟用帳號條件", "id", "users:read users:manage"},
	{"roles.create", "建立空白角色", "name", "rbac:read rbac:manage"},
	{"principals.inspect", "核對服務帳號狀態", "id", "iam:service-principals:read"},
	{"audit.inspect", "查看近期稽核結果", "", "audit:read"},
	{"overview.inspect", "核對我的後台授權", "", "*"},
	{"correction.inspect", "查看資料更正申請數", "", "*"},
	{"donations.inspect", "查詢奉獻沙盒訂單", "id", "donations:sandbox:test"},
}

func (j *agentJob) prepare() agentPreview {
	topic, verb, _ := strings.Cut(j.tool.ID, ".")
	v := j.values
	id := v["id"]
	switch topic {
	case "news", "pages":
		return j.content(topic, verb)
	case "bulletins":
		return j.bulletin(verb)
	case "recordings", "analytics", "live", "notifications", "schedules":
		return j.media(topic, verb)
	case "members", "units", "resources", "rosters", "bookings", "meetings":
		return j.operation(topic, verb)
	case "files", "groups":
		return j.line(topic)
	case "legal":
		if v["scope"] == "common" || v["scope"] == "verified-member" {
			m := j.detail("/admin/legal/" + v["scope"])
			return agentInfo(fmt.Sprintf("草稿版本 %d，條款 %s，隱私權 %s", m.num("version"), m.str("termsVersion"), m.str("privacyNoticeVersion")))
		}
	case "paper_trace":
		m := j.detail("/admin/bulletin-watermark-investigations?limit=50")
		return agentInfo(fmt.Sprintf("第一頁共 %d 筆調查，詳情請回週報調查頁。", len(m.arr("items"))))
	case "video_trace":
		items := agentRows(j.get("/admin/recordings"))
		if items != nil {
			return agentInfo(fmt.Sprintf("有影音調查權限。錄影清單共 %d 筆。", len(items)))
		}
	case "overview":
		return agentInfo(fmt.Sprintf("角色 %d 個，具有全域權限。", len(j.profile.arr("roles"))))
	case "correction":
		if j.detail("/account/v1/oauth-providers").row("dataRequests").row("emailCorrection")["enabled"] == true {
			return agentInfo(fmt.Sprintf("第一頁共 %d 筆更正申請。", len(j.detail(accountAdmin+"/data-requests/requests?limit=20").arr("items"))))
		}
	case "audit":
		now := time.Now().UTC()
		page := j.detail("/admin/audit/events?from=" + url.QueryEscape(now.Add(-24*time.Hour).Format(time.RFC3339)) + "&to=" + url.QueryEscape(now.Format(time.RFC3339)) + "&limit=50&sort=time&direction=desc")
		totals := map[string]int{}
		for _, event := range agentRows(page["events"]) {
			totals[event.str("outcome")]++
		}
		if page.arr("events") != nil {
			return agentInfo(fmt.Sprintf("近 24 小時最新 %d 筆，成功 %d、失敗 %d、拒絕 %d。", len(page.arr("events")), totals["success"], totals["failure"], totals["denied"]))
		}
	case "donations":
		m := j.detail("/admin/donations/sandbox/orders/" + id)
		if m.str("id") == id && m.str("currency") == "TWD" && m.str("environment") == "sandbox" {
			return agentInfo("沙盒訂單 " + id + " · " + m.str("creation_state"))
		}
	case "users":
		if id == j.profile.str("id") {
			break
		}
		m := j.detail(accountAdmin + "/users/" + id)
		if m.str("id") == id && m["is_active"] == (verb == "disable") && m["deletionStatus"] == nil && !m.has("roles", "admin") && m.arr("effective_permissions") != nil && !m.has("effective_permissions", "*") && !m.has("direct_permissions", "*") {
			return agentInfo(fmt.Sprintf("%s · 原有角色 %d 個。條件符合，尚未變更。請在使用者詳情重新確認。", id, len(m.arr("roles"))))
		}
	case "principals":
		m := j.detail(accountAdmin + "/service-principals/" + id)
		if m.str("id") == id {
			return agentInfo(fmt.Sprintf("%s · 啟用 %v · 授權 %d 項", m.str("name"), m["active"], len(m.arr("permissions"))))
		}
	case "roles":
		name := v["name"]
		key := strings.TrimSpace(norm.NFKC.String(name))
		if strings.EqualFold(key, "admin") || key == "*" || key == "" || len([]rune(name)) > 64 {
			break
		}
		roles := agentRows(j.get(accountAdmin + "/rbac/roles"))
		if roles == nil {
			break
		}
		for _, r := range roles {
			if strings.EqualFold(key, strings.TrimSpace(norm.NFKC.String(r.str("name")))) {
				return agentPreview{}
			}
		}
		return agentWrite(agentChange{Method: "POST", Path: accountAdmin + "/rbac/roles", Body: agentRow{"name": name}, Expected: agentRow{"name": name}}, nil, "新增空白角色「"+name+"」。無初始授權，不指派帳號。")
	}
	return agentPreview{}
}
func agentInfo(lines ...string) agentPreview { return agentPreview{Summary: lines} }
func agentWrite(c agentChange, evidence any, lines ...string) agentPreview {
	return agentPreview{Summary: lines, Change: c, Evidence: evidence}
}
func agentRosterIDs(ids []any) map[string]bool {
	if ids == nil {
		return nil
	}
	set := make(map[string]bool, len(ids))
	for _, raw := range ids {
		id, ok := raw.(string)
		if !ok || !agentID.MatchString(id) || set[id] {
			return nil
		}
		set[id] = true
	}
	return set
}
func agentValidRoster(m agentRow) bool {
	count, _ := m["memberCount"].(json.Number)
	return count.String() == strconv.Itoa(len(m.arr("memberIds"))) &&
		agentRosterIDs(m.arr("memberIds")) != nil && agentRosterIDs(m.arr("resourceIds")) != nil
}

func (j *agentJob) receipt(p agentPreview, m agentRow) []string {
	if m == nil {
		return nil
	}
	for k, v := range p.Change.Expected {
		if m[k] != v {
			return nil
		}
	}
	switch j.tool.ID {
	case "news.translate", "news.foreign":
		t := m.row("translation")
		if m.num("sourceVersion") != p.Change.Version || t.str("body") == "" || t.str("title") == "" {
			return nil
		}
		return []string{"翻譯預覽，尚未儲存", t.str("title"), t.str("body"), t.str("imageAlt")}
	case "news.publish", "pages.publish":
		if m.str("status") != "publishing" && m.str("status") != "published" {
			return nil
		}
	case "news.withdraw", "pages.withdraw":
		if m.str("status") != "unpublishing" && m.str("status") != "unpublished" {
			return nil
		}
	case "live.create":
		b := m.row("broadcast")
		if b.str("recordingId") == "" || b.str("phase") != "draft" || b["announced"] != false {
			return nil
		}
	case "roles.create", "news.create", "notifications.create":
		if m.str("id") == "" {
			return nil
		}
	case "bulletins.update":
		_, pdf, _ := strings.Cut(j.values["pdf"], ":")
		if agentFind(agentRows(m["versions"]), "id", pdf).str("title") != j.values["title"] {
			return nil
		}
	case "bookings.approve", "bookings.reject":
		// An approved reservation stays approved on either reschedule decision.
		before, _ := p.Evidence.(agentRow)
		expected := agentInterval(before)
		if change := before.row("pendingReschedule"); change != nil && j.tool.ID == "bookings.approve" {
			expected = agentInterval(change)
		}
		if m["pendingReschedule"] != nil || !expected.valid() || agentInterval(m) != expected {
			return nil
		}
	case "rosters.update":
		if !agentValidRoster(m) {
			return nil
		}
		for _, field := range []string{"memberIds", "resourceIds"} {
			if !maps.Equal(agentRosterIDs(m.arr(field)), agentRosterIDs(p.Change.Body.arr(field))) {
				return nil
			}
		}
	}
	if p.Change.Version > 0 && (p.Change.Method == "PUT" || strings.HasPrefix(p.Change.Path, opsBase)) && m.num("version") <= p.Change.Version {
		return nil
	}
	return []string{"已送出「" + j.tool.Label + "」。請回後台核對最新狀態。"}
}
func (j *agentJob) lineRows(topic string) []agentRow {
	if topic == "files" {
		m, _ := j.request(agentChange{Method: "POST", Path: lineBase + "/files/search", Body: agentRow{"attentionOnly": true}}).(map[string]any)
		return agentRows(m["files"])
	}
	return agentRows(j.detail(lineBase + "/groups")["groups"])
}
func agentPausableGroup(m agentRow) bool {
	return m.str("state") == "active" && m["bookingOnly"] == false
}

func (j *agentJob) line(topic string) agentPreview {
	id := j.values["id"]
	m := agentFind(j.lineRows(topic), "id", id)
	if m == nil {
		return agentPreview{}
	}
	c := agentChange{Method: "POST", Expected: agentRow{"state": "completed"}}
	if topic == "files" {
		rev, err := strconv.ParseInt(m.str("revision"), 10, 64)
		if m["canRetry"] != true || err != nil || rev < 1 || strconv.FormatInt(rev, 10) != m.str("revision") {
			return agentPreview{}
		}
		c.Path = lineBase + "/files/" + id + "/retry"
		c.Body = agentRow{"expectedRevision": m.str("revision"), "operationId": j.proposal.operation}
		return agentWrite(c, m.pick("groupId revision status"), m.str("name"), id, "重新處理這份 LINE 檔案。")
	}
	// The harness expects a JS safe integer for groups and an int64
	// decimal string for file revisions.
	rev, e := strconv.ParseInt(m.str("revision"), 10, 54)
	if e != nil || rev < 1 || !agentPausableGroup(m) {
		return agentPreview{}
	}
	if j.proposal.line == nil {
		preview, _ := j.request(agentChange{Method: "POST", Path: lineBase + "/groups/" + id + "/preview", Body: agentRow{"action": "pause", "expectedRevision": rev}}).(map[string]any)
		j.proposal.line = agentRow(preview).pick("id groupId action revision expiresAt token text")
	}
	preview := j.proposal.line
	until, _ := time.Parse(time.RFC3339, preview.str("expiresAt"))
	if preview.str("groupId") != id || !agentID.MatchString(preview.str("id")) || preview.num("revision") != rev || preview.str("action") != "pause" || !until.After(time.Now()) || preview.str("token") == "" || len(preview.str("token")) > 256 || preview.str("text") == "" || len(preview.str("text")) > 20000 {
		return agentPreview{}
	}
	c.Path = lineBase + "/operations/" + preview.str("id") + "/confirm"
	c.Body = agentRow{"token": preview.str("token")}
	return agentWrite(c, m.pick("revision display_name source_count sharing_enabled collection_id"), m.str("display_name"), id, preview.str("text"))
}
