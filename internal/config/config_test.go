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

	if cfg.Mode != ModeDistributed {
		t.Fatalf("expected default mode distributed, got %q", cfg.Mode)
	}
	if cfg.Queue != QueueList {
		t.Fatalf("expected default queue list (v1 compatibility), got %q", cfg.Queue)
	}
	if cfg.Writer != "v2" {
		t.Fatalf("expected default writer v2, got %q", cfg.Writer)
	}
	if cfg.DBDSN != defaultDBDSN {
		t.Fatalf("unexpected default DSN: %q", cfg.DBDSN)
	}
	if cfg.RedisDSN != defaultRedisDSN {
		t.Fatalf("unexpected default Redis DSN: %q", cfg.RedisDSN)
	}
	if cfg.ListenAddr != defaultListenAddr {
		t.Fatalf("unexpected default listen addr: %q", cfg.ListenAddr)
	}
	if cfg.GeoIPPath != defaultGeoIPPath {
		t.Fatalf("unexpected default GeoIP path: %q", cfg.GeoIPPath)
	}
}

func TestLoadFlagBeatsEnvBeatsFileBeatsDefault(t *testing.T) {
	file := writeFile(t, "DB_DSN=from-file\nREDIS_DSN=from-file\nLISTEN_ADDR=from-file\n")
	t.Setenv("DB_DSN", "from-env")
	t.Setenv("REDIS_DSN", "from-env")

	// Flag wins over env and file.
	cfg, err := Load(Flags{ConfigFile: file, DBDSN: "from-flag", RedisDSN: "from-flag"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.DBDSN != "from-flag" || cfg.RedisDSN != "from-flag" {
		t.Fatalf("flags must win, got %q/%q", cfg.DBDSN, cfg.RedisDSN)
	}

	// Env wins over file.
	cfg, err = Load(Flags{ConfigFile: file})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.DBDSN != "from-env" || cfg.RedisDSN != "from-env" {
		t.Fatalf("env must beat file, got %q/%q", cfg.DBDSN, cfg.RedisDSN)
	}

	// File wins over default (key not present in env).
	if cfg.ListenAddr != "from-file" {
		t.Fatalf("file must beat default, got %q", cfg.ListenAddr)
	}
}

func TestLoadParsesEnvStyleFile(t *testing.T) {
	file := writeFile(t, `
# comment line
DB_DSN = spaced-value
JWT_SECRET="quoted secret"
QUEUE=stream

GEOIP_DB_PATH='geo.mmdb'
`)
	cfg, err := Load(Flags{ConfigFile: file})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if cfg.DBDSN != "spaced-value" {
		t.Fatalf("expected trimmed value, got %q", cfg.DBDSN)
	}
	if cfg.JWTSecret != "quoted secret" {
		t.Fatalf("expected double quotes stripped, got %q", cfg.JWTSecret)
	}
	if cfg.Queue != QueueStream {
		t.Fatalf("expected stream, got %q", cfg.Queue)
	}
	if cfg.GeoIPPath != "geo.mmdb" {
		t.Fatalf("expected single quotes stripped, got %q", cfg.GeoIPPath)
	}
}

func TestLoadRejectsMalformedFile(t *testing.T) {
	file := writeFile(t, "DB_DSN=ok\nthis-line-has-no-equals\n")
	if _, err := Load(Flags{ConfigFile: file}); err == nil {
		t.Fatal("expected malformed line to fail")
	}
}

func TestLoadMissingFileIsLoud(t *testing.T) {
	if _, err := Load(Flags{ConfigFile: filepath.Join(t.TempDir(), "does-not-exist.conf")}); err == nil {
		t.Fatal("a set-but-missing config file must be a hard error")
	}
}

func TestLoadValidation(t *testing.T) {
	t.Run("invalid mode", func(t *testing.T) {
		if _, err := Load(Flags{Mode: "cluster"}); err == nil {
			t.Fatal("expected invalid MODE to fail")
		}
	})
	t.Run("invalid queue", func(t *testing.T) {
		if _, err := Load(Flags{Queue: "kafka"}); err == nil {
			t.Fatal("expected invalid QUEUE to fail")
		}
	})
	t.Run("inprocess reserved", func(t *testing.T) {
		_, err := Load(Flags{Queue: "inprocess"})
		if err == nil {
			t.Fatal("expected inprocess to be rejected until embedded mode ships")
		}
	})
	t.Run("valid combos", func(t *testing.T) {
		for _, flags := range []Flags{
			{Mode: ModeEmbedded, Queue: QueueList},
			{Mode: ModeDistributed, Queue: QueueStream},
		} {
			if _, err := Load(flags); err != nil {
				t.Fatalf("expected %+v to load, got %v", flags, err)
			}
		}
	})
	t.Run("mode and queue are case-insensitive", func(t *testing.T) {
		cfg, err := Load(Flags{Mode: "Distributed", Queue: "STREAM"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.Mode != ModeDistributed || cfg.Queue != QueueStream {
			t.Fatalf("expected normalized values, got %q/%q", cfg.Mode, cfg.Queue)
		}
	})
}
