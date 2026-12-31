// Package designrules holds the deterministic design command matchers.
// Design starts and confirmations are simple case-insensitive exact matches
// against the project's configured commands after removing @mentions from the
// comment.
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
		"lgtm",
		"确定，进入开发",
		"确定，进入研发",
		"已确定，进入开发",
	}
}

// DefaultStartCommands returns the built-in design-start commands used when a
// project's workflow.design.start_commands is empty. Ordinary @bot mentions do
// not start design; an explicit exact command is required.
func DefaultStartCommands() []string {
	return []string{
		"start-design",
		"design-start",
		"/design",
		"进入设计",
		"开始设计",
		"启动设计",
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
	return matchesCommand(body, commands, DefaultCommands())
}

// IsStartCommand reports whether body exactly matches (case-insensitive) one
// of the configured design-start commands after removing @mentions. No fuzzy
// token or negation parsing is performed.
func IsStartCommand(body string, commands []string) bool {
	return matchesCommand(body, commands, DefaultStartCommands())
}

func matchesCommand(body string, commands, defaults []string) bool {
	actual := Normalize(body)
	if actual == "" {
		return false
	}
	if len(commands) == 0 {
		commands = defaults
	}
	for _, command := range commands {
		want := Normalize(command)
		if want != "" && actual == want {
			return true
		}
	}
	return false
}
