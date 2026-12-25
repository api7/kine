//go:build cgo

package sqllog_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/k3s-io/kine/pkg/drivers/generic"
	"github.com/k3s-io/kine/pkg/drivers/mssql"
	"github.com/k3s-io/kine/pkg/drivers/mysql"
	"github.com/k3s-io/kine/pkg/logstructured/sqllog"
	"github.com/k3s-io/kine/pkg/server"
	"github.com/k3s-io/kine/pkg/tls"
)

// Compaction must not lock the end of the table: it deadlocks with a
// transaction that inserts rows in two statements, and all other writers wait.
// The test drops the kine table of KINE_TEST_ENDPOINT.
func TestCompactionBetweenTwoInsertsOfATransaction(t *testing.T) {
	scheme, dsn, _ := strings.Cut(os.Getenv("KINE_TEST_ENDPOINT"), "://")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var (
		open func() (server.Backend, error)
		db   *sql.DB
		err  error
	)
	switch scheme {
	case "mysql":
		db, err = sql.Open("mysql", dsn)
		open = func() (server.Backend, error) {
			return mysql.New(ctx, dsn, tls.Config{}, generic.ConnectionPoolConfig{}, nil, 0)
		}
	case "sqlserver":
		db, err = sql.Open("sqlserver", os.Getenv("KINE_TEST_ENDPOINT"))
		open = func() (server.Backend, error) {
			return mssql.New(ctx, dsn, tls.Config{}, generic.ConnectionPoolConfig{}, nil, 0)
		}
	default:
		t.Skip("KINE_TEST_ENDPOINT is not a MySQL or SQL Server endpoint")
	}
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("DROP TABLE IF EXISTS kine"); err != nil {
		t.Fatal(err)
	}
	backend, err := open()
	if err != nil {
		t.Fatal(err)
	}
	if err := backend.Start(ctx); err != nil {
		t.Fatal(err)
	}
	log := (*sqllog.SQLLog)(reflect.ValueOf(backend).Elem().FieldByName("log").Elem().UnsafePointer())

	insert := func(tx *sql.Tx, prefix string, n int) error {
		var rows []string
		for i := 0; i < n; i++ {
			rows = append(rows, fmt.Sprintf("('%s%d', 1, 0, 0, 0, 0)", prefix, i))
		}
		_, err := tx.Exec("INSERT INTO kine(name, created, deleted, create_revision, prev_revision, lease) VALUES " + strings.Join(rows, ", "))
		return err
	}
	begin := func() *sql.Tx {
		tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		if err != nil {
			t.Fatal(err)
		}
		return tx
	}
	for i := 0; i < 3; i++ {
		tx := begin()
		if err := insert(tx, fmt.Sprintf("/k/seed%d/", i), 900); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := backend.List(ctx, "/k/", "", 1, 0); err != nil {
		t.Fatal(err)
	}

	tx := begin()
	if err := insert(tx, "/k/one/", 250); err != nil {
		t.Fatal(err)
	}
	compacted := make(chan error, 1)
	go func() {
		rev, err := log.CompactTo(0, 1000)
		if err == nil && rev != 1000 {
			err = fmt.Errorf("compacted to %d", rev)
		}
		compacted <- err
	}()
	time.Sleep(200 * time.Millisecond)
	start := time.Now()
	createCtx, cancelCreate := context.WithTimeout(ctx, 3*time.Second)
	defer cancelCreate()
	if _, err := backend.Create(createCtx, "/z", nil, 0); err != nil {
		t.Errorf("another writer: %v", err)
	}
	if err := insert(tx, "/k/two/", 250); err != nil {
		t.Errorf("second insert: %v", err)
	}
	if waited := time.Since(start); waited > time.Second {
		t.Errorf("the inserts waited %s", waited)
	}
	if err := tx.Commit(); err != nil {
		t.Error(err)
	}
	if err := <-compacted; err != nil {
		t.Errorf("compaction: %v", err)
	}
}
