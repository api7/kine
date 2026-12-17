package pgsql

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/k3s-io/kine/pkg/drivers/drivertest"
	"github.com/k3s-io/kine/pkg/drivers/generic"
	"github.com/k3s-io/kine/pkg/server"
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

func TestKeysMatchLiterally(t *testing.T) {
	dsn := openTestDatabase(t)
	drivertest.KeysMatchLiterally(t, func() server.Backend {
		backend, err := New(context.Background(), dsn, tls.Config{}, generic.ConnectionPoolConfig{}, nil, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		return backend
	})
}

// The driver prepares its statements, so after a few executions PostgreSQL may
// run them with a generic plan, which cannot derive index bounds from a LIKE
// bind parameter. The key filter must be served by an index under a custom
// plan, under the plan auto mode settles on, and, for the statements that do
// not also bound id, under a forced generic plan.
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
	// idBounded are the statements that also bound id, from above or below.
	// Under a forced generic plan PostgreSQL 18 serves them from kine_pkey
	// over that id range and filters the name range. Plain auto mode, which
	// is what the driver runs, must still use a name index for them.
	idBounded := map[string]bool{"ListRevisionStartSQL": true, "GetRevisionAfterSQL": true, "AfterSQL": true}
	for _, mode := range []string{"force_custom_plan", "force_generic_plan", "auto"} {
		if _, err := conn.ExecContext(ctx, "SET plan_cache_mode = "+mode); err != nil {
			t.Fatal(err)
		}
		for name, stmt := range statements {
			if _, err := conn.ExecContext(ctx, "PREPARE stmt AS "+stmt); err != nil {
				t.Fatalf("prepare %s: %v", name, err)
			}
			if mode == "auto" {
				// PostgreSQL considers a generic plan from the sixth execution.
				for i := 0; i < 10; i++ {
					if _, err := conn.ExecContext(ctx, "EXECUTE stmt("+args[name]+")"); err != nil {
						t.Fatalf("execute %s: %v", name, err)
					}
				}
			}
			var plan string
			err := conn.QueryRowContext(ctx, "EXPLAIN (FORMAT JSON) EXECUTE stmt("+args[name]+")").Scan(&plan)
			if _, derr := conn.ExecContext(ctx, "DEALLOCATE stmt"); derr != nil {
				t.Fatal(derr)
			}
			if err != nil {
				t.Fatalf("explain %s: %v", name, err)
			}
			// The startKey continuation's generic plan may scan kine_pkey from
			// its lower id bound in any mode.
			idBound := name == "GetRevisionAfterSQL" || mode == "force_generic_plan" && idBounded[name]
			if problem := nameRangeProblem(t, plan, idBound); problem != "" {
				t.Errorf("%s under %s: %s:\n%s", name, mode, problem, plan)
			}
		}
	}
}

func TestNameRangeProblem(t *testing.T) {
	plan := func(node string) string { return `[{"Plan": ` + node + `}]` }
	for _, c := range []struct {
		name, plan string
		idBound    bool
		ok         bool
	}{
		{"name bounds in index condition", plan(`{"Node Type": "Index Only Scan", "Index Cond": "((name >= $1) AND (name < $2))"}`), false, true},
		{"bitmap child bounds name", plan(`{"Node Type": "Bitmap Heap Scan", "Recheck Cond": "((name >= $1) AND (name < $2))", "Plans": [{"Node Type": "Bitmap Index Scan", "Index Cond": "((name >= $1) AND (name < $2))"}]}`), false, true},
		{"upper name bound as residual filter", plan(`{"Node Type": "Index Only Scan", "Index Cond": "(name >= $1)", "Filter": "(name < $2)"}`), false, false},
		{"id-only index condition", plan(`{"Node Type": "Index Scan", "Index Cond": "(id > $3)", "Filter": "(((name)::text >= $1) AND ((name)::text < $2))"}`), false, false},
		{"id upper bound accepted when allowed", plan(`{"Node Type": "Index Scan", "Index Cond": "(id <= $3)", "Filter": "(((name)::text >= $1) AND ((name)::text < $2))"}`), true, true},
		{"id range accepted when allowed", plan(`{"Node Type": "Index Scan", "Index Cond": "((id <= $3) AND (id > $5))", "Filter": "(((name)::text >= $1) AND ((name)::text < $2))"}`), true, true},
		{"sequential scan", plan(`{"Node Type": "Seq Scan", "Filter": "(((name)::text >= $1) AND ((name)::text < $2))"}`), true, false},
	} {
		if got := nameRangeProblem(t, c.plan, c.idBound); (got == "") != c.ok {
			t.Errorf("%s: problem %q, want ok=%v", c.name, got, c.ok)
		}
	}
}

var (
	nameLowerBound = regexp.MustCompile(`name\)?(::text)? >= `)
	nameUpperBound = regexp.MustCompile(`name\)?(::text)? < `)
	idCond         = regexp.MustCompile(`\bid (<=|>) `)
)

// nameRangeProblem reports why the plan does not evaluate both bounds of the
// name range as index bounds: a scan applies either as a residual filter, or no
// index condition carries both. With idBound, a residual name filter is
// accepted on a scan whose index condition bounds id.
func nameRangeProblem(t *testing.T, plan string, idBound bool) string {
	var root []struct {
		Plan planNode `json:"Plan"`
	}
	if err := json.Unmarshal([]byte(plan), &root); err != nil {
		t.Fatal(err)
	}
	var bounded bool
	var problem string
	var walk func(n planNode)
	walk = func(n planNode) {
		if nameLowerBound.MatchString(n.IndexCond) && nameUpperBound.MatchString(n.IndexCond) {
			bounded = true
		}
		if nameLowerBound.MatchString(n.Filter) || nameUpperBound.MatchString(n.Filter) {
			if idBound && idCond.MatchString(n.IndexCond) {
				bounded = true
			} else if problem == "" {
				problem = fmt.Sprintf("%s %s applies the name range as a filter", n.NodeType, n.IndexName)
			}
		}
		for _, c := range n.Plans {
			walk(c)
		}
	}
	walk(root[0].Plan)
	if problem == "" && !bounded {
		problem = "no index condition bounds the name range"
	}
	return problem
}

type planNode struct {
	NodeType  string     `json:"Node Type"`
	IndexName string     `json:"Index Name"`
	IndexCond string     `json:"Index Cond"`
	Filter    string     `json:"Filter"`
	Plans     []planNode `json:"Plans"`
}
