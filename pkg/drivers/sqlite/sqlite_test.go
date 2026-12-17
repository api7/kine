//go:build cgo
// +build cgo

package sqlite

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/k3s-io/kine/pkg/drivers/drivertest"
	"github.com/k3s-io/kine/pkg/drivers/generic"
	"github.com/k3s-io/kine/pkg/server"
)

func TestKeysMatchLiterally(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "state.db") + "?_journal=WAL&cache=shared&_busy_timeout=30000"
	drivertest.KeysMatchLiterally(t, func() server.Backend {
		backend, err := New(context.Background(), dsn, generic.ConnectionPoolConfig{}, nil, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		return backend
	})
}
