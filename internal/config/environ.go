package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/Netflix/go-env"
)

// rawEnv is every variable Load reads, as text. The parsers below turn it into
// values, because go-env's own conversions reject a variable set to "" and
// leave its name out of the error. Every field must be exported: go-env skips
// the others without saying so.
type rawEnv struct {
	Env                   string `env:"GO_ENV"`
	ListenAddr            string `env:"LISTEN_ADDR"`
	MetricsListenAddr     string `env:"METRICS_LISTEN_ADDR"`
	BaseURL               string `env:"BASE_URL"`
	DatabaseURL           string `env:"DATABASE_URL"`
	AssetDir              string `env:"ASSET_DIR"`
	SwiftValidateBin      string `env:"SWIFT_VALIDATE_BIN"`
	ContainerRuntime      string `env:"CONTAINER_RUNTIME"`
	CompilerImage         string `env:"COMPILER_IMAGE"`
	PostHogAPIKey         string `env:"POSTHOG_API_KEY"`
	PostHogHost           string `env:"POSTHOG_HOST"`
	LogLevel              string `env:"LOG_LEVEL"`
	LogFormat             string `env:"LOG_FORMAT"`
	ModuleCacheBytes      string `env:"MODULE_CACHE_BYTES"`
	MaxConcurrentCompiles string `env:"MAX_CONCURRENT_COMPILES"`
	AutoMigrate           string `env:"AUTO_MIGRATE"`
	MCPEnabled            string `env:"MCP_ENABLED"`
}

func readEnviron() (rawEnv, error) {
	// Not env.EnvironToEnvSet, which fails on an entry that has no "=".
	set := env.EnvSet{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			set[k] = v
		}
	}
	var raw rawEnv
	if err := env.Unmarshal(set, &raw); err != nil {
		return rawEnv{}, fmt.Errorf("config: read environment: %w", err)
	}
	return raw, nil
}

func text(raw, fallback string) string {
	if v := strings.TrimSpace(raw); v != "" {
		return v
	}
	return fallback
}

func integer(key, raw string, fallback int) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("config: %s must be an integer, got %q", key, raw)
	}
	return v, nil
}

func boolean(key, raw string, fallback bool) (bool, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback, nil
	}
	v, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("config: %s must be a boolean, got %q", key, raw)
	}
	return v, nil
}
