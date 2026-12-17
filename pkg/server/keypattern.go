package server

import "strings"

// LikeEscape escapes the characters of a key that a LIKE pattern would not
// match literally: the wildcards _ and %, SQL Server's [ character classes,
// and the escape character ^ itself. Dialects match key patterns with
// LIKE ... ESCAPE '^', so ^ is used instead of a backslash, whose meaning in
// an ESCAPE clause depends on MySQL's NO_BACKSLASH_ESCAPES mode.
var LikeEscape = strings.NewReplacer("^", "^^", "_", "^_", "%", "^%", "[", "^[").Replace

// KeyPattern returns the pattern a Dialect receives for key: the escaped key,
// followed by an unescaped % when key is a prefix.
func KeyPattern(key string, prefix bool) string {
	if prefix {
		return LikeEscape(key) + "%"
	}
	return LikeEscape(key)
}

// ParseKeyPattern reverses KeyPattern.
func ParseKeyPattern(pattern string) (key string, prefix bool) {
	var b strings.Builder
	for i := 0; i < len(pattern); i++ {
		switch {
		case pattern[i] == '^' && i+1 < len(pattern):
			i++
		case pattern[i] == '%' && i == len(pattern)-1:
			return b.String(), true
		}
		b.WriteByte(pattern[i])
	}
	return b.String(), false
}
