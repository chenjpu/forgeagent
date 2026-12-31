package worker

import (
	"fmt"
	"strings"
)

// designContentContractInstruction is a built-in mandatory instruction so
// custom project prompts cannot accidentally drop implementable design content
// or hard approval/label constraints.
func designContentContractInstruction() string {
	return `Design content and implementation contract (mandatory):
- Output a complete, implementable design comment, not only a short answer or patch description.
- Include clear sections for: goals/scope/non-goals; repository evidence and constraints; proposed flows/state/invariants; interfaces/API/proto/data/migrations/config/frontend impact; permissions/isolation/error handling/rollback/compatibility; test plan and acceptance criteria; implementation mapping (affected modules/files/tests/rollout/deploy impact) where applicable; open questions.
- Do not claim implementation is complete; never approve, assign, claim, add/remove labels, or start implementation.`
}

// designRevisionTraceabilityInstruction enforces a per-round revision summary
// with source comment/round references for r2+ design revisions.
func designRevisionTraceabilityInstruction(round int, previousDesignCommentID int64) string {
	if round <= 1 {
		return ""
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, `Design revision traceability (mandatory for r%d):
- Start the returned design Markdown with this exact heading:
## 本版修订摘要（r%d）
- Add a Markdown table with header: | 来源 | 问题/需求 | 处理结果 | 对应变更 |
- For every explicit @bot review comment or requirement addressed in this round, include one row: source as 评论 #<id> @<author> (or previous-round item), concise summary, result exactly one of 已采纳 / 部分采纳 / 暂不采纳（原因） / 待确认, and the updated design section/item.
- Carry forward unresolved items from previous round and mark resolved items clearly.
`, round, round)
	if previousDesignCommentID > 0 {
		fmt.Fprintf(&sb, "- Add a line: 上一版设计：r%d（评论 #%d）\n", round-1, previousDesignCommentID)
	} else {
		fmt.Fprintf(&sb, "- Add a line: 上一版设计：r%d\n", round-1)
	}
	sb.WriteString(`- Keep the full updated design as the canonical body after the summary; preserve valid existing content, do not dump old diffs, and include ignored/deferred context only when relevant to the current request.
- Use the same language as the latest human comment for table content, but keep the required heading text exactly.`)
	return sb.String()
}

// prReviewResponseTraceabilityInstruction enforces a per-turn PR review
// response summary with source feedback IDs and code/verification mapping.
func prReviewResponseTraceabilityInstruction() string {
	return `PR review response traceability (mandatory):
- Start the reply with this exact heading:
## 本轮评审处理摘要
- Add a Markdown table with header: | 来源 | 评审意见 | 处理结果 | 代码/验证 |
- Include one row for every triggering feedback in this turn: explicit @bot comment as 评论 #<id> @<author>, designated reviewer REQUEST_CHANGES review as 评审 #<id> @<author>, and its inline comments or explicitly addressed inline comments as 行内 #<id> @<author> path:line. Do not list unrelated deferred/context feedback unless the current explicit request involves it.
- Result must be exactly one of 已修复 / 部分修复 / 暂不采纳（原因） / 待确认.
- For fixes, list affected file/module and verification result/tests; include commit/branch only when actually published; do not require line numbers.
- If no code changed (question/negation/semantic merge hint/not accepted), still include the trigger source row and state 未改代码 or 暂不采纳 with reason.
- Never put review/comment IDs in source code, code comments, or string literals; citation belongs only in the reply comment, commit message or PR metadata when useful.
- Keep the rest concise and in the same language as the latest human comment, but keep the required heading text exactly.`
}
