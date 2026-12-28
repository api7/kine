package panwei

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/k3s-io/kine/pkg/tls"
)

func TestDriverRegisteredAndPrepareDSN(t *testing.T) {
	if !slices.Contains(sql.Drivers(), "panweidb") {
		t.Fatalf("expected panweidb driver to be registered, got %v", sql.Drivers())
	}

	dsn, err := prepareDSN("user:pass@127.0.0.1:5432/kinedb", tls.Config{
		CAFile: "/tmp/ca.pem",
	})
	if err != nil {
		t.Fatalf("prepareDSN failed: %v", err)
	}
	if !strings.HasPrefix(dsn, "panweidb://user:pass@127.0.0.1:5432/kinedb?") {
		t.Fatalf("unexpected DSN prefix: %s", dsn)
	}
	if !strings.Contains(dsn, "sslmode=verify-full") || !strings.Contains(dsn, "sslrootcert=%2Ftmp%2Fca.pem") {
		t.Fatalf("expected TLS parameters in DSN: %s", dsn)
	}
}

func TestCAReloadOnNewPhysicalConnections(t *testing.T) {
	caPath := filepath.Join(t.TempDir(), "ca.pem")
	writeSelfSignedCA(t, caPath)

	dsn := "panweidb://test@127.0.0.1:1/db?sslmode=verify-full&connect_timeout=1&sslrootcert=" + url.QueryEscape(caPath)
	db, err := sql.Open("panweidb", dsn)
	if err != nil {
		t.Fatalf("sql.Open failed: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := db.Close(); closeErr != nil {
			t.Errorf("db.Close failed: %v", closeErr)
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	// 1. Valid CA file: driver parses CA and reaches TCP dial on closed port.
	err = db.PingContext(ctx)
	var opErr *net.OpError
	if !errors.As(err, &opErr) || opErr.Op != "dial" {
		t.Fatalf("expected dial failure with valid CA, got: %v", err)
	}

	// 2. Replace CA file on disk with invalid PEM: next connection attempt on the
	// same sql.DB pool must re-read sslrootcert rather than caching old TLS config.
	if err := os.WriteFile(caPath, []byte("not-a-valid-pem"), 0o600); err != nil {
		t.Fatalf("overwrite CA file: %v", err)
	}
	err = db.PingContext(ctx)
	if err == nil || !strings.Contains(err.Error(), "unable to add CA to cert pool") {
		t.Fatalf("expected CA reload error after replacing CA file, got: %v", err)
	}
}

func writeSelfSignedCA(t *testing.T, path string) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(path, pemBytes, 0o600); err != nil {
		t.Fatalf("write CA file: %v", err)
	}
}
