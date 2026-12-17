package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/k3s-io/kine/pkg/drivers/drivertest"
	"github.com/k3s-io/kine/pkg/drivers/generic"
	"github.com/k3s-io/kine/pkg/server"
	"github.com/k3s-io/kine/pkg/tls"
)

// openTestDatabase returns the DSN of a new database on the server of
// KINE_TEST_MYSQL_DSN, e.g. root:pass@tcp(127.0.0.1:3306)/?timeout=5s, whose
// user may create databases. It also serves OceanBase in MySQL mode.
func openTestDatabase(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("KINE_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("KINE_TEST_MYSQL_DSN is not set")
	}
	name := fmt.Sprintf("kine_test_%d", time.Now().UnixNano())
	t.Cleanup(func() {
		admin, err := sql.Open("mysql", dsn)
		if err != nil {
			return
		}
		defer admin.Close()
		_, _ = admin.Exec("DROP DATABASE IF EXISTS " + name)
	})
	config, err := mysql.ParseDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	config.DBName = name
	return config.FormatDSN()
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
