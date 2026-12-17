// Package drivertest holds backend checks that every SQL driver must pass
// against a real database.
package drivertest

import (
	"context"
	"testing"

	"github.com/k3s-io/kine/pkg/server"
)

// KeysMatchLiterally checks that LIKE wildcards and escape characters in a key
// match only themselves, and that an exact key ending in "/%" is not read as a
// prefix. open must return a new backend on the same, initially empty,
// database each time it is called.
func KeysMatchLiterally(t *testing.T, open func() server.Backend) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Startup deletes every row that its compact_rev_key lookup returns
	// except the newest one.
	if err := open().Start(ctx); err != nil {
		t.Fatal(err)
	}
	backend := open()
	if _, err := backend.Create(ctx, "compact-rev-key", []byte("v"), 0); err != nil {
		t.Fatal(err)
	}
	if err := open().Start(ctx); err != nil {
		t.Fatal(err)
	}
	if _, kv, err := backend.Get(ctx, "compact-rev-key", "", 1, 0); err != nil || kv == nil {
		t.Fatalf("compact-rev-key is gone after a restart: %+v, %v", kv, err)
	}

	// Each pair is a stored key and a key that a non-literal match of the
	// other would select: _ and % as LIKE wildcards, [x] as a SQL Server
	// character class, \ as the default LIKE escape of MySQL and PostgreSQL,
	// ^ as kine's escape, and /% as sqllog's prefix marker.
	pairs := [][2]string{
		{"/registry/axb", "/registry/a_b"},
		{"/registry/a-b", "/registry/a%b"},
		{"/registry/x", "/registry/[x]"},
		{"/registry/a_c", `/registry/a\_c`},
		{"/registry/a^c", "/registry/a^^c"},
		{"/registry/p/x", "/registry/p/%"},
	}
	for _, pair := range pairs {
		existing, key := pair[0], pair[1]

		rev, err := backend.Create(ctx, existing, []byte(existing), 0)
		if err != nil {
			t.Fatalf("create %s: %v", existing, err)
		}
		if _, kv, err := backend.Get(ctx, key, "", 1, 0); err != nil || kv != nil {
			t.Fatalf("get %s with only %s present returned %+v, %v", key, existing, kv, err)
		}

		created, err := backend.Create(ctx, key, []byte(key), 0)
		if err != nil {
			t.Fatalf("create %s with %s present: %v", key, existing, err)
		}
		_, kv, err := backend.Get(ctx, key, "", 1, 0)
		if err != nil || kv == nil || kv.Key != key {
			t.Fatalf("get %s returned %+v, %v", key, kv, err)
		}

		updated, kv, ok, err := backend.Update(ctx, key, []byte("updated"), created, 0)
		if err != nil || !ok || kv.Key != key || kv.CreateRevision != created {
			t.Fatalf("update %s at %d returned %+v, %v, %v", key, created, kv, ok, err)
		}

		if _, kv, ok, err := backend.Delete(ctx, key, updated); err != nil || !ok || kv.Key != key {
			t.Fatalf("delete %s returned %+v, %v, %v", key, kv, ok, err)
		}
		_, kv, err = backend.Get(ctx, existing, "", 1, 0)
		if err != nil || kv == nil || kv.ModRevision != rev || string(kv.Value) != existing {
			t.Fatalf("%s changed after create, update and delete of %s: %+v, %v", existing, key, kv, err)
		}
	}

	for _, key := range []string{"/registry/a_b/c", "/registry/axb/c", "/registry/a%b/c", "/registry/a-b/c"} {
		if _, err := backend.Create(ctx, key, []byte(key), 0); err != nil {
			t.Fatalf("create %s: %v", key, err)
		}
	}
	for prefix, want := range map[string]string{"/registry/a_b/": "/registry/a_b/c", "/registry/a%b/": "/registry/a%b/c"} {
		_, kvs, err := backend.List(ctx, prefix, "", 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(kvs) != 1 || kvs[0].Key != want {
			t.Fatalf("list %s returned %d keys, want only %s", prefix, len(kvs), want)
		}
		if _, n, err := backend.Count(ctx, prefix); err != nil || n != 1 {
			t.Fatalf("count %s returned %d, %v, want 1", prefix, n, err)
		}
	}
}
