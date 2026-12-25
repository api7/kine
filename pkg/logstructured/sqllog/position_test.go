//go:build cgo

package sqllog_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/k3s-io/kine/pkg/drivers/generic"
	"github.com/k3s-io/kine/pkg/drivers/sqlite"
	"github.com/k3s-io/kine/pkg/logstructured"
	"github.com/k3s-io/kine/pkg/logstructured/sqllog"
	"github.com/k3s-io/kine/pkg/server"
)

// openTxDialect stands for a database on which the transaction that took an id
// is still open: filling the id waits for its end.
type openTxDialect struct {
	server.Dialect
	ended chan struct{}
}

func (d *openTxDialect) Fill(ctx context.Context, from, to int64) error {
	select {
	case <-d.ended:
	case <-ctx.Done():
		return ctx.Err()
	}
	return d.Dialect.Fill(ctx, from, to)
}

type env struct {
	t    *testing.T
	log  *logstructured.LogStructured
	sql  *sqllog.SQLLog
	db   *sql.DB
	end  func()
	open int64 // the id of the open transaction
}

// newEnv leaves /k/b committed right above the id of an open transaction.
func newEnv(t *testing.T) *env {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	_, dialect, err := sqlite.NewVariant(ctx, "sqlite3", "file:"+filepath.Join(t.TempDir(), "k.db")+"?_journal=WAL&_busy_timeout=30000&_txlock=immediate", generic.ConnectionPoolConfig{}, nil, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	dialect.VacantSQL = "SELECT COUNT(*) FROM kine WHERE id BETWEEN ? AND ?"
	d := &openTxDialect{Dialect: dialect, ended: make(chan struct{})}
	sql := sqllog.New(d, 20*time.Millisecond)
	e := &env{t: t, log: logstructured.New(sql), sql: sql, db: dialect.DB, end: func() { close(d.ended) }}
	if err := e.log.Start(ctx); err != nil {
		t.Fatal(err)
	}
	rev, err := e.log.Create(ctx, "/k/seed", []byte("x"), 0)
	if err != nil {
		t.Fatal(err)
	}
	e.open = rev + 1
	e.insert(e.open+1, "/k/b")
	return e
}

func (e *env) insert(id int64, key string) {
	e.t.Helper()
	if _, err := e.db.Exec("INSERT INTO kine(id, name, created, deleted, create_revision, prev_revision, lease, value, old_value) VALUES (?, ?, 1, 0, 0, 0, 0, 'v', NULL)", id, key); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) list(wait time.Duration) (int64, []string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	rev, kvs, err := e.log.List(ctx, "/k/", "", 0, 0)
	var keys []string
	for _, kv := range kvs {
		keys = append(keys, kv.Key)
	}
	return rev, keys, err
}

func (e *env) watch(rev int64) <-chan []*server.Event {
	ctx, cancel := context.WithCancel(context.Background())
	e.t.Cleanup(cancel)
	return e.log.Watch(ctx, "/k/", rev).Events
}

func (e *env) expect(events <-chan []*server.Event, revs ...int64) {
	e.t.Helper()
	var got []int64
	timeout := time.After(5 * time.Second)
	for len(got) < len(revs) {
		select {
		case batch := <-events:
			for _, event := range batch {
				got = append(got, event.KV.ModRevision)
			}
		case <-timeout:
			e.t.Fatalf("expected the events %v, got %v", revs, got)
		}
	}
	if fmt.Sprint(got) != fmt.Sprint(revs) {
		e.t.Fatalf("expected the events %v, got %v", revs, got)
	}
}

func TestListWaitsForLowerRevisions(t *testing.T) {
	e := newEnv(t)
	if rev, keys, err := e.list(300 * time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected the list to wait for revision %d, got %v at %d, err=%v", e.open, keys, rev, err)
	}
	// A single key does not wait, but its header does not claim too much.
	rev, kv, err := e.log.Get(context.Background(), "/k/b", "", 0, 0)
	if err != nil || kv == nil || rev >= e.open {
		t.Fatalf("get: rev=%d kv=%v err=%v", rev, kv, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if rev, count, err := e.log.Count(ctx, "/k/"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected the count to wait for revision %d, got %d at %d, err=%v", e.open, count, rev, err)
	}
	if rev, count, err := e.log.Count(context.Background(), "/k/b"); err != nil || count != 1 || rev >= e.open {
		t.Fatalf("count of a single key: rev=%d count=%d err=%v", rev, count, err)
	}
	e.insert(e.open, "/k/a")
	e.end()
	rev, keys, err := e.list(5 * time.Second)
	if err != nil || rev != e.open+1 || fmt.Sprint(keys) != "[/k/seed /k/a /k/b]" {
		t.Fatalf("list: rev=%d keys=%v err=%v", rev, keys, err)
	}
	if rev, count, err := e.log.Count(context.Background(), "/k/"); err != nil || rev != e.open+1 || count != 3 {
		t.Fatalf("count: rev=%d count=%d err=%v", rev, count, err)
	}
}

func TestListPassesARollback(t *testing.T) {
	e := newEnv(t)
	e.end()
	rev, keys, err := e.list(5 * time.Second)
	if err != nil || rev != e.open+1 || fmt.Sprint(keys) != "[/k/seed /k/b]" {
		t.Fatalf("list: rev=%d keys=%v err=%v", rev, keys, err)
	}
}

func TestWatchDeliversLateCommits(t *testing.T) {
	e := newEnv(t)
	events := e.watch(e.open)
	time.Sleep(100 * time.Millisecond)
	e.insert(e.open, "/k/a")
	e.end()
	e.expect(events, e.open, e.open+1)
}

// The revision of the client may come from a server whose poll is ahead.
func TestWatchFromAheadOfThePoll(t *testing.T) {
	e := newEnv(t)
	events := e.watch(e.open + 2)
	time.Sleep(100 * time.Millisecond)
	e.insert(e.open, "/k/a")
	e.end()
	e.insert(e.open+2, "/k/c")
	e.expect(events, e.open+2)
}

// Neither a start nor a write waits for the transactions of others.
func TestWritesDoNotWait(t *testing.T) {
	e := newEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := e.log.Create(ctx, "/k/b", []byte("v"), 0); !errors.Is(err, server.ErrKeyExists) {
		t.Fatalf("expected the key to exist, got %v", err)
	}
	if _, err := e.log.Create(ctx, "/k/c", []byte("v"), 0); err != nil {
		t.Fatal(err)
	}
	if rev, kv, err := e.log.Get(ctx, "/k/none", "", 0, 0); err != nil || kv != nil || rev >= e.open {
		t.Fatalf("get: rev=%d kv=%v err=%v", rev, kv, err)
	}
}

func TestCompactionStopsBelowAnOpenTransaction(t *testing.T) {
	e := newEnv(t)
	for id := e.open + 2; id < e.open+1500; id++ {
		e.insert(id, fmt.Sprint("/o/", id))
	}
	target := e.open + 100
	if rev, err := e.sql.CompactTo(0, target); rev != 0 {
		t.Fatalf("compacted to %d although %d is open, err=%v", rev, e.open, err)
	}
	e.end()
	if _, _, err := e.list(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	if rev, err := e.sql.CompactTo(0, target); err != nil || rev != target {
		t.Fatalf("expected to compact to %d, got %d, err=%v", target, rev, err)
	}
}

// A restarted SQL Server continues with an id that is up to 10000 higher.
// The dialect of SQLite has a single writer, so any read sees all rows.
func TestListPassesAJumpOfTheIDs(t *testing.T) {
	e := newEnv(t)
	e.end()
	last := e.open + 1_000_000
	e.insert(last, "/k/c")
	rev, keys, err := e.list(5 * time.Second)
	if err != nil || rev != last || fmt.Sprint(keys) != "[/k/seed /k/b /k/c]" {
		t.Fatalf("list: rev=%d keys=%v err=%v", rev, keys, err)
	}
	var rows int
	if err := e.db.QueryRow("SELECT COUNT(*) FROM kine").Scan(&rows); err != nil || rows > 2*1000+10 {
		t.Fatalf("%d rows, err=%v", rows, err)
	}
}

type failingAfter struct {
	server.Dialect
	rows *sql.Rows
}

func (d *failingAfter) After(context.Context, string, int64, int64) (*sql.Rows, error) {
	return d.rows, nil
}

func TestAfterSurfacesAnInterruptedRead(t *testing.T) {
	log := sqllog.New(&failingAfter{rows: sqllog.QueryErrRows(t, 0, "connection reset")}, 0)
	if _, events, err := log.After(context.Background(), "/k/", 5, 0); err == nil {
		t.Fatalf("an interrupted read was returned as the complete result %v", events)
	}
}
