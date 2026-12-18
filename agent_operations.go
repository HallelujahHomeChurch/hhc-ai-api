package main

import (
	"fmt"
	"strings"
	"time"
)

func (j *agentJob) choices() []agentChoice {
	t, verb, _ := strings.Cut(j.tool.ID, ".")
	result := []agentChoice{}
	add := func(id, label string) {
		if id != "" {
			result = append(result, agentChoice{id, label + " · " + id})
		}
	}
	if j.tool.ID == "news.create" {
		return nil
	}
	switch t {
	case "members", "units", "resources", "rosters", "meetings", "bookings":
		for _, item := range j.operationRows(t, verb) {
			add(item.str("id"), item.str("label"))
		}
	case "groups", "files":
		for _, m := range j.lineRows(t) {
			if t == "files" && m["canRetry"] == true {
				add(m.str("id"), m.str("name"))
			}
			if t == "groups" && agentPausableGroup(m) {
				add(m.str("id"), m.str("display_name"))
			}
		}
	case "live":
		for _, m := range agentRows(j.get("/admin/broadcast-sources")) {
			if m["configured"] == true {
				add(m.str("id"), m.str("name"))
			}
		}
	case "schedules":
		for _, m := range agentRows(j.get("/admin/campaign-schedules")) {
			add(m.str("id"), m.str("name"))
		}
	case "principals":
		for _, m := range agentRows(j.detail(accountAdmin + "/service-principals?page=1&per_page=20")["principals"]) {
			add(m.str("id"), m.str("name"))
		}
	case "recordings":
		for _, m := range agentRows(j.get("/admin/recordings")) {
			if j.recordingOK(m, verb) {
				add(m.str("id"), m.str("title"))
			}
		}
	case "news", "pages":
		path := "/admin/content/" + t + "?pageSize=100&sort=updatedAt&direction=desc"
		if t == "news" {
			path += "&kind=general"
		}
		for _, m := range agentRows(j.get(path)) {
			if agentContentOK(m, t, verb) {
				add(m.str("id"), agentCaption(m))
			}
		}
	case "bulletins":
		for _, issue := range agentRows(j.get("/admin/bulletins?pageSize=100&sort=date&direction=desc")) {
			for _, pdf := range agentRows(issue["versions"]) {
				if agentEditionOK(issue, pdf, verb) {
					add(issue.str("id")+":"+pdf.str("id"), issue.str("issueDate")+" · "+pdf.str("title")+" · "+pdf.str("locale"))
				}
			}
		}
	default:
		return nil
	}
	return result
}

func agentDescendant(units []agentRow, unit agentRow, ancestor string) bool {
	for i := 0; i < len(units) && unit.str("parentId") != ""; i++ {
		if unit.str("parentId") == ancestor {
			return true
		}
		unit = agentFind(units, "id", unit.str("parentId"))
	}
	return false
}
func (j *agentJob) manageUnit(units []agentRow, m agentRow) bool {
	if j.permission("*") {
		return true
	}
	if m.str("kind") == "church" {
		return false
	}
	if j.permission("memberships:manage") {
		return true
	}
	for _, grant := range agentRows(j.grants["orgRoles"]) {
		if grant.str("role") == "church_membership_manager" && agentDescendant(units, m, grant.row("orgUnit").str("id")) {
			return true
		}
	}
	return false
}
func (j *agentJob) operationRows(topic, verb string) []agentRow {
	var result []agentRow
	include := func(m agentRow, label string) {
		if !agentID.MatchString(m.str("id")) || m.num("version") == 0 || label == "" {
			j.failed = true
			return
		}
		m["label"] = label
		result = append(result, m)
	}
	switch topic {
	case "members", "units":
		units := agentRows(j.get(opsBase + "org-units?includeArchived=false"))
		for _, u := range units {
			if u.str("status") != "active" {
				continue
			}
			if topic == "units" {
				if j.manageUnit(units, u) {
					include(u, u.str("name"))
				}
				continue
			}
			church := u.str("id")
			if !agentID.MatchString(church) || u.str("kind") != "church" || !j.permission("memberships:manage") && !j.scope("church_membership_manager", church) {
				continue
			}
			for _, m := range agentRows(j.get(opsBase + "church-memberships?status=pending&limit=100&churchId=" + church)) {
				if len(result) >= 100 {
					return result
				}
				if m.str("status") != "pending" || m.str("churchOrgUnitId") != church || !agentID.MatchString(m.str("memberId")) {
					continue
				}
				label := u.str("name")
				m["churchVersion"] = u.num("version")
				if group := m.str("requestedOrgUnitId"); group != "" && group != church {
					unit := agentFind(units, "id", group)
					if unit.str("status") != "active" || !agentDescendant(units, unit, church) {
						continue
					}
					label += " · " + unit.str("name")
					m["unitVersion"] = unit.num("version")
				}
				member := m.str("memberId")
				include(m, label+" · 會員末碼 "+member[max(0, len(member)-8):])
			}
		}
	case "meetings":
		status := "active"
		if verb == "enable" {
			status = "paused"
		}
		for _, m := range agentRows(j.get(opsBase + "meetings?includeArchived=false")) {
			if m.str("status") == status && m.str("churchUnitId") != "" && (j.permission("operations:meetings:write") || j.scope("meeting_manager", m.str("churchUnitId"))) {
				include(m, m.str("name"))
			}
		}
	case "resources":
		for _, m := range agentRows(j.get(opsBase + "resources?includeArchived=false")) {
			if (m.str("status") == "active" || m.str("status") == "paused") && (j.permission("operations:resources:write") || m["canManage"] == true) {
				include(m, m.str("name"))
			}
		}
	case "rosters":
		for _, m := range agentRows(j.detail(opsBase + "booking-rosters")["items"]) {
			include(m, m.str("name"))
		}
	case "bookings":
		for _, m := range agentRows(j.detail(opsBase + "booking-queue?view=attention&limit=25")["items"]) {
			if interval := agentInterval(m); m.has("availableActions", verb) && interval.valid() {
				m["id"] = m.str("reservationId")
				include(m, m.str("resourceName")+" · "+interval.label())
			}
		}
	}
	return result
}

// Normalize before comparing the queue, detail and write receipt. Equivalent
// instants may be serialized with different offsets or fractional precision.
type agentBookingInterval struct{ start, end time.Time }

func agentInterval(m agentRow) agentBookingInterval {
	start, startErr := time.Parse(time.RFC3339, m.str("startsAt"))
	end, endErr := time.Parse(time.RFC3339, m.str("endsAt"))
	if startErr != nil || endErr != nil || !start.Before(end) {
		return agentBookingInterval{}
	}
	return agentBookingInterval{start.UTC(), end.UTC()}
}
func (v agentBookingInterval) valid() bool {
	return !v.start.IsZero()
}
func (v agentBookingInterval) label() string {
	taipei := time.FixedZone("Taipei", 8*3600)
	const layout = "2006-01-02 15:04:05.999999999"
	return v.start.In(taipei).Format(layout) + " ～ " + v.end.In(taipei).Format(layout) + "（台北時間）"
}
func (j *agentJob) operation(topic, verb string) agentPreview {
	id, name := j.values["id"], j.values["name"]
	row := agentFind(j.operationRows(topic, verb), "id", id)
	if row == nil {
		return agentPreview{}
	}
	resource := map[string]string{"meetings": "meetings", "units": "org-units", "members": "church-memberships", "resources": "resources", "rosters": "booking-rosters", "bookings": "resource-reservations"}[topic]
	path := opsBase + resource + "/" + id
	c := agentChange{Method: "POST", Path: path + "/" + verb, Version: row.num("version"), Expected: agentRow{"id": id}}
	lines := []string{row.str("label"), fmt.Sprintf("%s · 版本 %d", id, c.Version)}
	if topic == "members" {
		member := j.detail(opsBase + "members/" + row.str("memberId"))
		display := strings.TrimSpace(member.row("account").str("displayName"))
		if member.str("id") != row.str("memberId") || display == "" {
			return agentPreview{}
		}
		c.Expected["status"] = map[string]string{"approve": "active", "reject": "rejected"}[verb]
		c.Expected["memberId"] = row.str("memberId")
		c.Expected["churchOrgUnitId"] = row.str("churchOrgUnitId")
		impact := "核准後取得正式會籍。請核對申請與所屬單位。"
		if verb == "reject" {
			impact = "駁回此申請，申請人不會取得正式會籍。請核對申請與所屬單位。"
		}
		return agentWrite(c, []any{row, display}, append(lines, "申請人 · "+string([]rune(display)[0])+"＊＊", impact)...)
	}
	m := j.detail(path)
	if m.str("id") != id || m.num("version") != c.Version || m.str("status") != row.str("status") && topic != "rosters" {
		return agentPreview{}
	}
	switch topic {
	case "meetings":
		if row.str("churchUnitId") != m.str("churchUnitId") || m.str("name") != row.str("name") {
			return agentPreview{}
		}
		c.Path = path + "/" + map[string]string{"enable": "resume", "disable": "pause"}[verb]
		c.Expected["status"] = map[string]string{"enable": "active", "disable": "paused"}[verb]
		lines = append(lines, "將影響整個聚會與後續場次。")
	case "bookings":
		if m["canReview"] != true || m.str("resourceId") == "" || row.str("resourceId") != m.str("resourceId") || agentInterval(row) != agentInterval(m) {
			return agentPreview{}
		}
		if m["reviewExpired"] == true || m.str("reviewOutcome") == "expired" || m.str("reviewOutcome") == "change_expired" || m["availableActions"] != nil && !m.has("availableActions", verb) || verb == "approve" && m["hasConflict"] == true {
			return agentPreview{}
		}
		if deadline := m.str("reviewDeadline"); deadline != "" {
			when, _ := time.Parse(time.RFC3339, deadline)
			if !when.After(time.Now()) {
				return agentPreview{}
			}
		}
		pending := m.row("pendingReschedule")
		lines = append(lines, m.str("purpose"))
		c.Expected["resourceId"] = m.str("resourceId")
		c.Expected["status"] = "approved"
		if m.str("status") == "approved" {
			next := agentInterval(pending)
			if !next.valid() {
				return agentPreview{}
			}
			impact := "核准改期，釋出原時段。"
			if verb == "reject" {
				impact = "駁回改期，保留原時段。"
			}
			lines = append(lines, "申請改為 "+next.label(), impact)
		} else if m.str("status") != "requested" || m["pendingReschedule"] != nil {
			return agentPreview{}
		} else if verb == "reject" {
			c.Expected["status"] = "rejected"
			lines = append(lines, "駁回此筆預約。")
		} else {
			lines = append(lines, "核准此筆預約。")
		}
	default:
		if row.str("name") != m.str("name") || name == m.str("name") {
			return agentPreview{}
		}
		c.Method = "PUT"
		c.Path = path
		c.Expected["name"] = name
		switch topic {
		case "resources":
			if !j.permission("operations:resources:write") && m["canManage"] != true {
				return agentPreview{}
			}
			c.Body = m.pick("key description kind locationContentId timezone visibility")
		case "units":
			if row.str("kind") != m.str("kind") || row.str("parentId") != m.str("parentId") {
				return agentPreview{}
			}
			c.Body = m.pick("kind email description parentId")
		case "rosters":
			if len([]rune(name)) > 100 || !agentValidRoster(m, nil) {
				return agentPreview{}
			}
			c.Body = m.pick("memberIds resourceIds")
			lines = append(lines, fmt.Sprintf("保留 %d 位成員、%d 項資源。", len(m.arr("memberIds")), len(m.arr("resourceIds"))))
		}
		c.Body["name"] = name
		lines = append(lines, "改為「"+name+"」")
	}
	return agentWrite(c, m.pick("version churchUnitId parentId venueResourceId additionalVenueResourceIds status kind startsAt endsAt reviewDeadline pendingReschedule"), lines...)
}
