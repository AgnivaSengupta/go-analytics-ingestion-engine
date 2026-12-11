// Package config resolves runtime configuration with a single precedence
// order, highest first:
//
//  1. command-line flags (passed in Flags)
//  2. environment variables
//  3. an optional KEY=VALUE config file (-config path)
//  4. built-in defaults
//
// The config file uses env-file syntax so docker-compose can consume the
// same file via env_file.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

const (
	defaultDataDir       = "data"
	defaultListenAddr    = ":8080"
	defaultGeoIPPath     = "data/GeoLite2-City.mmdb"
	defaultRetentionDays = 0 // 0 = keep forever
	defaultBufferSize    = 65536
)

// Config is the resolved runtime configuration.
type Config struct {
	DataDir       string // holds events.duckdb and meta.sqlite
	ListenAddr    string
	GeoIPPath     string // optional; missing file means country "Unknown"
	RetentionDays int    // delete events older than this; 0 keeps forever
	BufferSize    int    // ingest ring buffer capacity (rounded up to a power of two)
	SecureCookies bool   // set when served over HTTPS
}

// Flags carries command-line values into Load. Empty string means "flag not
// set" and falls through to the next precedence level.
type Flags struct {
	ConfigFile string
	DataDir    string
	ListenAddr string
	GeoIPPath  string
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
	resolveInt := func(envKey string, def int) (int, error) {
		raw := resolve("", envKey, strconv.Itoa(def))
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("invalid %s %q: want a non-negative integer", envKey, raw)
		}
		return n, nil
	}

	cfg := Config{
		DataDir:    resolve(flags.DataDir, "DATA_DIR", defaultDataDir),
		ListenAddr: resolve(flags.ListenAddr, "LISTEN_ADDR", defaultListenAddr),
		GeoIPPath:  resolve(flags.GeoIPPath, "GEOIP_DB_PATH", defaultGeoIPPath),
	}
	if cfg.RetentionDays, err = resolveInt("RETENTION_DAYS", defaultRetentionDays); err != nil {
		return Config{}, err
	}
	if cfg.BufferSize, err = resolveInt("BUFFER_SIZE", defaultBufferSize); err != nil {
		return Config{}, err
	}
	if cfg.BufferSize == 0 {
		return Config{}, fmt.Errorf("BUFFER_SIZE must be > 0")
	}
	cfg.SecureCookies, _ = strconv.ParseBool(resolve("", "SECURE_COOKIES", "false"))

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
