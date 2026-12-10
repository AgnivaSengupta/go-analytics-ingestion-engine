package config

import (
	"os"
	"path/filepath"
	"testing"
)

func writeFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.conf")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write config file: %v", err)
	}
	return path
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(Flags{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := Config{DataDir: defaultDataDir, ListenAddr: defaultListenAddr, GeoIPPath: defaultGeoIPPath,
		RetentionDays: defaultRetentionDays, BufferSize: defaultBufferSize}
	if cfg != want {
		t.Fatalf("defaults: got %+v, want %+v", cfg, want)
	}
}

func TestLoadFlagBeatsEnvBeatsFileBeatsDefault(t *testing.T) {
	file := writeFile(t, "DATA_DIR=from-file\nLISTEN_ADDR=from-file\n")
	t.Setenv("DATA_DIR", "from-env")

	cfg, err := Load(Flags{ConfigFile: file, DataDir: "from-flag"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DataDir != "from-flag" {
		t.Fatalf("flag must win, got %q", cfg.DataDir)
	}

	cfg, err = Load(Flags{ConfigFile: file})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DataDir != "from-env" {
		t.Fatalf("env must beat file, got %q", cfg.DataDir)
	}
	if cfg.ListenAddr != "from-file" {
		t.Fatalf("file must beat default, got %q", cfg.ListenAddr)
	}
}

func TestLoadParsesEnvStyleFile(t *testing.T) {
	file := writeFile(t, `
# comment line
DATA_DIR = spaced-value
RETENTION_DAYS="30"

GEOIP_DB_PATH='geo.mmdb'
SECURE_COOKIES=true
`)
	cfg, err := Load(Flags{ConfigFile: file})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DataDir != "spaced-value" || cfg.RetentionDays != 30 || cfg.GeoIPPath != "geo.mmdb" || !cfg.SecureCookies {
		t.Fatalf("unexpected parse result: %+v", cfg)
	}
}

func TestLoadRejectsBadValues(t *testing.T) {
	for _, content := range []string{
		"DATA_DIR=ok\nthis-line-has-no-equals\n",
		"RETENTION_DAYS=-1\n",
		"BUFFER_SIZE=abc\n",
		"BUFFER_SIZE=0\n",
	} {
		if _, err := Load(Flags{ConfigFile: writeFile(t, content)}); err == nil {
			t.Fatalf("expected %q to fail", content)
		}
	}
}

func TestLoadMissingFileIsLoud(t *testing.T) {
	if _, err := Load(Flags{ConfigFile: filepath.Join(t.TempDir(), "does-not-exist.conf")}); err == nil {
		t.Fatal("a set-but-missing config file must be a hard error")
	}
}
