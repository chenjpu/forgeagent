package gitea

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// ContainsMention reports whether text mentions name (e.g. "@agent") as a
// standalone token. Case-insensitive. "@agent" must not match "@agents" or
// "user@agent".
func ContainsMention(text, name string) bool {
	if name == "" {
		return false
	}
	return containsBoundedToken(strings.ToLower(text), strings.ToLower(name), func(r rune) bool {
		return !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '@')
	}, func(r rune) bool {
		return !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-')
	})
}

// MentionsBot reports whether text explicitly @mentions the bot account or a
// configured mention name.
func MentionsBot(text, botUsername string, mentionNames []string) bool {
	names := append([]string(nil), mentionNames...)
	if bot := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(botUsername)), "@"); bot != "" {
		names = append(names, "@"+bot)
	}
	for _, name := range names {
		if ContainsMention(text, name) {
			return true
		}
	}
	return false
}

func containsBoundedToken(text, token string, leftOK, rightOK func(rune) bool) bool {
	if token == "" {
		return false
	}
	offset := 0
	for {
		idx := strings.Index(text[offset:], token)
		if idx < 0 {
			return false
		}
		start := offset + idx
		end := start + len(token)
		left := true
		if start > 0 {
			r, _ := utf8.DecodeLastRuneInString(text[:start])
			left = leftOK(r)
		}
		right := true
		if end < len(text) {
			r, _ := utf8.DecodeRuneInString(text[end:])
			right = rightOK(r)
		}
		if left && right {
			return true
		}
		offset = start + 1
		if offset >= len(text) {
			return false
		}
	}
}
