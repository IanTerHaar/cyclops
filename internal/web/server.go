// Package web serves the JSON API and the embedded UI.
package web

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/IanTerHaar/cyclops/internal/auth"
	"github.com/IanTerHaar/cyclops/internal/docker"
	"github.com/IanTerHaar/cyclops/internal/scheduler"
	"github.com/IanTerHaar/cyclops/internal/store"
)

//go:embed static
var staticFiles embed.FS

// CSRFHeader must be present on every request that changes data.
const CSRFHeader = "X-Cyclops"

const (
	maxBodyBytes      = 64 << 10
	maxNameLen        = 100
	maxContainers     = 100
	maxStopTimeoutSec = 3600
	previewCount      = 5
)

// Docker container names: Docker's own rule.
var containerNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]+$`)

// Docker is what the web server needs from the Docker client.
type Docker interface {
	docker.Restarter
	Ping(ctx context.Context) error
}

// Server holds the handlers' dependencies.
type Server struct {
	store   *store.Store
	sched   *scheduler.Scheduler
	docker  Docker
	auth    *auth.Auth
	log     *slog.Logger
	version string
	now     func() time.Time
}

// New creates a Server.
func New(st *store.Store, sched *scheduler.Scheduler, d Docker, a *auth.Auth, log *slog.Logger, version string) *Server {
	if log == nil {
		log = slog.Default()
	}
	return &Server{store: st, sched: sched, docker: d, auth: a, log: log, version: version, now: time.Now}
}

// Handler returns the server's routes.
func (s *Server) Handler() http.Handler {
	static, _ := fs.Sub(staticFiles, "static")

	app := http.NewServeMux()
	app.HandleFunc("GET /{$}", s.page(static, "index.html"))
	app.HandleFunc("GET /api/me", s.me)
	app.HandleFunc("GET /api/containers", s.listContainers)
	app.HandleFunc("GET /api/schedules", s.listSchedules)
	app.HandleFunc("POST /api/schedules", s.createSchedule)
	app.HandleFunc("GET /api/schedules/{id}", s.getSchedule)
	app.HandleFunc("PUT /api/schedules/{id}", s.updateSchedule)
	app.HandleFunc("DELETE /api/schedules/{id}", s.deleteSchedule)
	app.HandleFunc("POST /api/schedules/{id}/run", s.runSchedule)
	app.HandleFunc("GET /api/schedules/{id}/runs", s.listRuns)
	app.HandleFunc("POST /api/cron/preview", s.previewCron)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("GET /login", s.loginPage(static))
	mux.Handle("POST /login", RequireCSRF(s.auth.LoginHandler()))
	mux.Handle("POST /logout", RequireCSRF(s.auth.LogoutHandler()))
	mux.Handle("GET /static/", http.StripPrefix("/static/", noDirListing(http.FileServerFS(static))))
	mux.Handle("/", s.auth.Middleware(RequireCSRF(app)))
	return securityHeaders(mux)
}

// RequireCSRF rejects requests that change data unless they carry the
// X-Cyclops header and a JSON content type. A cross-site form or image
// cannot set either without a CORS preflight, which Cyclops never allows.
func RequireCSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}
		if r.Header.Get(CSRFHeader) == "" {
			writeError(w, http.StatusForbidden, "missing "+CSRFHeader+" header")
			return
		}
		mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if mt != "application/json" {
			writeError(w, http.StatusUnsupportedMediaType, "content type must be application/json")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

func noDirListing(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "" || strings.HasSuffix(r.URL.Path, "/") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) page(static fs.FS, name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		b, err := fs.ReadFile(static, name)
		if err != nil {
			http.Error(w, "page missing", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(b)
	}
}

func (s *Server) loginPage(static fs.FS) http.HandlerFunc {
	serve := s.page(static, "login.html")
	return func(w http.ResponseWriter, r *http.Request) {
		if s.auth.Authenticated(r) {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		serve(w, r)
	}
}

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	if err := s.docker.Ping(ctx); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "docker unreachable"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	tz := s.sched.Location().String()
	if tz == "Local" {
		tz = "" // not an IANA name; the UI falls back to the browser's zone
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"username":    s.auth.Username(),
		"authEnabled": !s.auth.Disabled(),
		"timezone":    tz,
		"version":     s.version,
	})
}

func (s *Server) listContainers(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	list, err := s.docker.ListContainers(ctx)
	if err != nil {
		s.log.Error("list containers", "err", err)
		writeError(w, http.StatusBadGateway, "could not list containers: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// scheduleView is a schedule as the API returns it.
type scheduleView struct {
	store.Schedule
	NextRun *time.Time  `json:"nextRun"`
	Running bool        `json:"running"`
	LastRun *runSummary `json:"lastRun"`
}

type runSummary struct {
	StartedAt  time.Time     `json:"startedAt"`
	FinishedAt time.Time     `json:"finishedAt"`
	Trigger    store.Trigger `json:"trigger"`
	OK         bool          `json:"ok"`
	Failed     int           `json:"failed"`
	Total      int           `json:"total"`
}

func (s *Server) view(sch store.Schedule) scheduleView {
	v := scheduleView{Schedule: sch, Running: s.sched.Running(sch.ID)}
	if next := s.sched.Next(sch.ID); !next.IsZero() {
		v.NextRun = &next
	}
	if run, ok := s.store.LastRun(sch.ID); ok {
		sum := runSummary{StartedAt: run.StartedAt, FinishedAt: run.FinishedAt, Trigger: run.Trigger, OK: run.OK(), Total: len(run.Results)}
		for _, res := range run.Results {
			if !res.OK {
				sum.Failed++
			}
		}
		v.LastRun = &sum
	}
	return v
}

func (s *Server) listSchedules(w http.ResponseWriter, r *http.Request) {
	list := s.store.ListSchedules()
	out := make([]scheduleView, len(list))
	for i, sch := range list {
		out[i] = s.view(sch)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) getSchedule(w http.ResponseWriter, r *http.Request) {
	sch, err := s.store.GetSchedule(r.PathValue("id"))
	if err != nil {
		s.storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.view(sch))
}

// scheduleInput is the body of POST and PUT /api/schedules.
// Enabled and StopTimeoutSec are optional: on create they default to true
// and 10 seconds; on update a missing value keeps the current one.
type scheduleInput struct {
	Name           string   `json:"name"`
	Cron           string   `json:"cron"`
	Containers     []string `json:"containers"`
	Enabled        *bool    `json:"enabled"`
	StopTimeoutSec *int     `json:"stopTimeoutSec"`
}

func (s *Server) createSchedule(w http.ResponseWriter, r *http.Request) {
	var in scheduleInput
	if !readJSON(w, r, &in) {
		return
	}
	sch := store.Schedule{Enabled: true, StopTimeoutSec: int(scheduler.DefaultStopTimeout / time.Second)}
	if msg := s.apply(r.Context(), &sch, in); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	created, err := s.store.CreateSchedule(sch)
	if err != nil {
		s.storeError(w, err)
		return
	}
	if err := s.sched.Add(created); err != nil {
		s.log.Error("register schedule", "schedule", created.Name, "err", err)
	}
	s.log.Info("schedule created", "schedule", created.Name, "id", created.ID)
	writeJSON(w, http.StatusCreated, s.view(created))
}

func (s *Server) updateSchedule(w http.ResponseWriter, r *http.Request) {
	sch, err := s.store.GetSchedule(r.PathValue("id"))
	if err != nil {
		s.storeError(w, err)
		return
	}
	var in scheduleInput
	if !readJSON(w, r, &in) {
		return
	}
	if msg := s.apply(r.Context(), &sch, in); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	updated, err := s.store.UpdateSchedule(sch)
	if err != nil {
		s.storeError(w, err)
		return
	}
	if err := s.sched.Update(updated); err != nil {
		s.log.Error("register schedule", "schedule", updated.Name, "err", err)
	}
	s.log.Info("schedule updated", "schedule", updated.Name, "id", updated.ID, "enabled", updated.Enabled)
	writeJSON(w, http.StatusOK, s.view(updated))
}

func (s *Server) deleteSchedule(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.store.DeleteSchedule(id); err != nil {
		s.storeError(w, err)
		return
	}
	s.sched.Remove(id)
	s.log.Info("schedule deleted", "id", id)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) runSchedule(w http.ResponseWriter, r *http.Request) {
	err := s.sched.RunNow(r.PathValue("id"))
	switch {
	case errors.Is(err, scheduler.ErrRunning):
		writeError(w, http.StatusConflict, "this schedule is already running")
	case err != nil:
		s.storeError(w, err)
	default:
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "started"})
	}
}

func (s *Server) listRuns(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.store.GetSchedule(id); err != nil {
		s.storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.store.Runs(id))
}

func (s *Server) previewCron(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Expr string `json:"expr"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	resp := struct {
		Valid    bool        `json:"valid"`
		Error    string      `json:"error,omitempty"`
		Next     []time.Time `json:"next"`
		Timezone string      `json:"timezone"`
	}{Next: []time.Time{}, Timezone: s.sched.Location().String()}
	next, err := scheduler.NextRuns(strings.TrimSpace(in.Expr), s.now(), previewCount, s.sched.Location())
	if err != nil {
		resp.Error = err.Error()
	} else {
		resp.Valid, resp.Next = true, next
	}
	writeJSON(w, http.StatusOK, resp)
}

// apply checks in and copies it onto sch. It returns a message for the
// user if something is wrong.
func (s *Server) apply(ctx context.Context, sch *store.Schedule, in scheduleInput) string {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return "name is required"
	}
	if len(name) > maxNameLen {
		return fmt.Sprintf("name is longer than %d characters", maxNameLen)
	}
	expr := strings.TrimSpace(in.Cron)
	if err := scheduler.Validate(expr); err != nil {
		return "invalid cron expression: " + err.Error()
	}

	containers := make([]string, 0, len(in.Containers))
	seen := map[string]bool{}
	for _, c := range in.Containers {
		c = strings.TrimPrefix(strings.TrimSpace(c), "/")
		if c == "" || seen[c] {
			continue
		}
		if !containerNameRe.MatchString(c) {
			return fmt.Sprintf("%q is not a valid container name", c)
		}
		seen[c] = true
		containers = append(containers, c)
	}
	if len(containers) == 0 {
		return "pick at least one container"
	}
	if len(containers) > maxContainers {
		return fmt.Sprintf("a schedule can restart at most %d containers", maxContainers)
	}
	if self := s.selfName(ctx); self != "" && seen[self] {
		return fmt.Sprintf("%q is the Cyclops container itself; restarting it would stop the run partway through", self)
	}

	if in.StopTimeoutSec != nil {
		if *in.StopTimeoutSec < 0 || *in.StopTimeoutSec > maxStopTimeoutSec {
			return fmt.Sprintf("stop timeout must be between 0 and %d seconds", maxStopTimeoutSec)
		}
		sch.StopTimeoutSec = *in.StopTimeoutSec
	}
	if in.Enabled != nil {
		sch.Enabled = *in.Enabled
	}
	sch.Name, sch.Cron, sch.Containers = name, expr, containers
	return ""
}

// selfName is the name of the container Cyclops runs in, or "" if it is
// not in a container or Docker cannot be reached. Restart refuses to
// restart it either way; this check only gives a clearer error up front.
func (s *Server) selfName(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	list, err := s.docker.ListContainers(ctx)
	if err != nil {
		s.log.Warn("could not list containers to check for self", "err", err)
		return ""
	}
	for _, c := range list {
		if c.Self {
			return c.Name
		}
	}
	return ""
}

func (s *Server) storeError(w http.ResponseWriter, err error) {
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "schedule not found")
		return
	}
	s.log.Error("store", "err", err)
	writeError(w, http.StatusInternalServerError, "could not save: "+err.Error())
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes)).Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
