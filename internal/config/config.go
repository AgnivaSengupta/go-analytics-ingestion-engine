// Package config resolves runtime configuration with a single precedence
// order, highest first:
//
//  1. command-line flags (passed in Flags by each binary)
//  2. environment variables (compose/k8s friendly)
//  3. an optional KEY=VALUE config file (-config path)
//  4. built-in defaults
//
// The config file uses env-file syntax (not yaml): zero dependencies, one
// mental model with the environment, and docker-compose can consume the
// same file via env_file.
package config

import (
	"fmt"
	"os"
	"strings"
)

// Deployment modes. Both currently run the same distributed topology;
// "embedded" becomes meaningful in Phase 2 (single-binary, SQLite, no
// Redis). Validated now so misconfiguration fails fast.
const (
	ModeEmbedded    = "embedded"
	ModeDistributed = "distributed"
)

// Queue transports. "list" is the v1 transport (at-most-once; kept for
// compatibility until the Phase 3 cleanup), "stream" is the Redis Streams
// transport with commit-before-ack delivery. "inprocess" is reserved for
// embedded mode and rejected until it ships.
const (
	QueueStream    = "stream"
	QueueList      = "list"
	QueueInprocess = "inprocess"
)

const (
	defaultDBDSN      = "postgres://postgres:password@localhost:5432/analytics?sslmode=disable"
	defaultRedisDSN   = "redis://localhost:6379"
	defaultGeoIPPath  = "data/GeoLite2-City.mmdb"
	defaultListenAddr = ":8080"
)

// Config is the resolved runtime configuration.
type Config struct {
	Mode       string // embedded | distributed
	Queue      string // stream | list
	Writer     string // v1 (relational derive) | v2 (aggregate tier)
	DBDSN      string
	RedisDSN   string
	JWTSecret  string // API only; must be non-empty for cmd/api
	GeoIPPath  string // worker only
	ListenAddr string // api only
}

// Flags carries command-line values into Load. Empty string means "flag not
// set" and falls through to the next precedence level.
type Flags struct {
	ConfigFile string
	Mode       string
	Queue      string
	Writer     string
	DBDSN      string
	RedisDSN   string
	GeoIPPath  string
	ListenAddr string
}

// Load resolves and validates the configuration.
func Load(flags Flags) (Config, error) {
	file, err := readConfigFile(flags.ConfigFile)
	if err != nil {
		return Config{}, err
	}

	resolve := func(flagVal, envKey, def string) string {
		if v := strings.TrimSpace(flagVal); v != "" {
			return v
		}
		if v := strings.TrimSpace(os.Getenv(envKey)); v != "" {
			return v
		}
		if v, ok := file[envKey]; ok {
			return v
		}
		return def
	}

	cfg := Config{
		Mode:       strings.ToLower(resolve(flags.Mode, "MODE", ModeDistributed)),
		Queue:      strings.ToLower(resolve(flags.Queue, "QUEUE", QueueList)),
		Writer:     strings.ToLower(resolve(flags.Writer, "WRITER", "v2")),
		DBDSN:      resolve(flags.DBDSN, "DB_DSN", defaultDBDSN),
		RedisDSN:   resolve(flags.RedisDSN, "REDIS_DSN", defaultRedisDSN),
		JWTSecret:  resolve("", "JWT_SECRET", ""),
		GeoIPPath:  resolve(flags.GeoIPPath, "GEOIP_DB_PATH", defaultGeoIPPath),
		ListenAddr: resolve(flags.ListenAddr, "LISTEN_ADDR", defaultListenAddr),
	}

	switch cfg.Mode {
	case ModeEmbedded, ModeDistributed:
	default:
		return Config{}, fmt.Errorf("invalid MODE %q: want %q or %q", cfg.Mode, ModeEmbedded, ModeDistributed)
	}

	switch cfg.Writer {
	case "v1", "v2":
	default:
		return Config{}, fmt.Errorf("invalid WRITER %q: want %q or %q", cfg.Writer, "v1", "v2")
	}

	switch cfg.Queue {
	case QueueStream, QueueList:
	case QueueInprocess:
		return Config{}, fmt.Errorf("QUEUE=inprocess is not available until embedded mode ships (Phase 2); use %q or %q", QueueStream, QueueList)
	default:
		return Config{}, fmt.Errorf("invalid QUEUE %q: want %q or %q", cfg.Queue, QueueStream, QueueList)
	}

	return cfg, nil
}

// readConfigFile parses a KEY=VALUE file. An empty path returns no values;
// a set-but-unreadable path is a hard error so misconfiguration is loud.
func readConfigFile(path string) (map[string]string, error) {
	if strings.TrimSpace(path) == "" {
		return nil, nil
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config file %s: %w", path, err)
	}

	values := make(map[string]string)
	for lineNo, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, found := strings.Cut(line, "=")
		if !found {
			return nil, fmt.Errorf("config file %s line %d: expected KEY=VALUE, got %q", path, lineNo+1, line)
		}
		key = strings.TrimSpace(key)
		if key == "" {
			return nil, fmt.Errorf("config file %s line %d: empty key", path, lineNo+1)
		}
		values[key] = unquote(strings.TrimSpace(value))
	}
	return values, nil
}

func unquote(v string) string {
	if len(v) >= 2 {
		if (v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'') {
			return v[1 : len(v)-1]
		}
	}
	return v
}
