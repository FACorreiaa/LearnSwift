package config

import (
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

// full sets every variable Load reads to something other than its default, so a
// variable that stops reaching its field shows up as the default.
var full = map[string]string{
	"GO_ENV":                  "production",
	"LISTEN_ADDR":             ":1",
	"METRICS_LISTEN_ADDR":     ":2",
	"BASE_URL":                "https://seshat.example/",
	"DATABASE_URL":            "postgres://db.example/seshat",
	"AUTO_MIGRATE":            "true",
	"ASSET_DIR":               "/assets",
	"SWIFT_VALIDATE_BIN":      "/bin/swift-validate",
	"CONTAINER_RUNTIME":       "podman",
	"COMPILER_IMAGE":          "compiler:1",
	"MODULE_CACHE_BYTES":      "1024",
	"MAX_CONCURRENT_COMPILES": "7",
	"POSTHOG_API_KEY":         "phc_test",
	"POSTHOG_HOST":            "https://posthog.example/",
	"MCP_ENABLED":             "false",
	"LOG_LEVEL":               "debug",
	"LOG_FORMAT":              "text",
}

func fullWant() Config {
	return Config{
		Env:                   "production",
		ListenAddr:            ":1",
		MetricsListenAddr:     ":2",
		BaseURL:               "https://seshat.example",
		DatabaseURL:           "postgres://db.example/seshat",
		AutoMigrate:           true,
		AssetDir:              "/assets",
		SwiftValidateBin:      "/bin/swift-validate",
		ContainerRuntime:      "podman",
		CompilerImage:         "compiler:1",
		ModuleCacheBytes:      1024,
		MaxConcurrentCompiles: 7,
		PostHogAPIKey:         "phc_test",
		PostHogHost:           "https://posthog.example",
		MCPEnabled:            false,
		LogLevel:              "debug",
		LogFormat:             "text",
		ShutdownTimeout:       30 * time.Second,
	}
}

func defaultsWant() Config {
	return Config{
		Env:                   "development",
		ListenAddr:            ":8090",
		BaseURL:               "http://localhost:8090",
		DatabaseURL:           "postgres://db.example/seshat",
		AutoMigrate:           true,
		AssetDir:              "./web/assets",
		ContainerRuntime:      "docker",
		ModuleCacheBytes:      256 << 20,
		MaxConcurrentCompiles: 4,
		PostHogHost:           "https://eu.i.posthog.com",
		MCPEnabled:            true,
		LogLevel:              "info",
		LogFormat:             "text",
		ShutdownTimeout:       30 * time.Second,
	}
}

// onlyEnv removes every variable Load reads, then sets vars.
func onlyEnv(t *testing.T, vars map[string]string) {
	t.Helper()
	for k := range full {
		t.Setenv(k, "") // so the test restores it
		if err := os.Unsetenv(k); err != nil {
			t.Fatal(err)
		}
	}
	for k, v := range vars {
		t.Setenv(k, v)
	}
}

func check(t *testing.T, want Config) {
	t.Helper()
	got, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestEveryVariableReachesItsField(t *testing.T) {
	onlyEnv(t, full)
	check(t, fullWant())
}

// Every variable named in the package must be in full, or the test above says
// nothing about it.
func TestEveryVariableIsCharacterized(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	name := regexp.MustCompile(`"([A-Z][A-Z0-9]*(?:_[A-Z0-9]+)+)"`)
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		src, err := os.ReadFile(e.Name())
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range name.FindAllStringSubmatch(string(src), -1) {
			if _, ok := full[m[1]]; !ok {
				t.Errorf("%s reads %s, which full does not set", e.Name(), m[1])
			}
		}
	}
}

func TestBlankMeansDefault(t *testing.T) {
	for name, blank := range map[string]string{"empty": "", "spaces": "  \t"} {
		t.Run(name, func(t *testing.T) {
			vars := map[string]string{}
			for k := range full {
				vars[k] = blank
			}
			vars["DATABASE_URL"] = full["DATABASE_URL"]
			onlyEnv(t, vars)
			check(t, defaultsWant())
		})
	}
	t.Run("unset", func(t *testing.T) {
		onlyEnv(t, map[string]string{"DATABASE_URL": full["DATABASE_URL"]})
		check(t, defaultsWant())
	})
}

func TestValuesAreTrimmed(t *testing.T) {
	vars := map[string]string{}
	for k, v := range full {
		vars[k] = " " + v + "\t"
	}
	onlyEnv(t, vars)
	check(t, fullWant())
}

// Migrating on boot and the log format both follow GO_ENV when they are unset.
func TestProductionDefaults(t *testing.T) {
	onlyEnv(t, map[string]string{"GO_ENV": "production", "DATABASE_URL": full["DATABASE_URL"]})
	want := defaultsWant()
	want.Env, want.AutoMigrate, want.LogFormat = "production", false, "json"
	check(t, want)
}

func TestAnUnreadableValueNamesItsVariable(t *testing.T) {
	for key, bad := range map[string]string{
		"MODULE_CACHE_BYTES": "lots", "MAX_CONCURRENT_COMPILES": "0", "AUTO_MIGRATE": "maybe",
		"MCP_ENABLED": "maybe", "DATABASE_URL": " ",
	} {
		t.Run(key, func(t *testing.T) {
			onlyEnv(t, full)
			t.Setenv(key, bad)
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), key) {
				t.Errorf("got %v, want an error naming %s", err, key)
			}
		})
	}
}
