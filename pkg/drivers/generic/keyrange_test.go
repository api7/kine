package generic

import (
	"testing"

	"github.com/k3s-io/kine/pkg/server"
)

func TestKeyRange(t *testing.T) {
	for _, c := range []struct {
		key        string
		prefix     bool
		start, end string
	}{
		{"/registry/pods/", false, "/registry/pods/", "/registry/pods/\x01"},
		{"/registry/pods/", true, "/registry/pods/", "/registry/pods0"},
		{"/registry/a_b", false, "/registry/a_b", "/registry/a_b\x01"},
		{"/registry/a_b/", true, "/registry/a_b/", "/registry/a_b0"},
		{"compact_rev_key", false, "compact_rev_key", "compact_rev_key\x01"},
		{"/registry/50%", false, "/registry/50%", "/registry/50%\x01"},
		{"/registry/%", false, "/registry/%", "/registry/%\x01"},
		{"/registry/^%/", true, "/registry/^%/", "/registry/^%0"},
	} {
		start, end := keyRange(server.KeyPattern(c.key, c.prefix))
		if start != c.start || end != c.end {
			t.Errorf("keyRange(KeyPattern(%q, %v)) = [%q, %q), want [%q, %q)", c.key, c.prefix, start, end, c.start, c.end)
		}
	}
}
