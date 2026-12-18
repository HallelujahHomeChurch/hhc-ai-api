package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

func agentContentOK(m agentRow, t, verb string) bool {
	if m.num("version") == 0 || m.str("module") != t {
		return false
	}
	if t == "news" && m.str("kind") != "general" {
		return false
	}
	if t == "pages" && !(m.str("pageKey") == "home" && m.str("pageTemplate") == "home.v2" || m.str("pageKey") == "about" && m.str("pageTemplate") == "about.v1") {
		return false
	}
	status := m.str("status")
	switch verb {
	case "update":
		return status == "draft"
	case "withdraw":
		return status == "published" && m["isPublished"] == true
	case "publish":
		return status == "draft" || status == "unpublished"
	case "translate", "foreign":
		return status == "published" || status == "draft" || status == "unpublished"
	}
	return false
}
func agentCaption(m agentRow) string {
	title := agentFind(agentRows(m["translations"]), "locale", "zh-Hant").str("title")
	if title == "" {
		title = m.str("pageKey")
	}
	return fmt.Sprintf("%s · %s · 版本 %d", title, m.str("displayDate"), m.num("version"))
}
func (j *agentJob) cleanAsset(path, id string, banner bool) bool {
	if !agentID.MatchString(id) {
		return false
	}
	m := j.detail(path + "/assets/" + id)
	return m.str("id") == id && m.str("uploadStatus") == "completed" && m.str("scanStatus") == "clean" && (m.str("processingStatus") == "not_required" || !banner && m.str("processingStatus") == "ready")
}
func agentLocales(m agentRow) bool {
	rows := agentRows(m["translations"])
	for _, locale := range []string{"zh-Hant", "zh-Hans", "en", "ja", "ko"} {
		if agentFind(rows, "locale", locale) == nil {
			return false
		}
	}
	return len(rows) == 5
}

func (j *agentJob) content(t, verb string) agentPreview {
	v := j.values
	id, title, body := v["id"], v["title"], v["body"]
	base := "/admin/content/" + t
	if verb == "create" {
		if _, err := time.Parse(time.DateOnly, v["date"]); err != nil {
			return agentPreview{}
		}
		c := agentChange{Method: "POST", Path: base, Key: j.proposal.operation, Expected: agentRow{"status": "draft"},
			Body: agentRow{"kind": "general", "displayDate": v["date"], "detailLayout": "top", "featured": false, "homeEligible": true, "translations": []agentRow{{"locale": "zh-Hant", "title": title, "body": body}}}}
		return agentWrite(c, nil, "新增一般消息繁中草稿，不會發布。封面與其他語言請到最新消息補齊。", v["date"], title, body)
	}
	path := base + "/" + id
	m := j.detail(path)
	if m.str("id") != id || !agentContentOK(m, t, verb) {
		return agentPreview{}
	}
	rows := agentRows(m["translations"])
	source := agentFind(rows, "locale", "zh-Hant")
	if source == nil {
		return agentPreview{}
	}
	c := agentChange{Method: "POST", Path: path, Version: m.num("version"), Expected: agentRow{"id": id}}
	lines := []string{agentCaption(m), id}
	evidence := []any{m.pick("status isPublished publishedVersion bannerAssetId slug coverAssetId homeCoverAssetId")}
	switch verb {
	case "translate", "foreign":
		target := "zh-Hans"
		if verb == "foreign" {
			target = v["target"]
			if !slices.Contains([]string{"en", "ja", "ko"}, target) {
				return agentPreview{}
			}
		}
		if source.str("body") == "" || source.str("title") == "" || agentFind(rows, "locale", target) != nil {
			return agentPreview{}
		}
		c.Path += "/translation-previews/" + target
		c.Body = agentRow{"sourceLocale": "zh-Hant", "replaceExisting": false}
		c.Expected = agentRow{"sourceLocale": "zh-Hant", "targetLocale": target}
		lines = append(lines, source.str("body"), "圖片說明 "+source.str("imageAlt"), "送至網站翻譯服務，目標語言 "+target+"。可能產生費用，只預覽，不儲存。")
	case "update":
		if (title == "" || title == source.str("title")) && (body == "" || body == source.str("body")) {
			return agentPreview{}
		}
		translations := []agentRow{}
		for _, tr := range rows {
			if tr["bodyJson"] != nil || tr.str("translatedFromSourceHash") != "" {
				return agentPreview{}
			}
			out := tr.pick("locale title body imageAlt dateLabel")
			if tr.str("locale") == "zh-Hant" {
				if title != "" {
					out["title"] = title
					lines = append(lines, "新標題 "+title)
				}
				if body != "" {
					out["body"] = body
					lines = append(lines, "原內文 "+tr.str("body"), "新內文 "+body)
				}
			}
			translations = append(translations, out)
		}
		c.Method = "PUT"
		c.Body = m.pick("kind displayDate authorName detailLayout coverAssetId homeCoverAssetId featured homeEligible")
		c.Body["translations"] = translations
		c.Expected["status"] = "draft"
		lines = append(lines, "只儲存繁中草稿，請回最新消息檢查其他語言與摘要。")
	case "publish", "withdraw":
		publish := verb == "publish"
		if publish {
			c.Path += "/publish"
		} else {
			c.Path += "/unpublish"
		}
		if t == "pages" {
			module := "history"
			if m.str("pageKey") == "home" {
				module = "videos"
				if publish && !j.cleanAsset(path, m.str("bannerAssetId"), true) {
					return agentPreview{}
				}
			}
			if publish && !agentLocales(m) {
				return agentPreview{}
			}
			lines = append(lines, "將影響官網所有語言及以下關聯項目，請先在網站設定核對。")
			seen := map[string]bool{}
			total := int64(-1)
			for page := 1; page <= 20; page++ {
				children := agentRows(j.get("/admin/content/" + module + "?pageSize=100&page=" + strconv.Itoa(page)))
				count, ok := j.meta["total"].(json.Number)
				n, err := count.Int64()
				if total < 0 {
					total = n
				}
				if !ok || err != nil || n < 0 || n != total || j.meta.num("page") != int64(page) || children == nil {
					return agentPreview{}
				}
				for _, child := range children {
					key := child.str("id")
					if key == "" || seen[key] || child.num("version") == 0 || child.str("module") != module {
						return agentPreview{}
					}
					seen[key] = true
					if publish && child.str("status") != "unpublished" && child.str("status") != "pending_removal" && !agentLocales(child) {
						return agentPreview{}
					}
					evidence = append(evidence, child.pick("id version status isPublished publishedVersion"))
					lines = append(lines, agentCaption(child)+" · "+key+" · "+child.str("status"))
				}
				if int64(len(seen)) == total {
					break
				}
				if len(children) == 0 || int64(len(seen)) > total || page == 20 {
					return agentPreview{}
				}
			}
		} else if publish {
			if source.str("title") == "" || m.str("displayDate") == "" || !j.cleanAsset(path, m.str("coverAssetId"), false) {
				return agentPreview{}
			}
			if home := m.str("homeCoverAssetId"); home != "" && home != m.str("coverAssetId") && !j.cleanAsset(path, home, false) {
				return agentPreview{}
			}
			for _, tr := range rows {
				if tr.str("summaryStatus") != "ready" || tr.str("title") == "" || tr.str("body") == "" {
					return agentPreview{}
				}
				lines = append(lines, tr.str("locale")+" · "+tr.str("title")+"\n"+tr.str("body")+"\n摘要 · "+tr.str("summary"))
			}
			const notification = "哈利路亞家教會已發布最新內容，請至官網閱讀全文。"
			c.Body = agentRow{"statementNotification": agentRow{"requestId": j.proposal.operation, "channels": []string{"email", "web_push"}, "subject": source.str("title"), "body": notification}}
			lines = append(lines, "發布並通知電子報訂閱者與所有符合資格的推播使用者，寄出後無法收回。", "通知主旨 "+source.str("title"), notification)
		} else {
			lines = append(lines, "從官網移除消息，不會撤回已寄送的通知。")
		}
	default:
		return agentPreview{}
	}
	return agentWrite(c, evidence, lines...)
}
func agentEditionOK(issue, pdf agentRow, verb string) bool {
	series, locale := pdf.str("series"), pdf.str("locale")
	if !agentID.MatchString(pdf.str("pdfAssetId")) || !(series == "general" && (locale == "zh-Hant" || locale == "zh-Hans" || locale == "en") || series == "children" && (locale == "zh-Hant" || locale == "en")) {
		return false
	}
	if verb != "update" {
		return true
	}
	return !(series == "general" && locale == "zh-Hant" && (issue.num("issueNumber") == 0 || issue.num("issueNumber") >= 1739)) && issue.str("status") != "publishing" && issue.str("status") != "unpublishing" && (pdf.str("status") == "draft" || pdf.str("status") == "unpublished")
}
func (j *agentJob) bulletin(verb string) agentPreview {
	id, pdfID, _ := strings.Cut(j.values["pdf"], ":")
	if !agentID.MatchString(id) || !agentID.MatchString(pdfID) {
		return agentPreview{}
	}
	path := "/admin/bulletins/" + id
	issue := j.detail(path)
	pdf := agentFind(agentRows(issue["versions"]), "id", pdfID)
	if issue.str("id") != id || issue.num("version") == 0 || pdf.str("issueId") != id || pdf.num("version") == 0 || !agentEditionOK(issue, pdf, verb) {
		return agentPreview{}
	}
	asset := pdf.str("pdfAssetId")
	caption := issue.str("issueDate") + " · " + pdf.str("title") + " · " + pdf.str("series") + " · " + pdf.str("locale") + " · " + pdfID
	evidence := []any{issue.num("version"), issue.str("status"), pdf.pick("version pdfAssetId status")}
	if verb == "update" {
		title := j.values["title"]
		if title == pdf.str("title") {
			return agentPreview{}
		}
		c := agentChange{Method: "PUT", Path: path + "/versions/" + pdf.str("locale") + "?series=" + pdf.str("series"), Version: issue.num("version"), Body: agentRow{"title": title, "subtitle": pdf.str("subtitle")}, Expected: agentRow{"id": id}}
		return agentWrite(c, evidence, caption, "新標題 "+title, "保留副標題 "+pdf.str("subtitle")+"，不會發布。")
	}
	path += "/assets/" + asset
	m := j.detail(path)
	if m.str("id") != asset {
		return agentPreview{}
	}
	status := "掃描 " + m.str("scanStatus") + " · 處理 " + m.str("processingStatus") + " · 發布 " + pdf.str("status")
	if verb == "inspect" {
		return agentInfo(caption, status)
	}
	if m["retryable"] != true {
		return agentPreview{}
	}
	return agentWrite(agentChange{Method: "POST", Path: path + "/scan/retry", Expected: agentRow{"id": asset}}, append(evidence, m.str("uploadStatus")), caption, status, "重新掃描網站正式資產，可能接續自動發布流程。")
}
