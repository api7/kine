package mssql

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/k3s-io/kine/pkg/drivers/drivertest"
	"github.com/k3s-io/kine/pkg/drivers/generic"
	"github.com/k3s-io/kine/pkg/server"
	"github.com/k3s-io/kine/pkg/tls"
)

// openTestDatabase returns the DSN of a new database on the server of
// KINE_TEST_MSSQL_DSN, e.g. sqlserver://sa:password@127.0.0.1:1433, whose
// user may create databases.
func openTestDatabase(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("KINE_TEST_MSSQL_DSN")
	if dsn == "" {
		t.Skip("KINE_TEST_MSSQL_DSN is not set")
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("kine_test_%d", time.Now().UnixNano())
	t.Cleanup(func() {
		admin, err := sql.Open("sqlserver", dsn)
		if err != nil {
			return
		}
		defer admin.Close()
		_, _ = admin.Exec(fmt.Sprintf("ALTER DATABASE [%[1]s] SET SINGLE_USER WITH ROLLBACK IMMEDIATE; DROP DATABASE [%[1]s]", name))
	})
	query := u.Query()
	query.Set("database", name)
	u.RawQuery = query.Encode()
	return u.String()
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
