// Package designrules holds the deterministic design-confirmation matcher.
// Confirmation is a simple case-insensitive exact match against the project's
// configured confirm_commands after removing @mentions from the comment.
package designrules

import (
	"regexp"
	"strings"
)

var mentionRe = regexp.MustCompile(`@[A-Za-z0-9_.-]+`)

// DefaultCommands returns the built-in confirmation commands used when a
// project's workflow.design.confirm_commands is empty.
func DefaultCommands() []string {
	return []string{
		"design-approved",
		"approved",
		"lgtm",
		"确定，进入开发",
		"确定，进入研发",
		"确认，进入开发",
		"确认，进入研发",
		"已确定，进入开发",
		"已确定，进入研发",
		"可以开始开发",
		"可以开始实现",
		"进入开发",
		"进入研发",
	}
}

// Rules is kept as a read-only API compatibility view of the built-in rules.
type Rules struct {
	StrongPhrases    []string
	PolitePhrases    []string
	NormalizePhrases []string
	RejectPhrases    []string
	MaxRunes         int
}

// DefaultRules returns the default confirm commands for API compatibility.
func DefaultRules() Rules {
	return Rules{StrongPhrases: DefaultCommands()}
}

// Normalize strips @mentions, zero-width characters and leading/trailing or
// repeated Unicode whitespace (including full-width spaces/newlines), then
// lowercases for comparison.
func Normalize(body string) string {
	s := strings.Map(func(r rune) rune {
		switch r {
		case '\u200b', '\u200c', '\u200d', '\ufeff':
			return -1
		}
		return r
	}, body)
	s = mentionRe.ReplaceAllString(strings.TrimSpace(s), " ")
	s = strings.Join(strings.Fields(s), " ")
	return strings.ToLower(s)
}

// IsConfirmation reports whether body exactly matches (case-insensitive) one
// of commands after removing @mentions. No fuzzy token or negation parsing is
// performed.
func IsConfirmation(body string, commands []string) bool {
	actual := Normalize(body)
	if actual == "" {
		return false
	}
	if len(commands) == 0 {
		commands = DefaultCommands()
	}
	for _, command := range commands {
		want := Normalize(command)
		if want != "" && actual == want {
			return true
		}
	}
	return false
}
