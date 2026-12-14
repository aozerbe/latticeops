package config

import (
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

// The distributed example should work with PostgreSQL's standard port after the
// user supplies a real database and credentials. Explicit custom ports remain valid.
func TestExamplePostgresDSN(t *testing.T) {
	path, err := filepath.Abs("../config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("LATTICEOPS_CONFIG", "")
	t.Setenv("SCOPEWEAVER_CONFIG", path)
	t.Setenv("ARTEX_CONFIG", "")
	t.Setenv("LATTICEOPS_PG_DSN", "")
	t.Setenv("SCOPEWEAVER_PG_DSN", "")
	t.Setenv("ARTEX_PG_DSN", "")
	dsn, _, err := PostgresDSN()
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if got := u.Port(); got != "5432" {
		t.Fatalf("example PostgreSQL port = %q, want standard port 5432", got)
	}
}

func TestPostgresDSNPrecedence(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	os.WriteFile(cfgPath, []byte(`{"database":{"host":"10.1.2.3","port":6000,"user":"u","password":"p","dbname":"d","sslmode":"require"}}`), 0o644)
	t.Setenv("LATTICEOPS_CONFIG", cfgPath)
	t.Setenv("SCOPEWEAVER_CONFIG", "")
	t.Setenv("ARTEX_CONFIG", "")

	// no env DSN → built from config file fields
	t.Setenv("LATTICEOPS_PG_DSN", "")
	t.Setenv("SCOPEWEAVER_PG_DSN", "")
	t.Setenv("ARTEX_PG_DSN", "")
	got, _, err := PostgresDSN()
	want := "postgres://u:p@10.1.2.3:6000/d?sslmode=require"
	if err != nil || got != want {
		t.Fatalf("from file: got %q err %v want %q", got, err, want)
	}

	// oldest legacy env wins over config file
	t.Setenv("ARTEX_PG_DSN", "postgres://legacywins/x")
	if got, _, err := PostgresDSN(); err != nil || got != "postgres://legacywins/x" {
		t.Fatalf("legacy env should win over file, got %q err %v", got, err)
	}

	// ScopeWeaver compatibility wins over ARTEX, but loses to LatticeOps.
	t.Setenv("SCOPEWEAVER_PG_DSN", "postgres://scopewins/x")
	if got, _, err := PostgresDSN(); err != nil || got != "postgres://scopewins/x" {
		t.Fatalf("SCOPEWEAVER_PG_DSN should win over ARTEX, got %q err %v", got, err)
	}

	// primary LATTICEOPS_PG_DSN wins over both compatibility variables
	t.Setenv("LATTICEOPS_PG_DSN", "postgres://envwins/x")
	if got, _, err := PostgresDSN(); err != nil || got != "postgres://envwins/x" {
		t.Fatalf("LATTICEOPS_PG_DSN should win, got %q err %v", got, err)
	}

	// no env, no file → error (no built-in default)
	t.Setenv("LATTICEOPS_PG_DSN", "")
	t.Setenv("SCOPEWEAVER_PG_DSN", "")
	t.Setenv("ARTEX_PG_DSN", "")
	t.Setenv("LATTICEOPS_CONFIG", filepath.Join(dir, "nope.json"))
	if got, _, err := PostgresDSN(); err == nil {
		t.Fatalf("missing config should error, got %q", got)
	}

	// full dsn in config file is used verbatim
	os.WriteFile(cfgPath, []byte(`{"database":{"dsn":"postgres://full/dsn"}}`), 0o644)
	t.Setenv("LATTICEOPS_CONFIG", cfgPath)
	if got, _, err := PostgresDSN(); err != nil || got != "postgres://full/dsn" {
		t.Fatalf("file dsn verbatim, got %q err %v", got, err)
	}
}
