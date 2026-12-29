package testutil

import (
	"crypto/ed25519"
	"crypto/x509"
	"database/sql"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"

	"github.com/oai404iao/ai_gateway/internal/auth"
)

func AuthConfig(t *testing.T) auth.Config {
	t.Helper()
	dir := t.TempDir()
	cfg := auth.Config{
		Issuer: "gateway", Audience: "console", KeyID: "test",
		SigningKeyPath: filepath.Join(dir, "private.pem"), VerificationKeyPath: filepath.Join(dir, "public.pem"),
		AccessTokenTTLSeconds: 900, RefreshTokenTTLSeconds: 3600,
	}
	pub, priv, err := ed25519.GenerateKey(nil)
	check(t, err)
	private, err := x509.MarshalPKCS8PrivateKey(priv)
	check(t, err)
	public, err := x509.MarshalPKIXPublicKey(pub)
	check(t, err)
	check(t, os.WriteFile(cfg.SigningKeyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private}), 0600))
	check(t, os.WriteFile(cfg.VerificationKeyPath, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public}), 0600))
	return cfg
}

func Auth(t *testing.T, db *sql.DB, sqlite bool, cfg auth.Config) *auth.Service {
	t.Helper()
	bind, err := auth.Prepare(cfg)
	check(t, err)
	return bind(db, sqlite)
}
