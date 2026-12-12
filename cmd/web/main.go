package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/a-h/templ"
	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/joho/godotenv"

	"github.com/FACorreiaa/seshat/content"
	"github.com/FACorreiaa/seshat/internal/auth"
	"github.com/FACorreiaa/seshat/internal/compiler"
	"github.com/FACorreiaa/seshat/internal/config"
	"github.com/FACorreiaa/seshat/internal/executor"
	"github.com/FACorreiaa/seshat/internal/grading"
	"github.com/FACorreiaa/seshat/internal/leaderboard"
	"github.com/FACorreiaa/seshat/internal/lessons"
	"github.com/FACorreiaa/seshat/internal/mcp"
	"github.com/FACorreiaa/seshat/internal/progress"
	"github.com/FACorreiaa/seshat/internal/shared/analytics"
	"github.com/FACorreiaa/seshat/internal/shared/database"
	"github.com/FACorreiaa/seshat/internal/shared/middleware"
	"github.com/FACorreiaa/seshat/internal/validate"
	"github.com/FACorreiaa/seshat/web/assets"
	"github.com/FACorreiaa/seshat/web/landing"
	"github.com/FACorreiaa/seshat/web/shared/layout"
)

func main() {
	// os.Exit only here. Calling it from run would skip every deferred close
	// in the process, including the connection pool's.
	if err := dispatch(); err != nil {
		slog.Error("fatal", slog.Any("error", err))
		os.Exit(1)
	}
}

func dispatch() error {
	loadDotEnv()

	cfg, err := config.Load()
	if err != nil {
		return err
	}

	slog.SetDefault(newLogger(cfg))

	// Canonical links, og:url and the sitemap all need the origin the app is
	// reached at, and none of them can be built from a request: a canonical URL
	// derived from the Host header is a canonical URL an attacker can set.
	layout.SetBaseURL(cfg.BaseURL)

	// A subcommand rather than a second binary, so the image cannot apply a
	// schema built from a different commit than the application serving it.
	// In-cluster this runs as a PreSync hook with AUTO_MIGRATE=false.
	if len(os.Args) > 1 && os.Args[1] == "migrate" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		if err := database.Migrate(ctx, cfg.DatabaseURL); err != nil {
			return err
		}
		slog.Info("migrations applied")
		return nil
	}

	return run(cfg)
}

func run(cfg config.Config) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if cfg.AutoMigrate {
		if err := database.Migrate(ctx, cfg.DatabaseURL); err != nil {
			return err
		}
	}

	pool, err := database.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	// Lessons are parsed once, at startup, so a malformed lesson stops a deploy
	// instead of producing a page that fails for a reader.
	lessonFS, err := fs.Sub(content.Lessons, "lessons")
	if err != nil {
		return fmt.Errorf("lessons: %w", err)
	}
	index, err := lessons.Parse(lessonFS)
	if err != nil {
		return err
	}
	slog.Info("lessons loaded", slog.Int("count", index.Count()))

	svc := newServices(pool, cfg)
	defer func() { _ = svc.executor.Close(context.Background()) }()
	// Flushing queued events is bounded: a hung analytics endpoint must not be
	// able to hold up the process's shutdown.
	defer func() {
		flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = svc.analytics.Close(flushCtx)
	}()

	if !svc.executor.Available() {
		// A warning, not a refusal to start. Lessons still read, and static
		// checking still works; only the exercises needing output go pending.
		slog.Warn("running submissions is disabled; set COMPILER_IMAGE (see: task compiler:build)")
	}
	if !svc.validator.Available() {
		// A warning rather than a refusal to start: lessons still read fine,
		// and an operator who has not built the binary should find out from a
		// log line rather than from the app declining to boot.
		slog.Warn("exercise checking is disabled; set SWIFT_VALIDATE_BIN (see: task validate:build)")
	}

	// Expired sessions are already ignored by the lookup query; this only stops
	// the table growing without bound. Bound to the signal context so it stops
	// with the process.
	go auth.SweepExpiredSessions(ctx, svc.auth.Sessions(), slog.Default())

	// Expired access tokens are likewise already refused by their lookup; this
	// only keeps the table from growing without bound.
	go auth.SweepExpiredAPITokens(ctx, svc.tokens, slog.Default())

	srv := &http.Server{
		Addr:    cfg.ListenAddr,
		Handler: routes(cfg, pool, index, svc),

		// A header the client never finishes sending would otherwise hold a
		// connection open indefinitely.
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,

		// WriteTimeout is deliberately unset. It is a deadline on the whole
		// response, which severs a Server-Sent Events stream the moment it
		// expires — and Phase 2 streams compile output over SSE. Handlers
		// bound their own work with context deadlines instead.
	}

	errCh := make(chan error, 1)
	go func() {
		// gomaxprocs is what the runtime took from the container's CPU limit. The
		// two variables are logged because either can override it.
		procs := runtime.GOMAXPROCS(0) //nolint:forbidigo // 0 reads the value, it sets nothing
		slog.Info("listening", slog.String("addr", cfg.ListenAddr), slog.String("env", cfg.Env),
			slog.Int("gomaxprocs", procs), slog.String("gomaxprocs_env", os.Getenv("GOMAXPROCS")), slog.String("godebug_env", os.Getenv("GODEBUG")))
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		slog.Info("shutting down")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}

// services are the slices the router wires together. They are built once, by
// run, so that anything needing one outside a request — the session sweep, and
// the compile worker in a later phase — shares the instance the handlers use
// rather than constructing a second one against the same pool.
type services struct {
	auth        *auth.Service
	tokens      *auth.TokenStore
	progress    *progress.Service
	leaderboard *leaderboard.Service
	validator   *validate.Validator
	executor    *executor.Executor
	analytics   analytics.Client
}

func newServices(pool *pgxpool.Pool, cfg config.Config) *services {
	svc := &services{
		validator: validate.New(cfg.SwiftValidateBin),
		executor: executor.New(
			compiler.New(cfg.ContainerRuntime, cfg.CompilerImage),
			executor.NewMemoryCache(cfg.ModuleCacheBytes),
			cfg.MaxConcurrentCompiles,
		),
		analytics: analytics.New(cfg.PostHogAPIKey, cfg.PostHogHost, slog.Default()),
	}
	if pool != nil {
		svc.auth = auth.NewService(pool)
		svc.tokens = auth.NewTokenStore(pool)
		svc.progress = progress.New(pool)
		svc.leaderboard = leaderboard.New(pool)
	}
	return svc
}

func routes(cfg config.Config, pool *pgxpool.Pool, index *lessons.Index, svc *services) http.Handler {
	r := chi.NewRouter()

	r.Use(middleware.RequestID)
	r.Use(middleware.Logger(slog.Default()))
	r.Use(middleware.Recover)

	// Liveness sits outside every group below: a probe should not be asked for
	// a CSRF token, and it should keep answering while the rest is broken.
	r.Get("/healthz", healthz(pool))

	// Internal operator endpoint: total user count for the portfolio dashboard.
	// Guarded by METRICS_SECRET; outside every auth/CSRF group.
	r.Get("/internal/metrics", metricsHandler(pool))

	// nil pool is the routing tests, which exercise the static routes without
	// standing up a database. Building the slices against a nil pool would
	// panic on the first query rather than at construction.
	var (
		authHandler   *auth.Handler
		lessonHandler *lessons.Handler
		boardHandler  *leaderboard.Handler
		authMW        *auth.Middleware
	)
	if pool != nil {
		authMW = auth.NewMiddleware(svc.auth.Sessions(), cfg.IsProduction())
		authHandler = auth.NewHandler(svc.auth, authMW, svc.analytics, svc.tokens, cfg.BaseURL)
		lessonHandler = lessons.NewHandler(index, svc.progress, svc.validator, svc.executor, svc.analytics, cfg.IsProduction())
		boardHandler = leaderboard.NewHandler(svc.leaderboard, authMW)
	}

	// The MCP endpoint. A sibling group outside CSRF, because a client holding
	// a bearer token has no cookie to double-submit — and because accepting a
	// cookie here would make this reachable from a page in another tab, which
	// is precisely what the CSRF middleware exists to prevent everywhere else.
	//
	// Bearer authentication is not optional on it. Every tool either reads a
	// learner's progress or writes to it, so there is no public call to make.
	if pool != nil && cfg.MCPEnabled {
		// A second grading.Service, and deliberately so: it is a stateless
		// facade over the same validator, executor, progress store and
		// analytics client the browser handler wraps, so two of them cannot
		// disagree. Threading one instance through both would mean changing
		// lessons.NewHandler's signature for no behavioural gain.
		mcpServer := mcp.NewServer(
			index,
			grading.New(svc.validator, svc.executor, svc.progress, svc.analytics),
			svc.progress,
			slog.Default(),
		)
		bearer := auth.NewBearerMiddleware(svc.tokens)

		r.Group(func(r chi.Router) {
			r.Use(middleware.MaxBody(1 << 20))
			r.Use(bearer.RequireToken)
			r.Handle("/mcp", mcpServer.Handler())
		})
	}

	// The browser group. The compile API in a later phase gets its own sibling
	// group here for the same reasons.
	r.Group(func(r chi.Router) {
		r.Use(middleware.MaxBody(1 << 20))
		r.Use(middleware.CSRF(cfg.IsProduction()))
		if authMW != nil {
			// LoadUser, not RequireAuth: these routes are all public, but they
			// render differently for someone signed in.
			r.Use(authMW.LoadUser)
		}

		mountAssets(r, cfg)
		mountCrawlerRoutes(r, index)

		if lessonHandler != nil {
			// The lesson handler owns "/" too: the root renders a dashboard for
			// someone signed in and the marketing page for everyone else, and
			// deciding that needs the progress service.
			authHandler.Routes(r)
			boardHandler.Routes(r)
			lessonHandler.Routes(r)
		} else {
			// nil pool is the routing tests. Nobody can be signed in, so the
			// root is unconditionally the marketing page.
			r.Handle("GET /", templ.Handler(landing.Page(landingView(index))))
		}
	})

	return r
}

// mountCrawlerRoutes serves the two files a search engine looks for.
//
// Both are built from the in-memory lesson index rather than from a file on
// disk, so a lesson added to content/lessons is in the sitemap the moment it is
// deployed — a sitemap maintained by hand is a sitemap that goes stale, and a
// stale one is worse than none.
func mountCrawlerRoutes(r chi.Router, index *lessons.Index) {
	r.Get("/robots.txt", func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")

		body := "User-agent: *\nAllow: /\n\n" +
			// Nothing here is secret; these are simply not pages worth indexing,
			// and a crawler spending its budget on them is budget not spent on
			// lessons.
			"Disallow: /login\nDisallow: /register\n"
		if base := layout.BaseURL(); base != "" {
			body += "\nSitemap: " + base + "/sitemap.xml\n"
		}
		_, _ = io.WriteString(w, body)
	})

	r.Get("/sitemap.xml", func(w http.ResponseWriter, req *http.Request) {
		base := layout.BaseURL()
		if index == nil || base == "" {
			// Without an index there is nothing to list, and without an origin
			// every URL would be a guess. A sitemap full of wrong URLs is
			// actively harmful, so the honest answer is to serve none.
			http.Error(w, "sitemap unavailable", http.StatusNotFound)
			return
		}

		type url struct {
			Loc      string `xml:"loc"`
			Priority string `xml:"priority,omitempty"`
		}
		doc := struct {
			XMLName xml.Name `xml:"urlset"`
			NS      string   `xml:"xmlns,attr"`
			URLs    []url    `xml:"url"`
		}{NS: "http://www.sitemaps.org/schemas/sitemap/0.9"}

		doc.URLs = append(doc.URLs,
			url{Loc: base + "/", Priority: "1.0"},
			url{Loc: base + "/lessons", Priority: "0.9"},
		)
		for _, l := range index.All() {
			doc.URLs = append(doc.URLs, url{Loc: base + "/lessons/" + l.Slug, Priority: "0.8"})
		}

		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		_, _ = io.WriteString(w, xml.Header)
		if err := xml.NewEncoder(w).Encode(doc); err != nil {
			middleware.FromContext(req.Context()).Error("could not write sitemap", slog.Any("error", err))
		}
	})
}

// landingView picks the exercise the landing page runs.
//
// The page's claim is that Swift runs in the browser with no account and no
// Xcode, and the only convincing way to make that claim is to let a visitor do
// it before reading a word of prose. The lesson is chosen by slug rather than by
// position so reordering the curriculum cannot silently change the front page.
func landingView(index *lessons.Index) landing.View {
	const featured = "variables"

	// nil index is the routing tests, per the same convention as the nil pool
	// above. The page still renders; it simply makes its argument in prose.
	if index == nil {
		return landing.View{}
	}

	l, ok := index.Get(featured)
	if !ok {
		// Not fatal: the page still makes its argument in prose. A missing
		// featured lesson is worth a log line rather than a failed boot.
		slog.Warn("landing exercise unavailable", slog.String("slug", featured))
		return landing.View{}
	}
	return landing.View{Lesson: l, HasLesson: true, Tracks: index.Tracks()}
}

func mountAssets(r chi.Router, cfg config.Config) {
	var fileServer http.Handler
	var cacheControl string

	if cfg.IsProduction() {
		fileServer = http.FileServer(http.FS(assets.Assets))
		// Safe because a rebuild changes the URL: component scripts are
		// cache-busted by utils.ScriptURL, and the stylesheet is rebuilt into
		// the binary rather than edited in place.
		cacheControl = "public, max-age=31536000, immutable"
	} else {
		fileServer = http.FileServer(http.Dir(cfg.AssetDir))
		cacheControl = "no-store"
	}

	handler := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		// The vendored ESM bundles are served as modules; Go's sniffing gets
		// this right for .js already, but being explicit costs nothing.
		if strings.HasSuffix(req.URL.Path, ".js") {
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		}
		w.Header().Set("Cache-Control", cacheControl)
		fileServer.ServeHTTP(w, req)
	})

	r.Handle("GET /assets/*", http.StripPrefix("/assets/", handler))
	r.Get("/favicon.ico", func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, "/assets/brand/favicon.svg", http.StatusMovedPermanently)
	})
}

func healthz(pool *pgxpool.Pool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()

		body := map[string]string{"status": "ok", "database": "ok"}
		status := http.StatusOK

		if err := pool.Ping(ctx); err != nil {
			body["status"] = "degraded"
			body["database"] = "unreachable"
			status = http.StatusServiceUnavailable
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
}

// metricsHandler returns the total user count for the portfolio dashboard at
// facorreia.com/apps. It is guarded by METRICS_SECRET; callers must present
// the secret as a Bearer token.
func metricsHandler(pool *pgxpool.Pool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		secret := os.Getenv("METRICS_SECRET")
		if secret == "" {
			http.Error(w, "metrics endpoint not configured", http.StatusInternalServerError)
			return
		}
		presented, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !found || subtle.ConstantTimeCompare([]byte(presented), []byte(secret)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var count int64
		if err := pool.QueryRow(r.Context(), "SELECT COUNT(*) FROM users").Scan(&count); err != nil {
			http.Error(w, "query failed", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"users":%d}`, count) //nolint:errcheck
	}
}

// loadDotEnv is best-effort. In a container there is no .env file and there is
// nothing wrong with that, so a missing file is not worth a warning.
func loadDotEnv() {
	if err := godotenv.Load(); err != nil && !os.IsNotExist(err) {
		if !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(os.Stderr, "note: could not load .env: %v\n", err)
		}
	}
}

func newLogger(cfg config.Config) *slog.Logger {
	level := slog.LevelInfo
	switch strings.ToLower(cfg.LogLevel) {
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	}

	opts := &slog.HandlerOptions{Level: level}
	if cfg.LogFormat == "json" {
		return slog.New(slog.NewJSONHandler(os.Stderr, opts))
	}
	return slog.New(slog.NewTextHandler(os.Stderr, opts))
}
