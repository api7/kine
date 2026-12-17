package pgsql

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/k3s-io/kine/pkg/drivers/generic"
	"github.com/k3s-io/kine/pkg/tls"
)

// openTestDatabase creates a database whose collation is not C, the
// PostgreSQL default on most installs, and returns its DSN in the form kine's
// endpoint passes to New. It needs KINE_TEST_POSTGRES_DSN, a postgres:// URL
// of a server whose user may create databases, e.g.
// postgres://postgres:postgres@127.0.0.1:5432/postgres?sslmode=disable
func openTestDatabase(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("KINE_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("KINE_TEST_POSTGRES_DSN is not set")
	}
	admin, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()

	name := fmt.Sprintf("kine_test_%d", time.Now().UnixNano())
	if _, err := admin.Exec(`CREATE DATABASE ` + name + ` TEMPLATE template0 LC_COLLATE 'en_US.utf8' LC_CTYPE 'en_US.utf8'`); err != nil {
		t.Skipf("server cannot create an en_US.utf8 database: %v", err)
	}
	t.Cleanup(func() {
		admin, err := sql.Open("pgx", dsn)
		if err != nil {
			return
		}
		defer admin.Close()
		_, _ = admin.Exec(`DROP DATABASE ` + name + ` WITH (FORCE)`)
	})

	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return strings.TrimPrefix(u.String(), "postgres://")
}

func TestKeyWithLikeWildcardIsMatchedLiterally(t *testing.T) {
	ctx := context.Background()
	backend, err := New(ctx, openTestDatabase(t), tls.Config{}, generic.ConnectionPoolConfig{}, nil, time.Second)
	if err != nil {
		t.Fatal(err)
	}

	for _, key := range []string{"/registry/axb", "/registry/a_b", "/registry/a_b/c", "/registry/a%b/c"} {
		if _, err := backend.Create(ctx, key, []byte(key), 0); err != nil {
			t.Fatalf("create %s: %v", key, err)
		}
	}

	_, kv, err := backend.Get(ctx, "/registry/a_b", "", 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if kv == nil || kv.Key != "/registry/a_b" {
		t.Fatalf("get /registry/a_b returned %+v", kv)
	}

	for prefix, want := range map[string]string{"/registry/a_b/": "/registry/a_b/c", "/registry/a%b/": "/registry/a%b/c"} {
		_, kvs, err := backend.List(ctx, prefix, "", 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(kvs) != 1 || kvs[0].Key != want {
			t.Fatalf("list %s returned %d keys, want only %s", prefix, len(kvs), want)
		}
	}
}

// The driver prepares its statements, so after a few executions PostgreSQL may
// run them with a generic plan, which cannot derive index bounds from a LIKE
// bind parameter. The key filter must be served by an index either way.
func TestKeyQueriesUseNameIndex(t *testing.T) {
	ctx := context.Background()
	dsn := openTestDatabase(t)
	if _, err := New(ctx, dsn, tls.Config{}, generic.ConnectionPoolConfig{}, nil, time.Second); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("pgx", "postgres://"+dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`
		INSERT INTO kine(name, created, deleted, create_revision, prev_revision, lease, value, old_value)
		SELECT '/registry/consumers/consumer_' || g, 1, 0, 0, 0, 0, 'v', NULL FROM generate_series(1, 50000) g;
		ANALYZE kine`); err != nil {
		t.Fatal(err)
	}

	dialect, err := generic.OpenWithDB(db, generic.ConnectionPoolConfig{}, "$", true, nil, "pgx")
	if err != nil {
		t.Fatal(err)
	}
	statements := map[string]string{
		"GetCurrentSQL":        dialect.GetCurrentSQL + " LIMIT 1",
		"ListRevisionStartSQL": dialect.ListRevisionStartSQL,
		"GetRevisionAfterSQL":  dialect.GetRevisionAfterSQL,
		"CountSQL":             dialect.CountSQL,
		"AfterSQL":             dialect.AfterSQL,
	}
	args := map[string]string{
		"GetCurrentSQL":        `'/registry/consumers/consumer_42', E'/registry/consumers/consumer_42\x01', false`,
		"ListRevisionStartSQL": `'/registry/consumers/consumer_42/', '/registry/consumers/consumer_420', 100000, false`,
		"GetRevisionAfterSQL":  `'/registry/consumers/consumer_42/', '/registry/consumers/consumer_420', 100000, '/registry/consumers/consumer_42/a', 100000, false`,
		"CountSQL":             `'/registry/consumers/consumer_42/', '/registry/consumers/consumer_420', false`,
		"AfterSQL":             `'/registry/consumers/consumer_42/', '/registry/consumers/consumer_420', 0`,
	}

	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
		if _, err := conn.ExecContext(ctx, "SET plan_cache_mode = "+mode); err != nil {
			t.Fatal(err)
		}
		for name, stmt := range statements {
			if _, err := conn.ExecContext(ctx, "PREPARE stmt AS "+stmt); err != nil {
				t.Fatalf("prepare %s: %v", name, err)
			}
			var plan string
			err := conn.QueryRowContext(ctx, "EXPLAIN (FORMAT JSON) EXECUTE stmt("+args[name]+")").Scan(&plan)
			if _, derr := conn.ExecContext(ctx, "DEALLOCATE stmt"); derr != nil {
				t.Fatal(derr)
			}
			if err != nil {
				t.Fatalf("explain %s: %v", name, err)
			}
			if scans := fullScansForKeyFilter(t, plan); len(scans) > 0 {
				t.Errorf("%s under %s filters names by a full scan (%s):\n%s", name, mode, strings.Join(scans, ", "), plan)
			}
		}
	}
}

// fullScansForKeyFilter returns the scans that evaluate the name filter without
// an index condition bounding them, i.e. that read the whole table or index.
func fullScansForKeyFilter(t *testing.T, plan string) []string {
	var root []struct {
		Plan planNode `json:"Plan"`
	}
	if err := json.Unmarshal([]byte(plan), &root); err != nil {
		t.Fatal(err)
	}
	var scans []string
	var walk func(n planNode)
	walk = func(n planNode) {
		if strings.Contains(n.Filter, "name") && n.IndexCond == "" {
			scans = append(scans, n.NodeType+" "+n.IndexName)
		}
		for _, c := range n.Plans {
			walk(c)
		}
	}
	walk(root[0].Plan)
	return scans
}

type planNode struct {
	NodeType  string     `json:"Node Type"`
	IndexName string     `json:"Index Name"`
	IndexCond string     `json:"Index Cond"`
	Filter    string     `json:"Filter"`
	Plans     []planNode `json:"Plans"`
}
