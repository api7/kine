package server

import "testing"

func TestKeyPatternRoundTrip(t *testing.T) {
	for _, key := range []string{"", "/registry/pods/", "/a_b", "/a%b", "/a[x]b", "/a^b", "/a^%", `/a\_b`, "/p/%", "^", "%"} {
		for _, prefix := range []bool{false, true} {
			pattern := KeyPattern(key, prefix)
			gotKey, gotPrefix := ParseKeyPattern(pattern)
			if gotKey != key || gotPrefix != prefix {
				t.Errorf("ParseKeyPattern(%q) = %q, %v, want %q, %v", pattern, gotKey, gotPrefix, key, prefix)
			}
		}
	}
}
