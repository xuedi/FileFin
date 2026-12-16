// Package server is the whole runtime: it boots in install mode when no config
// exists, serves the embedded Svelte frontend plus a small JSON API, and rebinds to
// the configured port once the user completes setup.
package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"filefin/internal/config"
	"filefin/internal/importer"
	"filefin/internal/logging"
	"filefin/internal/tmdb"
	"filefin/internal/transcode"
	"filefin/web"
)

// Server holds the live state shared across rebinds. cfg is nil in install mode.
type Server struct {
	mu       sync.RWMutex
	cfg      *config.Config
	sessions *sessionStore
	logins   *loginLimiter
	reload   chan struct{}

	db *sql.DB // lazily opened SQLite cache pool (nil until an admin page is entered)

	// metaMgr serializes meta.json writes (rich metadata + per-user playback state)
	// across the importer, the enricher, and the playback-state handlers, so no
	// concurrent write can drop a section.
	metaMgr *importer.Manager
	// hls is the on-the-fly transcode session manager, lazily built on first playback
	// and discarded when transcoding settings change so the new paths take effect.
	hls *transcode.Manager

	// lg is the live structured logger; logCloser closes a file output on swap. Both
	// are guarded by mu. lg is nil-safe so callers never guard.
	lg        *logging.Logger
	logCloser io.Closer

	// progress holds live copy byte counts for in-flight imports, keyed by import id.
	// It is fresher than the periodic DB mirror and read by the Progress endpoint.
	progMu      sync.Mutex
	progress    map[int64]progressEntry
	pollerStart sync.Once
	// purgeImportFolder is armed when a batch was started with "clean up everything left
	// behind"; the poller empties the import folder once that batch has drained. It is
	// deliberately in-memory: a restart mid-batch drops the wish rather than deleting
	// files nobody is waiting on any more.
	purgeArmed atomic.Bool

	// optimizer orchestration. reconfigOpt nudges the supervisor to re-read the mode and
	// relaunch its agents; optPercent holds live encode percents (fresher than the DB
	// mirror) keyed by optimize-task id.
	optimizeStart sync.Once
	reconfigOpt   chan struct{}
	optMu         sync.Mutex
	optPercent    map[int64]int

	// enrichStart guards the single OMDb enrichment agent goroutine.
	enrichStart sync.Once

	// thumbnailStart guards the single thumbnail agent goroutine.
	thumbnailStart sync.Once

	// probeStart guards the single format-probe agent goroutine.
	probeStart sync.Once

	// peopleStart guards the single TMDb people agent goroutine; newTMDb builds its client
	// from the configured key (a test points it at a fake TMDb).
	peopleStart sync.Once
	newTMDb     func(key string) *tmdb.Client

	// tmdbStart guards the single TMDb matching agent goroutine.
	tmdbStart sync.Once

	// The day's budget of OMDb lookups spent on snapshots of items already matched (see
	// merge.go), and the guard that keeps one library-wide re-apply of the metadata rules
	// running at a time, with a flag asking for one more pass when the rules change mid-way.
	omdbBudgetMu   sync.Mutex
	omdbBudgetDay  string
	omdbBudgetUsed int
	reapplying     atomic.Bool
	reapplyAgain   atomic.Bool

	// backfillMu serializes the version-gated cache backfill. ensureDB runs on every request,
	// so without it a burst of concurrent first requests each start the whole pass before any
	// of them stamps the new version - on a large library, the same walk several times over.
	backfillMu sync.Mutex

	// discovery orchestration. The supervisor (optimizer pattern) re-arms its ticker on a
	// reconfigDisc signal when the interval setting changes. maintMu serializes the cache
	// mutations of a discovery tick against a full rebuild so the two never overlap;
	// sweepJob is the guard that skips a tick while the previous sweep is still going;
	// discLastSweep records the last completed sweep time (unix seconds) for the dashboard;
	// discNextRun is when the next scheduled sweep is due (unix seconds, 0 when discovery is
	// off) for the System tab.
	discoveryStart sync.Once
	reconfigDisc   chan struct{}
	maintMu        sync.Mutex
	discMu         sync.Mutex
	discLastSweep  int64
	discNextRun    int64

	// plexStaging/jellyfinStaging each track a single in-flight library staging job's
	// live progress (one job at a time per source, like the optimizer percent map). The
	// frontend polls them.
	plexStaging     stagingTracker
	jellyfinStaging stagingTracker

	// rebuildJob tracks a single in-flight cache rebuild's progress (one at a time), polled
	// by the maintenance page so a large rebuild shows a progress bar instead of a hung POST.
	rebuildJob rebuildTracker

	// drains give each work queue a denominator, turning "23 items pending" into a run with
	// a beginning and an end for the Progress page (see activity.go).
	drains *drainTracker

	// sweepJob owns the one health sweep that may run at a time - the timer's rolling batch
	// or an admin's forced walk of the whole library - both as the guard between them and as
	// the live progress the Progress page polls.
	sweepJob sweepTracker
}

func New() *Server {
	return &Server{
		sessions:     newSessionStore(),
		logins:       newLoginLimiter(),
		reload:       make(chan struct{}, 1),
		progress:     map[int64]progressEntry{},
		metaMgr:      importer.NewManager(),
		reconfigOpt:  make(chan struct{}, 1),
		optPercent:   map[int64]int{},
		drains:       newDrainTracker(),
		reconfigDisc: make(chan struct{}, 1),
		newTMDb:      tmdb.New,
	}
}

// logger returns the live logger under lock (nil-safe for callers).
func (s *Server) logger() *logging.Logger {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.lg
}

// configureLogger builds or live-reconfigures the logger from cfg (nil => defaults of
// info/STDOUT). A bad output keeps the current destination and only applies the level,
// so a typo in Settings never silences the app.
func (s *Server) configureLogger(cfg *config.Config) {
	level, output := "", ""
	if cfg != nil {
		level, output = cfg.LogLevel, cfg.LogOutput
	}
	lvl, err := logging.ParseLevel(level)
	if err != nil {
		lvl = logging.Info
	}
	w, closer, outErr := logging.ResolveOutput(output)
	if outErr != nil {
		s.mu.Lock()
		if s.lg == nil {
			lg, c, _ := logging.Open("", "") // stdout/info bootstrap
			s.lg, s.logCloser = lg, c
		}
		s.lg.SetLevel(lvl)
		s.mu.Unlock()
		s.logger().For(logging.Backend).Error("log output unavailable, keeping current destination",
			logging.Fields{"output": output, "error": outErr.Error()})
		return
	}
	s.mu.Lock()
	old := s.logCloser
	if s.lg == nil {
		s.lg = logging.New(lvl, w)
	} else {
		s.lg.SetLevel(lvl)
		s.lg.SetOutput(w)
	}
	s.logCloser = closer
	s.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
}

// Run serves until the process is stopped. After install (or any config change) the
// reload signal makes it shut the current listener and rebind with the new config,
// which is how the chosen port takes effect without a restart.
func Run() error {
	s := New()
	s.startPoller()
	for {
		var cfg *config.Config
		if config.Exists() {
			c, err := config.Load()
			if err != nil {
				return err
			}
			cfg = c
		}
		s.mu.Lock()
		s.cfg = cfg
		s.mu.Unlock()
		s.configureLogger(cfg)
		s.startOptimizer()
		s.startEnrichAgent()
		s.startThumbnailAgent()
		s.startProbeAgent()
		s.startPeopleAgent()
		s.startTMDbAgent()
		s.startDiscovery()
		s.signalReconfigOpt()
		s.signalReconfigDisc()

		port := config.DefaultPort
		addr := ":" + strconv.Itoa(port)
		mode := "install"
		if cfg != nil {
			port, addr = cfg.Port, cfg.Bind()
			if cfg.SetupComplete() {
				mode = "app"
			}
		}
		srv := &http.Server{
			Addr:    addr,
			Handler: s.handler(),
			// ReadHeaderTimeout bounds a slow-header (Slowloris) client; IdleTimeout reclaims
			// kept-alive connections. ReadTimeout/WriteTimeout are left at 0 on purpose so a
			// large multipart upload or a long HLS/ServeContent video response is never
			// truncated mid-stream.
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       120 * time.Second,
			MaxHeaderBytes:    1 << 20,
		}
		errCh := make(chan error, 1)
		go func() { errCh <- srv.ListenAndServe() }()
		s.logger().For(logging.Backend).Info(
			fmt.Sprintf("serving on http://localhost:%d", port),
			logging.Fields{"port": port, "mode": mode})
		if mode == "install" && cfg != nil {
			for _, u := range SetupURLs(cfg) {
				s.logger().For(logging.Backend).Info("setup required: open the install page in a browser",
					logging.Fields{"url": u})
			}
		}

		select {
		case err := <-errCh:
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				return err
			}
		case <-s.reload:
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = srv.Shutdown(ctx)
			cancel()
		}
	}
}

// handler builds the routes for the current mode. /api/state is always present; the
// token-gated install routes are mounted only while setup is pending, and disappear (404)
// once complete; the authenticated app routes mount only once setup is complete.
func (s *Server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/state", s.handleState)

	s.mu.RLock()
	complete := s.cfg != nil && s.cfg.SetupComplete()
	s.mu.RUnlock()
	if !complete {
		mux.HandleFunc("POST /api/install", s.handleInstall)
		mux.HandleFunc("GET /api/install/browse", s.handleBrowse)
	}
	if complete {
		mux.HandleFunc("POST /api/login", s.handleLogin)
		mux.HandleFunc("POST /api/logout", s.handleLogout)
		mux.Handle("GET /api/me", s.auth(s.handleMe))
		mux.Handle("POST /api/profile/mdl", s.auth(s.handleMDLProfile))
		mux.Handle("POST /api/mdl/preview", s.auth(s.handleMDLPreview))
		mux.Handle("POST /api/mdl/apply", s.auth(s.handleMDLApply))
		mux.Handle("POST /api/profile/mal", s.auth(s.handleMALProfile))
		mux.Handle("POST /api/mal/preview", s.auth(s.handleMALPreview))
		mux.Handle("POST /api/mal/apply", s.auth(s.handleMALApply))
		mux.Handle("GET /api/profile/tokens", s.auth(s.handleListTokens))
		mux.Handle("POST /api/profile/tokens", s.auth(s.handleCreateToken))
		mux.Handle("DELETE /api/profile/tokens/{id}", s.auth(s.handleRevokeToken))
		mux.Handle("GET /api/categories", s.auth(s.handleListCategories))

		// End-user library, detail, status, and playback.
		mux.Handle("GET /api/home", s.auth(s.handleHome))
		mux.Handle("GET /api/search", s.auth(s.handleSearch))
		mux.Handle("GET /api/tags", s.auth(s.handleListTags))
		mux.Handle("GET /api/category/{id}/media", s.auth(s.handleCategoryMedia))
		mux.Handle("GET /api/media/{id}", s.auth(s.handleMediaDetail))
		mux.Handle("GET /api/media/{id}/poster", s.auth(s.handlePoster))
		mux.Handle("GET /api/people/{id}/photo", s.auth(s.handlePersonPhoto))
		mux.Handle("POST /api/media/{id}/favorite", s.auth(s.handleFavorite))
		mux.Handle("POST /api/media/{id}/rating", s.auth(s.handleRating))
		mux.Handle("POST /api/media/{id}/subtitle", s.auth(s.handleSubtitlePref))
		mux.Handle("POST /api/media/{id}/progress", s.auth(s.handleProgress))
		mux.Handle("DELETE /api/media/{id}/progress", s.auth(s.handleClearProgress))
		mux.Handle("POST /api/media/{id}/watched", s.auth(s.handleSetWatched))
		mux.Handle("DELETE /api/media/{id}/watched", s.auth(s.handleClearWatched))
		mux.Handle("GET /api/media/{id}/file/{n}", s.auth(s.handleStream))
		mux.Handle("GET /api/media/{id}/file/{n}/hls/index.m3u8", s.auth(s.handleHLSPlaylist))
		mux.Handle("GET /api/media/{id}/file/{n}/hls/{seg}", s.auth(s.handleHLSSegment))
		mux.Handle("GET /api/media/{id}/file/{n}/sub/{k}", s.auth(s.handleSubtitle))
		mux.Handle("GET /api/admin/categories", s.admin(s.handleListCategories))
		mux.Handle("POST /api/admin/categories", s.admin(s.handleCreateCategory))
		mux.Handle("POST /api/admin/categories/reorder", s.admin(s.handleReorderCategories))
		mux.Handle("GET /api/admin/categories/{name}", s.admin(s.handleCategoryDetail))
		mux.Handle("PUT /api/admin/categories/{name}", s.admin(s.handleUpdateCategory))
		mux.Handle("DELETE /api/admin/categories/{name}", s.admin(s.handleDeleteCategory))
		mux.Handle("GET /api/admin/browse", s.admin(s.handleAdminBrowse))
		mux.Handle("GET /api/admin/summary", s.admin(s.handleSummary))
		mux.Handle("GET /api/admin/tasks", s.admin(s.handleTaskBacklog))
		mux.Handle("GET /api/admin/stats", s.admin(s.handleStats))
		mux.Handle("GET /api/admin/users", s.admin(s.handleListUsers))
		mux.Handle("POST /api/admin/users", s.admin(s.handleCreateUser))
		mux.Handle("PUT /api/admin/users/{id}", s.admin(s.handleUpdateUser))
		mux.Handle("POST /api/admin/import/upload/begin", s.admin(s.handleUploadBegin))
		mux.Handle("POST /api/admin/import/upload/file", s.admin(s.handleUploadFile))
		mux.Handle("POST /api/admin/import/upload/assess", s.admin(s.handleUploadAssess))
		mux.Handle("GET /api/admin/settings", s.admin(s.handleGetSettings))
		mux.Handle("POST /api/admin/settings/format", s.admin(s.handleSetFormat))
		mux.Handle("POST /api/admin/settings/import-folder", s.admin(s.handleSetImportFolder))
		mux.Handle("POST /api/admin/settings/omdb-key", s.admin(s.handleSetOMDBKey))
		mux.Handle("POST /api/admin/settings/tmdb-key", s.admin(s.handleSetTMDBKey))
		mux.Handle("POST /api/admin/settings/logging", s.admin(s.handleSetLogging))
		mux.Handle("POST /api/admin/settings/transcoding", s.admin(s.handleSetTranscoding))
		mux.Handle("POST /api/admin/settings/subtitle-language", s.admin(s.handleSetSubtitleLanguage))
		mux.Handle("POST /api/admin/settings/optimizer", s.admin(s.handleSetOptimizer))
		mux.Handle("POST /api/admin/settings/discovery", s.admin(s.handleSetDiscovery))
		mux.Handle("GET /api/admin/health", s.admin(s.handleHealth))
		mux.Handle("POST /api/admin/discovery/run", s.admin(s.handleRunDiscovery))
		mux.Handle("POST /api/admin/discovery/sweep", s.admin(s.handleFullSweep))
		mux.Handle("GET /api/admin/discovery/sweep/progress", s.admin(s.handleFullSweepProgress))
		mux.Handle("GET /api/admin/activity", s.admin(s.handleActivity))
		mux.Handle("GET /api/admin/optimize/active", s.admin(s.handleActiveOptimize))
		mux.Handle("POST /api/admin/optimize/scan", s.admin(s.handleOptimizeScan))
		mux.Handle("GET /api/admin/enrich/active", s.admin(s.handleActiveEnrich))
		mux.Handle("POST /api/admin/enrich/scan", s.admin(s.handleEnrichScan))
		mux.Handle("GET /api/admin/unmatched", s.admin(s.handleUnmatched))
		mux.Handle("GET /api/admin/misfiled", s.admin(s.handleMisfiled))
		mux.Handle("GET /api/admin/misnamed", s.admin(s.handleMisnamed))
		mux.Handle("POST /api/admin/media/{id}/rename", s.admin(s.handleRename))
		mux.Handle("DELETE /api/admin/media/{id}", s.admin(s.handleDeleteMedia))
		mux.Handle("POST /api/admin/media/{id}/subtitles", s.admin(s.handleRepairSubtitles))
		mux.Handle("GET /api/admin/media/{id}/meta", s.admin(s.handleMetaEdit))
		mux.Handle("POST /api/admin/media/{id}/meta", s.admin(s.handleSaveMeta))
		mux.Handle("POST /api/admin/media/{id}/poster", s.admin(s.handleUploadPoster))
		mux.Handle("POST /api/admin/media/{id}/tags", s.admin(s.handleSetMediaTags))
		mux.Handle("GET /api/admin/tags", s.admin(s.handleAdminTags))
		mux.Handle("PUT /api/admin/tags/{tag}", s.admin(s.handleRenameTag))
		mux.Handle("DELETE /api/admin/tags/{tag}", s.admin(s.handleDeleteTag))
		mux.Handle("GET /api/admin/media/{id}/match", s.admin(s.handleMatchContext))
		mux.Handle("POST /api/admin/media/{id}/omdb-search", s.admin(s.handleOmdbSearch))
		mux.Handle("POST /api/admin/media/{id}/match", s.admin(s.handleApplyMatch))
		mux.Handle("GET /api/admin/omdb/poster/{imdbId}", s.admin(s.handleOmdbPoster))
		mux.Handle("GET /api/admin/thumbnail/active", s.admin(s.handleActiveThumbnail))
		mux.Handle("POST /api/admin/thumbnail/scan", s.admin(s.handleThumbnailScan))
		mux.Handle("GET /api/admin/probe/active", s.admin(s.handleActiveProbe))
		mux.Handle("POST /api/admin/probe/scan", s.admin(s.handleProbeScan))
		mux.Handle("GET /api/admin/people/active", s.admin(s.handleActivePeople))
		mux.Handle("POST /api/admin/people/scan", s.admin(s.handlePeopleScan))
		mux.Handle("GET /api/admin/tmdb/active", s.admin(s.handleActiveTMDb))
		mux.Handle("POST /api/admin/tmdb/scan", s.admin(s.handleTMDbScan))
		mux.Handle("GET /api/admin/tmdb/poster", s.admin(s.handleTMDbPoster))
		mux.Handle("GET /api/admin/conflicts", s.admin(s.handleConflicts))
		mux.Handle("GET /api/admin/media/{id}/merge", s.admin(s.handleMergeView))
		mux.Handle("POST /api/admin/media/{id}/merge", s.admin(s.handleApplyMerge))
		mux.Handle("POST /api/admin/media/{id}/tmdb-search", s.admin(s.handleTMDbSearch))
		mux.Handle("POST /api/admin/media/{id}/tmdb-match", s.admin(s.handleApplyTMDbMatch))
		mux.Handle("DELETE /api/admin/settings/metadata-rules/{field}", s.admin(s.handleDeleteRule))
		mux.Handle("POST /api/admin/rebuild", s.admin(s.handleRebuild))
		mux.Handle("GET /api/admin/rebuild/progress", s.admin(s.handleRebuildProgress))
		mux.Handle("GET /api/admin/import/folder", s.admin(s.handleImportFolder))
		mux.Handle("GET /api/admin/import/folder/{id}/duplicate", s.admin(s.handleImportFolderDuplicate))
		mux.Handle("DELETE /api/admin/import/folder/{id}", s.admin(s.handleDeleteImportSource))
		mux.Handle("POST /api/admin/import/folder/start", s.admin(s.handleImportFolderStart))
		mux.Handle("GET /api/admin/import/shows", s.admin(s.handleImportShows))
		mux.Handle("POST /api/admin/import/season/plan", s.admin(s.handleSeasonPlan))
		mux.Handle("POST /api/admin/imports/season", s.admin(s.handleApplySeason))
		mux.Handle("GET /api/admin/import/plex/default", s.admin(s.handlePlexDefault))
		mux.Handle("POST /api/admin/import/plex/check", s.admin(s.handlePlexCheck))
		mux.Handle("POST /api/admin/import/plex/resolve", s.admin(s.handlePlexResolve))
		mux.Handle("POST /api/admin/import/plex/prepare", s.admin(s.handlePlexPrepare))
		mux.Handle("GET /api/admin/import/plex/progress", s.admin(s.handlePlexProgress))
		mux.Handle("POST /api/admin/import/jellyfin/prepare", s.admin(s.handleJellyfinPrepare))
		mux.Handle("GET /api/admin/import/jellyfin/progress", s.admin(s.handleJellyfinProgress))
		mux.Handle("POST /api/admin/import/start", s.admin(s.handleStartImport))
		mux.Handle("GET /api/admin/imports", s.admin(s.handleListImports))
		mux.Handle("GET /api/admin/imports/active", s.admin(s.handleActiveImports))
		mux.Handle("GET /api/admin/imports/{id}/duplicate", s.admin(s.handleImportRowDuplicate))
		mux.Handle("PUT /api/admin/imports/{id}", s.admin(s.handleUpdateImport))
		mux.Handle("DELETE /api/admin/imports/{id}", s.admin(s.handleDeleteImport))
	}
	mux.Handle("/", s.spa())
	return securityHeaders(mux)
}

// contentSecurityPolicy is strict - no unsafe-inline - because the bundled Svelte app ships
// only external hashed script/style assets and the source has no inline styles. blob: is
// allowed for media and workers so hls.js playback works; HSTS is intentionally omitted, as
// it belongs at the TLS edge (Caddy).
const contentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self'; " +
	"img-src 'self'; media-src 'self' blob:; connect-src 'self'; worker-src blob:; " +
	"font-src 'self'; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'"

// securityHeaders wraps the mux with a baseline set of hardening response headers applied
// to every route. media/subtitle/HLS handlers set accurate explicit Content-Types, so
// nosniff does not break playback.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		next.ServeHTTP(w, r)
	})
}

// spa serves the embedded frontend, falling back to index.html for client routes.
func (s *Server) spa() http.Handler {
	sub, err := fs.Sub(web.Dist, "dist")
	if err != nil {
		panic(err)
	}
	fileServer := http.FileServer(http.FS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if name == "" {
			name = "index.html"
		}
		if f, err := sub.Open(name); err == nil {
			_ = f.Close()
			fileServer.ServeHTTP(w, r)
			return
		}
		data, err := fs.ReadFile(sub, "index.html")
		if err != nil {
			http.Error(w, "frontend not built", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(data)
	})
}

// bestEffort logs and swallows the error of a deliberately best-effort write: a cache
// mirror of the config (the source of truth) or a throttled progress update. These never
// gate whether work happens, so a failure is noted at debug level and never surfaced. The
// named helper makes that intent greppable instead of a bare "_ = db.X(...)".
func (s *Server) bestEffort(err error, what string) {
	if err == nil {
		return
	}
	s.logger().For(logging.Backend).Debug("best-effort "+what+" failed", logging.Fields{"error": err.Error()})
}

// maxBodyBytes caps a decoded JSON request body. The admin API takes only small JSON
// payloads, so a generous 1 MiB ceiling guards a public server against a giant body
// without rejecting anything legitimate. (File uploads use their own streaming path.)
const maxBodyBytes = 1 << 20

// decodeJSON reads and decodes a JSON request body into T, capping the body size so a
// hostile client cannot stream an unbounded body into memory. A decode error is the
// caller's cue to reply 400; any field-level validation happens on the returned value.
func decodeJSON[T any](w http.ResponseWriter, r *http.Request) (T, error) {
	var v T
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	err := json.NewDecoder(r.Body).Decode(&v)
	return v, err
}

// scanResult is the response of the enrich/optimize/thumbnail scan endpoints: how many
// candidates the scan found and how many tasks are now pending.
type scanResult struct {
	Candidates int `json:"candidates"`
	Pending    int `json:"pending"`
}

// queueStatus is the response of the enrich/optimize/thumbnail "active" endpoints: the
// in-flight jobs and the count still waiting. T is the queue's active-row type.
type queueStatus[T any] struct {
	Active  []T `json:"active"`
	Pending int `json:"pending"`
}

// authResult is the response of login and /me: the authenticated user and its flags.
type authResult struct {
	User        string `json:"user"`
	Admin       bool   `json:"admin"`
	Alias       string `json:"alias"`
	MDLUsername string `json:"mdlUsername"`
	MALUsername string `json:"malUsername"`
}

// authResultOf builds the auth view for a user.
func authResultOf(user string, u config.User) authResult {
	return authResult{
		User: user, Admin: u.Admin, Alias: u.Alias,
		MDLUsername: u.MDLUsername, MALUsername: u.MALUsername,
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
