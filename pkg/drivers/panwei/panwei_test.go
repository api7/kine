package panwei

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/k3s-io/kine/pkg/drivers/drivertest"
	"github.com/k3s-io/kine/pkg/drivers/generic"
	"github.com/k3s-io/kine/pkg/server"
	"github.com/k3s-io/kine/pkg/tls"
)

// openTestSchema creates a schema in the database of KINE_TEST_PANWEIDB_DSN,
// e.g. panweidb://api7:password@127.0.0.1:17700/api7ee?sslmode=disable, and
// returns a DSN, in the form kine's endpoint passes to New, whose search_path
// is that schema. The user needs no CREATEDB privilege.
func openTestSchema(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("KINE_TEST_PANWEIDB_DSN")
	if dsn == "" {
		t.Skip("KINE_TEST_PANWEIDB_DSN is not set")
	}
	admin, err := sql.Open("panweidb", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()

	name := fmt.Sprintf("kine_test_%d", time.Now().UnixNano())
	if _, err := admin.Exec(`CREATE SCHEMA ` + name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		admin, err := sql.Open("panweidb", dsn)
		if err != nil {
			return
		}
		defer admin.Close()
		_, _ = admin.Exec(`DROP SCHEMA ` + name + ` CASCADE`)
	})

	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	query := u.Query()
	query.Set("search_path", name)
	u.RawQuery = query.Encode()
	return strings.TrimPrefix(u.String(), "panweidb://")
}

func TestKeysMatchLiterally(t *testing.T) {
	dsn := openTestSchema(t)
	drivertest.KeysMatchLiterally(t, func() server.Backend {
		backend, err := New(context.Background(), dsn, tls.Config{}, generic.ConnectionPoolConfig{}, nil, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		return backend
	})
}
