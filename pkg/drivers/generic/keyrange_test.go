package generic

import "testing"

func TestKeyRange(t *testing.T) {
	for pattern, want := range map[string][2]string{
		"/registry/pods/":  {"/registry/pods/", "/registry/pods/\x01"},
		"/registry/pods/%": {"/registry/pods/", "/registry/pods0"},
		"/registry/a_b":    {"/registry/a_b", "/registry/a_b\x01"},
		"/registry/a_b/%":  {"/registry/a_b/", "/registry/a_b0"},
		"compact_rev_key":  {"compact_rev_key", "compact_rev_key\x01"},
		"/registry/50%":    {"/registry/50%", "/registry/50%\x01"},
	} {
		start, end := keyRange(pattern)
		if start != want[0] || end != want[1] {
			t.Errorf("keyRange(%q) = [%q, %q), want [%q, %q)", pattern, start, end, want[0], want[1])
		}
	}
}
