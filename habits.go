package main

import (
	"regexp"
	"slices"
	"strings"
)

type habits struct {
	Language habit `json:"language"`
	Length   habit `json:"length"`
	Format   habit `json:"format"`
}

type habit struct {
	Value   string `json:"value"`
	Pending string `json:"pending"`
}

func (h habit) valid(options ...string) bool {
	return (h.Value == "" || slices.Contains(options, h.Value)) &&
		(h.Pending == "" || h.Pending != h.Value && slices.Contains(options, h.Pending))
}

func (h habits) valid() bool {
	return h.Language.valid("繁體中文", "簡體中文", "英文", "日文") &&
		h.Length.valid("精簡", "詳細") && h.Format.valid("條列", "表格", "段落")
}

// A missing or different observation breaks the streak, never the learned value.
func (h *habit) see(value string) {
	switch value {
	case "", h.Value:
		h.Pending = ""
	case h.Pending:
		h.Value, h.Pending = value, ""
	default:
		h.Pending = value
	}
}

// The caller supplies only the current user's new turn, after opt-in.
func (h *habits) observe(text string) {
	p := requestedHabits(text)
	h.Language.see(p.Language.Value)
	h.Length.see(p.Length.Value)
	h.Format.see(p.Format.Value)
}

var (
	habitParts = regexp.MustCompile(` *([、，,]|並且|並|和| and ) *`)
	habitStart = regexp.MustCompile(`^(?:(?:please )?(?:reply in|answer in|respond in|use|i prefer) |` +
		`(?:我偏好|我喜歡|我希望你?|可以|請你?|请)?(?:之後|以後|往後|今後|平常|預設)?(?:都|一律)?` +
		`(?:請|请)?(?:回答|回覆|回應)?(?:請|请)?(?:改用|使用|採用|用|以)?) *`)
	habitEnd = regexp.MustCompile(` *(?:的|地)?(?:方式|形式|格式)?` +
		`(?:(?:回答|回覆|回應|回复|說明|呈現|整理|比較|摘要)(?:我|一下)?` +
		`(?:(?:這|那|以上|以下|今天的|本週的|這週的)?(?:[一二兩三四五六七八九十1-9](?:個|份|種|項)?|份|個|些)?` +
		`(?:週報|會議紀錄|紀錄|重點|文件|內容|資料|問題|方案|選項|差異)?)?)?(?:嗎)?[。！!？?.]?$`)
)

// Match the whole request, not keywords in a task, quote, or document.
// Return only literal labels, never a substring backed by the original turn.
func requestedHabits(text string) habits {
	if len(text) > 256 || strings.ContainsAny(text, "\r\n") {
		return habits{}
	}
	parts := habitParts.Split(strings.ToLower(strings.TrimSpace(text)), 4)
	if len(parts) > 3 {
		return habits{}
	}
	var out habits
	direct := false
	for _, part := range parts {
		term := habitStart.ReplaceAllString(part, "")
		direct = direct || term != part
		term = habitEnd.ReplaceAllString(term, "")
		var target *habit
		var label string
		switch term {
		case "繁中", "繁體", "繁體中文", "正體中文", "台灣繁體中文", "traditional chinese":
			target, label = &out.Language, "繁體中文"
		case "簡中", "簡體", "簡體中文", "简体中文", "simplified chinese":
			target, label = &out.Language, "簡體中文"
		case "英文", "英語", "english":
			target, label = &out.Language, "英文"
		case "日文", "日語", "japanese":
			target, label = &out.Language, "日文"
		case "簡短", "精簡", "簡潔", "簡短一點", "精簡一點", "短一點", "short answers", "brief answers":
			target, label = &out.Length, "精簡"
		case "詳細", "詳細一點", "詳盡", "detailed answers":
			target, label = &out.Length, "詳細"
		case "條列", "條列式", "列點", "列點式", "bullet points":
			target, label = &out.Format, "條列"
		case "表格", "tables", "a table":
			target, label = &out.Format, "表格"
		case "段落", "段落式", "paragraphs":
			target, label = &out.Format, "段落"
		default:
			return habits{}
		}
		if target.Value != "" {
			return habits{}
		}
		target.Value = label
	}
	if !direct {
		return habits{}
	}
	return out
}
