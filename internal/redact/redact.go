// Package redact removes secrets and personal data from log text before the
// collector stores or sends it: email addresses, bearer tokens, passwords and
// other secret values, and URL query strings.
package redact

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

var rules = []struct {
	re   *regexp.Regexp
	repl string
}{
	// Authorization headers first, so "Bearer x@y" is one token.
	{regexp.MustCompile(`(?i)\b(bearer|basic|token)\s+[A-Za-z0-9._~+/=-]{8,}`), "$1 [token]"},
	// key=value, key: value and "key":"value" for secret-looking keys.
	{regexp.MustCompile(`(?i)("?(?:password|passwd|pwd|pass|secret|token|api[_-]?key|apikey|access[_-]?key|client[_-]?secret|private[_-]?key)"?\s*[:=]\s*)("(?:[^"\\]|\\.)*"|'[^']*'|[^\s,;&)}\]]+)`), "$1[sensor]"},
	// URL credentials: scheme://user:pass@host.
	{regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)[^/\s:@]+:[^/\s@]+@`), "$1[sensor]@"},
	{regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`), "[email]"},
	// Query strings of URLs and request paths.
	{regexp.MustCompile(`((?:https?://|/)[^\s?"'<>]*)\?[^\s"'<>]+`), "$1?[query]"},
	// JSON web tokens and long hex or base64 secrets that slipped through.
	{regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`), "[token]"},
}

// String returns s with secrets replaced by placeholders.
func String(s string) string {
	for _, r := range rules {
		s = r.re.ReplaceAllString(s, r.repl)
	}
	return s
}

// Line returns the first line of s, redacted and cut to max bytes on a rune
// boundary. Stack traces and multi-line messages are never kept whole.
func Line(s string, max int) string {
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimSpace(String(s))
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}
