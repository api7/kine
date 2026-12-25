//go:build cgo

package endpoint

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
)

// testDB is a kine table, and access to it next to the kine servers.
type testDB struct {
	t        *testing.T
	endpoint string
	scheme   string
	*sql.DB
}

// openTestDB uses the database of KINE_TEST_ENDPOINT, whose kine table it drops.
// The default is SQLite, which does not have concurrent write transactions.
func openTestDB(t *testing.T, transactions bool) *testDB {
	t.Helper()
	d := &testDB{t: t, endpoint: os.Getenv("KINE_TEST_ENDPOINT")}
	if d.endpoint == "" {
		if transactions {
			t.Skip("KINE_TEST_ENDPOINT is not set")
		}
		d.endpoint = "sqlite://" + filepath.Join(t.TempDir(), "state.db") + "?_journal=WAL&cache=shared&_busy_timeout=30000"
	}
	var dsn string
	d.scheme, dsn, _ = strings.Cut(d.endpoint, "://")
	driver := map[string]string{"sqlite": "sqlite3", "postgres": "pgx", "mysql": "mysql", "sqlserver": "sqlserver", "panweidb": "panweidb"}[d.scheme]
	if d.scheme != "sqlite" && d.scheme != "mysql" {
		dsn = d.endpoint
	}
	var err error
	if d.DB, err = sql.Open(driver, dsn); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	if d.scheme != "sqlite" {
		d.exec("DROP TABLE IF EXISTS kine")
	}
	return d
}

func (d *testDB) exec(query string) {
	d.t.Helper()
	if _, err := d.Exec(query); err != nil {
		d.t.Fatalf("%s: %v", query, err)
	}
}

// insertAt inserts key with an id that leaves a run of missing ones below it.
func (d *testDB) insertAt(db interface {
	Exec(query string, args ...any) (sql.Result, error)
}, id int64, key string) {
	d.t.Helper()
	query := fmt.Sprintf("INSERT INTO kine(id, name, created, deleted, create_revision, prev_revision, lease) VALUES (%d, '%s', 1, 0, 0, 0, 0)", id, key)
	if d.scheme == "sqlserver" {
		query = "SET IDENTITY_INSERT kine ON; " + query + "; SET IDENTITY_INSERT kine OFF"
	}
	if _, err := db.Exec(query); err != nil {
		d.t.Fatalf("%s: %v", query, err)
	}
}

func (d *testDB) oceanBase() bool {
	d.t.Helper()
	if d.scheme != "mysql" {
		return false
	}
	var version string
	if err := d.QueryRow("SELECT VERSION()").Scan(&version); err != nil {
		d.t.Fatal(err)
	}
	return strings.Contains(version, "OceanBase")
}

func (d *testDB) kine(endpoint string, poll time.Duration) *sqliteKine {
	d.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	d.t.Cleanup(cancel)
	cfg, err := Listen(ctx, Config{Endpoint: endpoint, Listener: "unix://" + filepath.Join(d.t.TempDir(), "k.sock"), PollInterval: poll})
	if err != nil {
		d.t.Fatalf("start kine: %v", err)
	}
	client, err := clientv3.New(clientv3.Config{Endpoints: cfg.Endpoints, DialTimeout: 5 * time.Second})
	if err != nil {
		d.t.Fatal(err)
	}
	d.t.Cleanup(func() { client.Close() })
	return &sqliteKine{client: client, db: d.DB}
}

// begin inserts key in a transaction that it leaves open.
func (d *testDB) begin(key string) *sql.Tx {
	d.t.Helper()
	tx, err := d.BeginTx(context.Background(), &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		d.t.Fatal(err)
	}
	if _, err := tx.Exec("INSERT INTO kine(name, created, deleted, create_revision, prev_revision, lease) VALUES ('" + key + "', 1, 0, 0, 0, 0)"); err != nil {
		d.t.Fatal(err)
	}
	return tx
}

// next returns the keys of the next n events. A closed watch counts as one.
func next(t *testing.T, watch clientv3.WatchChan, n int) []string {
	t.Helper()
	var keys []string
	timeout := time.After(10 * time.Second)
	for len(keys) < n {
		select {
		case resp, ok := <-watch:
			if !ok || resp.Canceled {
				return append(keys, "closed")
			}
			for _, event := range resp.Events {
				keys = append(keys, string(event.Kv.Key))
			}
		case <-timeout:
			t.Fatalf("expected %d events, got %v", n, keys)
		}
	}
	return keys
}

func expectKeys(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("expected %v, got %v", want, got)
	}
}

// Ids are handed out before the commit, so the row of a transaction can appear
// below rows that a client has already listed.
func TestListThenWatchMissesNoLateCommit(t *testing.T) {
	for _, commit := range []bool{true, false} {
		t.Run(fmt.Sprintf("commit=%v", commit), func(t *testing.T) {
			d := openTestDB(t, true)
			k := d.kine(d.endpoint, 0)
			ctx := context.Background()
			k.put(t, ctx, "/k/seed", "v")
			expectKeys(t, next(t, k.client.Watch(ctx, "/k/", clientv3.WithPrefix(), clientv3.WithRev(1)), 1), "/k/seed")

			tx := d.begin("/k/a")
			k.put(t, ctx, "/k/b", "v")
			time.AfterFunc(2*time.Second, func() {
				if commit {
					tx.Commit()
				} else {
					tx.Rollback()
				}
			})
			ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			list, err := k.client.Get(ctx, "/k/", clientv3.WithPrefix())
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, kv := range list.Kvs {
				got = append(got, string(kv.Key))
			}
			count, err := k.client.Get(ctx, "/k/", clientv3.WithPrefix(), clientv3.WithCountOnly())
			if err != nil || count.Count != int64(len(got)) {
				t.Fatalf("listed %v, counted %v, err=%v", got, count, err)
			}
			watch := k.client.Watch(ctx, "/k/", clientv3.WithPrefix(), clientv3.WithRev(list.Header.Revision+1))
			time.Sleep(2500 * time.Millisecond)
			k.put(t, ctx, "/k/last", "v")
			for len(got) == 0 || got[len(got)-1] != "/k/last" {
				got = append(got, next(t, watch, 1)...)
			}
			if commit {
				expectKeys(t, got, "/k/seed", "/k/a", "/k/b", "/k/last")
			} else {
				expectKeys(t, got, "/k/seed", "/k/b", "/k/last")
			}
		})
	}
}

// The fill of the missing revision gives up on the lock of the open transaction.
func TestWatchWaitsForAnOpenTransaction(t *testing.T) {
	d := openTestDB(t, true)
	endpoint := d.endpoint
	param := map[string]string{"postgres": "lock_timeout=300", "mysql": "innodb_lock_wait_timeout=1"}[d.scheme]
	if d.oceanBase() {
		param = "ob_trx_lock_timeout=1000000"
	}
	if param != "" {
		if strings.Contains(endpoint, "?") {
			endpoint += "&" + param
		} else {
			endpoint += "?" + param
		}
	}
	k := d.kine(endpoint, 0)
	ctx := context.Background()
	k.put(t, ctx, "/k/seed", "v")
	watch := k.client.Watch(ctx, "/k/", clientv3.WithPrefix(), clientv3.WithRev(1))
	expectKeys(t, next(t, watch, 1), "/k/seed")

	tx := d.begin("/k/a")
	k.put(t, ctx, "/k/b", "v")
	time.Sleep(5 * time.Second)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	expectKeys(t, next(t, watch, 2), "/k/a", "/k/b")
}

// A restarted database can continue with a much higher id.
func TestListPassesALongRunOfMissingRevisions(t *testing.T) {
	for _, run := range []int64{10_000, 1_000_000} {
		t.Run(fmt.Sprint(run), func(t *testing.T) {
			d := openTestDB(t, true)
			k := d.kine(d.endpoint, 0)
			if run > 10_000 && (d.scheme != "mysql" && d.scheme != "sqlserver" || d.oceanBase()) {
				t.Skip("the run is filled, because uncommitted rows cannot be seen")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			seed := k.put(t, ctx, "/k/seed", "v")
			list := func(ctx context.Context) (keys []string, err error) {
				resp, err := k.client.Get(ctx, "/k/", clientv3.WithPrefix())
				if err != nil {
					return nil, err
				}
				for _, kv := range resp.Kvs {
					keys = append(keys, string(kv.Key))
				}
				return keys, nil
			}

			tx, err := d.Begin()
			if err != nil {
				t.Fatal(err)
			}
			d.insertAt(tx, seed+run/2, "/k/a")
			d.insertAt(d, seed+run, "/k/b")
			short, cancelShort := context.WithTimeout(ctx, time.Second)
			defer cancelShort()
			if keys, err := list(short); err == nil {
				t.Fatalf("the list passed an open transaction: %v", keys)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			keys, err := list(ctx)
			if err != nil {
				t.Fatal(err)
			}
			expectKeys(t, keys, "/k/seed", "/k/a", "/k/b")

			d.insertAt(d, seed+2*run, "/k/c")
			start := time.Now()
			if keys, err = list(ctx); err != nil {
				t.Fatal(err)
			}
			took := time.Since(start)
			expectKeys(t, keys, "/k/seed", "/k/a", "/k/b", "/k/c")
			var rows int
			if err := d.QueryRow("SELECT COUNT(*) FROM kine").Scan(&rows); err != nil {
				t.Fatal(err)
			}
			t.Logf("the list took %s, %d rows", took, rows)
			if took > 3*time.Second || int64(rows) > 25_000 {
				t.Errorf("the list took %s, %d rows", took, rows)
			}
		})
	}
}

// Another server compacts rows that this one has not read yet.
func TestWatchEndsWhenItsEventsAreCompacted(t *testing.T) {
	d := openTestDB(t, false)
	behind := d.kine(d.endpoint, time.Hour)
	other := d.kine(d.endpoint, 50*time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	created := behind.put(t, ctx, "/k/a", "v")
	watch := behind.client.Watch(ctx, "/k/", clientv3.WithPrefix(), clientv3.WithRev(created))
	expectKeys(t, next(t, watch, 1), "/k/a")

	deleted, err := other.client.Txn(ctx).If(clientv3.Compare(clientv3.ModRevision("/k/a"), "=", created)).
		Then(clientv3.OpDelete("/k/a")).Else(clientv3.OpGet("/k/a")).Commit()
	if err != nil || !deleted.Succeeded {
		t.Fatalf("delete: %v", err)
	}
	rev := other.put(t, ctx, "/k/b", "v")
	d.exec(fmt.Sprintf("DELETE FROM kine WHERE id IN (%d, %d)", created, deleted.Header.Revision))
	d.exec(fmt.Sprintf("UPDATE kine SET prev_revision = %d WHERE name = 'compact_rev_key'", rev))
	other.put(t, ctx, "/k/c", "v")

	list, err := behind.client.Get(ctx, "/k/", clientv3.WithPrefix())
	if err != nil || len(list.Kvs) != 2 {
		t.Fatalf("list: %v, err=%v", list, err)
	}
	expectKeys(t, next(t, watch, 1), "closed")
	resp := <-behind.client.Watch(ctx, "/k/", clientv3.WithPrefix(), clientv3.WithRev(created+1))
	if resp.CompactRevision != rev {
		t.Fatalf("expected the new watch to report the compact revision %d, got %+v", rev, resp)
	}
	watch = behind.client.Watch(ctx, "/k/", clientv3.WithPrefix(), clientv3.WithRev(list.Header.Revision+1))
	behind.put(t, ctx, "/k/d", "v")
	expectKeys(t, next(t, watch, 1), "/k/d")
}

func TestFailedExpiryIsRetried(t *testing.T) {
	t.Setenv("KINE_TEST_ENDPOINT", "")
	d := openTestDB(t, false)
	k := d.kine(d.endpoint, 50*time.Millisecond)
	ctx := context.Background()
	d.exec("CREATE TRIGGER fail BEFORE INSERT ON kine WHEN NEW.deleted = 1 BEGIN SELECT RAISE(ABORT, 'no space'); END")
	lease, err := k.client.Grant(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := k.client.Txn(ctx).If(clientv3.Compare(clientv3.ModRevision("/k/a"), "=", 0)).
		Then(clientv3.OpPut("/k/a", "v", clientv3.WithLease(lease.ID))).Commit(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	d.exec("DROP TRIGGER fail")
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		resp, err := k.client.Get(ctx, "/k/a")
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.Kvs) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the key outlived its lease after the first delete failed")
		}
	}
}
