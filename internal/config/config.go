// Package config loads the application's settings from the environment.
//
// There is deliberately no package-level Config variable. Everything that needs
// a setting is handed one at construction, which keeps the dependency visible in
// the signature and lets a test build a Config without touching the process
// environment.
package config

import (
	"fmt"
	"strings"
	"time"
)

type Config struct {
	// Env is "development" or "production". It is not a feature switch: it
	// decides only whether assets come from disk or the embedded FS, and
	// whether cookies are marked Secure.
	Env string

	ListenAddr        string
	MetricsListenAddr string
	BaseURL           string

	DatabaseURL string
	AutoMigrate bool

	// SwiftValidateBin is the path to the swift-validate binary that grades
	// exercises. Empty means exercise checking is unavailable — the app still
	// serves lessons, but a submission cannot be graded, which is reported as
	// such rather than silently passing.
	SwiftValidateBin string

	// ContainerRuntime and CompilerImage locate the sandbox that compiles a
	// learner's Swift. Empty CompilerImage disables running submissions: the
	// app still serves lessons and still checks them statically.
	ContainerRuntime string
	CompilerImage    string

	// ModuleCacheBytes bounds the in-process cache of compiled modules. Sized
	// in bytes rather than entries because the two Swift SDKs differ by fifty
	// times in output size.
	ModuleCacheBytes int

	// MaxConcurrentCompiles caps how many container compiles run at once.
	//
	// This is the ceiling on the most expensive thing the app does, and it is
	// what stands between a burst of traffic and a host with a hundred `swiftc`
	// processes on it. Tune to the compiler host's cores, not to the web
	// process's — the containers are where the work lands.
	MaxConcurrentCompiles int

	// PostHogAPIKey and PostHogHost configure product analytics. An empty key
	// disables capture entirely: the app runs, nothing is sent, and no
	// credential has to exist to develop against it.
	PostHogAPIKey string
	PostHogHost   string

	// MCPEnabled controls whether the MCP endpoint is mounted. On by default:
	// it is part of the product rather than an integration with something
	// else, and there is no credential whose absence could disable it the way
	// an empty PostHog key disables analytics. The flag exists so a deployment
	// that does not want a non-browser surface can close it without a rebuild.
	MCPEnabled bool

	// AssetDir is where assets are read from in development. Production ignores
	// it and serves the copies embedded in the binary.
	//
	// It is configurable rather than hardcoded because the default is relative
	// to the working directory: running the dev binary from anywhere but the
	// repository root otherwise serves no CSS at all, and does it silently.
	AssetDir string

	LogLevel  string
	LogFormat string

	ShutdownTimeout time.Duration
}

func (c Config) IsProduction() bool { return c.Env == "production" }

// Load reads the environment into a Config and fails loudly on anything it
// cannot work without. A missing DATABASE_URL is worth refusing to start over:
// the alternative is an application that boots, serves a landing page, and only
// reveals the problem when the first visitor tries to sign in.
func Load() (Config, error) {
	raw, err := readEnviron()
	if err != nil {
		return Config{}, err
	}
	c := Config{
		Env:               text(raw.Env, "development"),
		ListenAddr:        text(raw.ListenAddr, ":8090"),
		MetricsListenAddr: text(raw.MetricsListenAddr, ""),
		BaseURL:           strings.TrimSuffix(text(raw.BaseURL, "http://localhost:8090"), "/"),
		DatabaseURL:       text(raw.DatabaseURL, ""),
		AssetDir:          text(raw.AssetDir, "./web/assets"),
		SwiftValidateBin:  text(raw.SwiftValidateBin, ""),
		ContainerRuntime:  text(raw.ContainerRuntime, "docker"),
		CompilerImage:     text(raw.CompilerImage, ""),
		PostHogAPIKey:     text(raw.PostHogAPIKey, ""),
		// EU region by default: the app is operated from the EU and its
		// visitors' events have no reason to cross the Atlantic first.
		PostHogHost:     strings.TrimSuffix(text(raw.PostHogHost, "https://eu.i.posthog.com"), "/"),
		LogLevel:        text(raw.LogLevel, "info"),
		LogFormat:       text(raw.LogFormat, ""),
		ShutdownTimeout: 30 * time.Second,
	}

	cacheBytes, err := integer("MODULE_CACHE_BYTES", raw.ModuleCacheBytes, 256<<20)
	if err != nil {
		return Config{}, err
	}
	c.ModuleCacheBytes = cacheBytes

	maxCompiles, err := integer("MAX_CONCURRENT_COMPILES", raw.MaxConcurrentCompiles, 4)
	if err != nil {
		return Config{}, err
	}
	if maxCompiles < 1 {
		return Config{}, fmt.Errorf("config: MAX_CONCURRENT_COMPILES must be at least 1, got %d", maxCompiles)
	}
	c.MaxConcurrentCompiles = maxCompiles

	autoMigrate, err := boolean("AUTO_MIGRATE", raw.AutoMigrate, !c.IsProduction())
	if err != nil {
		return Config{}, err
	}
	c.AutoMigrate = autoMigrate

	mcpEnabled, err := boolean("MCP_ENABLED", raw.MCPEnabled, true)
	if err != nil {
		return Config{}, err
	}
	c.MCPEnabled = mcpEnabled

	if c.LogFormat == "" {
		// Text is readable in a terminal; JSON is what a log collector can
		// index. Defaulting by environment means neither has to be configured.
		if c.IsProduction() {
			c.LogFormat = "json"
		} else {
			c.LogFormat = "text"
		}
	}

	if c.DatabaseURL == "" {
		return Config{}, fmt.Errorf("config: DATABASE_URL is required")
	}

	return c, nil
}
