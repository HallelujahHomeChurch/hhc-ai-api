package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

func (j *agentJob) recordingOK(m agentRow, verb string) bool {
	if m.row("capture").str("autoPublish") == "pending" || m.num("version") == 0 || m.str("packageId") == "" || m.str("uploadedAt") == "" || m.str("readyAt") == "" || strings.TrimSpace(m.str("title")) == "" || len([]rune(m.str("title"))) > 180 || len([]rune(m.str("description"))) > 5000 {
		return false
	}
	expires, _ := time.Parse(time.RFC3339, m.str("expiresAt"))
	if !expires.After(time.Now()) && !(m.str("expiresAt") == "" && m["permanentRetention"] == true) {
		return false
	}
	if m.str("status") == "draft" {
		return verb == "update" || verb == "publish"
	}
	return m.str("status") == "published" && (verb == "withdraw" || verb == "update" && j.permission("cms:recordings:publish"))
}
func (j *agentJob) media(t, verb string) agentPreview {
	v := j.values
	id, title := v["id"], v["title"]
	if len([]rune(title)) > 180 {
		return agentPreview{}
	}
	switch t {
	case "recordings":
		path := "/admin/recordings/" + id
		m := j.detail(path)
		if m.str("id") != id || !j.recordingOK(m, verb) {
			break
		}
		c := agentChange{Method: "POST", Path: path, Version: m.num("version"), Expected: agentRow{"id": id, "title": m.str("title")}}
		lines := []string{m.str("title"), id, fmt.Sprintf("版本 %d · %s", c.Version, m.str("status"))}
		if verb == "update" {
			if title == m.str("title") {
				break
			}
			c.Method = "PATCH"
			c.Body = agentRow{"title": title}
			c.Expected["title"] = title
			c.Expected["status"] = m.str("status")
			lines = append(lines, "新標題 "+title+"。已發布的錄影將同步變更。")
		} else {
			if m["hidden"] == true {
				lines = append(lines, "會清除目前的隱藏設定。")
			}
			if verb == "publish" {
				c.Path += "/publish"
				c.Body = agentRow{}
				c.Expected["status"] = "published"
				lines = append(lines, m.str("description"), "有權限的會員可觀看此錄影。")
			} else {
				c.Path += "/unpublish"
				c.Expected["status"] = "draft"
				lines = append(lines, "改回草稿，停止會員觀看。")
			}
		}
		return agentWrite(c, m.pick("packageId uploadedAt readyAt expiresAt permanentRetention selectedCoverId featured hidden capture"), lines...)
	case "live":
		scheduled, err := time.ParseInLocation("2006-01-02T15:04", v["time"], time.FixedZone("Taipei", 8*3600))
		source := agentFind(agentRows(j.get("/admin/broadcast-sources")), "id", id)
		if err != nil || !scheduled.After(time.Now()) || source["configured"] != true || source.num("revision") == 0 {
			break
		}
		c := agentChange{Method: "POST", Path: "/admin/studio/broadcasts", Body: agentRow{"sourceId": id, "expectedSourceRevision": source.num("revision"), "title": title, "description": v["description"], "scheduledAt": scheduled.UTC().Format(time.RFC3339), "cover": agentRow{"mode": "auto"}, "operationKey": j.proposal.operation}, Expected: agentRow{"sourceId": id, "mode": "scheduled"}}
		// Gateway limits the complete JSON body, including escaping, to 16 KiB.
		if raw, err := json.Marshal(c.Body); err != nil || len(raw) > 16<<10 {
			break
		}
		return agentWrite(c, nil, title, v["description"], source.str("name")+" · "+id, "台北時間 "+v["time"], "建立私人草稿，自動擷取縮圖。請至控制室公告與開播。正常停止串流後會自動結束，回放處理完成後自動發布。")
	case "notifications":
		if len(v["name"]) > 120 || len(v["body"]) > 20000 {
			break
		}
		channel := v["channel"]
		audience := map[string]string{"email": "newsletter", "web_push": "all"}[channel]
		if audience == "" {
			break
		}
		translation := agentRow{"subject": v["subject"], "body": v["body"]}
		if channel == "web_push" {
			translation["clickBehavior"] = "home"
		}
		c := agentChange{Method: "POST", Path: "/admin/campaigns", Body: agentRow{"name": v["name"], "channel": channel, "audienceType": audience, "roleId": "", "userIds": []string{}, "translations": agentRow{"zh-Hant": translation}}, Expected: agentRow{"status": "draft"}}
		return agentWrite(c, nil, v["name"], channel+" · "+audience, v["subject"], v["body"], "只建立繁中草稿，不會寄送。請到通知中心核對語言及對象。")
	case "schedules":
		item := agentFind(agentRows(j.get("/admin/campaign-schedules")), "id", id)
		if item != nil {
			return agentInfo(item.str("name"), fmt.Sprintf("啟用 %v · %s · %s", item["enabled"], item.str("channel"), item.str("audienceType")), "下次執行 "+item.str("nextRunAt"))
		}
	case "analytics":
		start, e := time.Parse(time.DateOnly, v["from"])
		end, f := time.Parse(time.DateOnly, v["to"])
		origin := v["origin"]
		if e != nil || f != nil || end.Before(start) || end.Sub(start) > 365*24*time.Hour || origin != "all" && origin != "upload" && origin != "live" {
			break
		}
		m := j.detail("/admin/recordings/analytics?limit=1&origin=" + origin + "&from=" + v["from"] + "&to=" + v["to"])
		filter, summary := m.row("filter"), m.row("summary")
		if filter.str("origin") != origin || filter.str("from") != v["from"] || filter.str("to") != v["to"] || filter.str("timezone") != "Asia/Taipei" || summary == nil {
			break
		}
		return agentInfo(v["from"]+" ～ "+v["to"]+"（台北時間）", fmt.Sprintf("錄影 %d 場，已量測 %d 場，觀看 %d 次，累計 %d 秒。", summary.num("recordingCount"), summary.num("measuredRecordingCount"), summary.num("totalViews"), summary.num("watchSeconds")))
	}
	return agentPreview{}
}
