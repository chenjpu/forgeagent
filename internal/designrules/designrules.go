// Package designrules holds the deterministic design-confirmation matcher and
// exports its built-in rule set for read-only UI documentation.
package designrules

import (
	"regexp"
	"sort"
	"strings"
)

const MaxRunes = 80

var mentionRe = regexp.MustCompile(`@[A-Za-z0-9_.-]+`)
var sepRe = regexp.MustCompile(`[\s,，。.!！、;；:：~～·\-—/\\]+`)

var strongTokens = []string{
	"确认", "确定", "同意", "批准", "设计通过",
	"进入研发", "进入开发", "进入实现", "开始研发", "开始开发", "开始实现",
	"启动研发", "启动实现", "可以开始", "可以进入研发", "可以进入开发",
	"按此设计", "照此设计", "按此实现", "照此实现", "按设计实现",
	"lgtm", "approved", "approve", "confirm", "confirmed", "proceed", "ok", "okay", "yes", "shipit",
}

var politeTokens = []string{
	"好的", "好", "嗯", "请", "谢谢", "感谢", "辛苦", "辛苦了", "thx", "thanks", "thankyou",
}

var rejectSubstrings = []string{
	"不确认", "不确定", "未确认", "还没", "尚未", "暂不", "先不", "先别", "别开始", "不要", "不能",
	"不进入", "不研发", "不开发", "不实现", "不同意", "不批准", "不通过", "待定", "待确认",
	"请确认", "确认一下", "确定一下", "确认下", "确定下", "再确认", "再想想", "再讨论", "再看",
	"评审意见", "意见", "建议", "问题", "疑问", "但是", "但", "不过", "可是", "然而", "讨论",
	"修改", "调整", "补充", "重做", "重新", "改一下", "改成", "换成", "需要改", "请改", "还得改", "要改",
	"not approved", "not confirmed", "disapprove", "needs changes", "request changes",
	"do not", "don't", "not yet", "hold on", "wait", "however", "but", "change", "revise",
	"rework", "feedback", "comment", "issue", "problem", "suggest", "review",
}

type phrasePair struct{ old, new string }

var normalizePairs = []phrasePair{
	{"design-approved", "approved"},
	{"design approved", "approved"},
	{"design confirmed", "confirmed"},
	{"已确定", "确定"},
	{"已确认", "确认"},
	{"已同意", "同意"},
	{"已批准", "批准"},
	{"没有问题", "确认"},
	{"没问题", "确认"},
	{"无异议", "确认"},
	{"没有意见", "确认"},
	{"无意见", "确认"},
	{"不需要修改", " "},
	{"无需修改", " "},
	{"不用修改", " "},
	{"不需修改", " "},
	{"不做修改", " "},
	{"no change needed", " "},
	{"no changes", " "},
	{"looks good", "lgtm"},
	{"go ahead", "proceed"},
	{"ship it", "shipit"},
	{"start implementation", "开始实现"},
	{"start development", "开始研发"},
	{"enter development", "进入研发"},
}

// Rules is the exported read-only view of built-in deterministic confirmation
// rules shown in the project console.
type Rules struct {
	StrongPhrases    []string
	PolitePhrases    []string
	NormalizePhrases []string
	RejectPhrases    []string
	MaxRunes         int
}

// DefaultRules returns a defensive copy of the built-in rule set.
func DefaultRules() Rules {
	out := Rules{
		StrongPhrases: append([]string(nil), strongTokens...),
		PolitePhrases: append([]string(nil), politeTokens...),
		RejectPhrases: append([]string(nil), rejectSubstrings...),
		MaxRunes:      MaxRunes,
	}
	for _, pair := range normalizePairs {
		out.NormalizePhrases = append(out.NormalizePhrases, pair.old)
	}
	return out
}

// IsConfirmation detects an explicit human approval of the current design in
// a review-phase comment. The caller strips transport hidden markers first.
func IsConfirmation(body string) bool {
	s := strings.ToLower(strings.TrimSpace(body))
	if s == "" {
		return false
	}
	if strings.ContainsAny(s, "?？`\"“”") || strings.Contains(s, "吗") {
		return false
	}
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), ">") || strings.Contains(line, "```") {
			return false
		}
	}
	s = mentionRe.ReplaceAllString(s, " ")
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return false
	}
	if len([]rune(s)) > MaxRunes {
		return false
	}
	for _, pair := range normalizePairs {
		s = strings.ReplaceAll(s, pair.old, pair.new)
	}
	for _, bad := range rejectSubstrings {
		if strings.Contains(s, bad) {
			return false
		}
	}
	compact := sepRe.ReplaceAllString(s, "")
	if compact == "" {
		return false
	}
	strong := map[string]bool{}
	for _, tok := range strongTokens {
		strong[tok] = true
	}
	allowed := map[string]bool{}
	for _, tok := range strongTokens {
		allowed[tok] = true
	}
	for _, tok := range politeTokens {
		allowed[tok] = true
	}
	tokens := make([]string, 0, len(allowed))
	for tok := range allowed {
		tokens = append(tokens, tok)
	}
	sort.Slice(tokens, func(i, j int) bool {
		if len(tokens[i]) != len(tokens[j]) {
			return len(tokens[i]) > len(tokens[j])
		}
		return tokens[i] < tokens[j]
	})
	hasStrong := false
	for len(compact) > 0 {
		matched := ""
		for _, tok := range tokens {
			if strings.HasPrefix(compact, tok) {
				matched = tok
				break
			}
		}
		if matched == "" {
			return false
		}
		if strong[matched] {
			hasStrong = true
		}
		compact = compact[len(matched):]
	}
	return hasStrong
}
