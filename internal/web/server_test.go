package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/IanTerHaar/cyclops/internal/auth"
	"github.com/IanTerHaar/cyclops/internal/docker"
	"github.com/IanTerHaar/cyclops/internal/scheduler"
	"github.com/IanTerHaar/cyclops/internal/store"
)

type fakeDocker struct {
	mu       sync.Mutex
	pingErr  error
	list     []docker.Container
	restarts []string
}

func (f *fakeDocker) Ping(context.Context) error { return f.pingErr }
func (f *fakeDocker) ListContainers(context.Context) ([]docker.Container, error) {
	return f.list, nil
}
func (f *fakeDocker) Restart(_ context.Context, name string, _ time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restarts = append(f.restarts, name)
	if _, ok := docker.FindByName(f.list, name); !ok {
		return docker.ErrNotFound
	}
	return nil
}

type env struct {
	t      *testing.T
	srv    *httptest.Server
	client *http.Client
	docker *fakeDocker
	store  *store.Store
	sched  *scheduler.Scheduler
}

func newEnv(t *testing.T, authDisabled bool) *env {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := store.Open(filepath.Join(t.TempDir(), "cyclops.json"))
	if err != nil {
		t.Fatal(err)
	}
	fd := &fakeDocker{list: []docker.Container{
		{ID: "aaa", Name: "web", Image: "nginx", State: "running"},
		{ID: "bbb", Name: "db", Image: "postgres", State: "running"},
		{ID: "ccc", Name: "cyclops", Image: "cyclops", State: "running", Self: true},
	}}
	sched := scheduler.New(st, fd, time.UTC, log)
	a, err := auth.New(auth.Options{Disabled: authDisabled, Username: "admin", Password: "pw",
		Secret: []byte(strings.Repeat("k", 32)), Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(st, sched, fd, a, log, "test").Handler())
	t.Cleanup(func() {
		srv.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		sched.Stop(ctx)
	})
	c := srv.Client()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &env{t: t, srv: srv, client: c, docker: fd, store: st, sched: sched}
}

// do sends a request with the CSRF header and JSON content type, plus cookie if non-nil.
func (e *env) do(method, path, body string, cookie *http.Cookie) *http.Response {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.srv.URL+path, strings.NewReader(body))
	req.Header.Set("X-Cyclops", "1")
	req.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	res, err := e.client.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { _ = res.Body.Close() })
	return res
}

func (e *env) login() *http.Cookie {
	e.t.Helper()
	res := e.do("POST", "/login", `{"username":"admin","password":"pw"}`, nil)
	if res.StatusCode != http.StatusNoContent {
		e.t.Fatalf("login: %d", res.StatusCode)
	}
	return res.Cookies()[0]
}

func decode[T any](t *testing.T, res *http.Response) T {
	t.Helper()
	var v T
	if err := json.NewDecoder(res.Body).Decode(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestAPIRequiresSession(t *testing.T) {
	e := newEnv(t, false)
	if res := e.do("GET", "/api/schedules", "", nil); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("want 401, got %d", res.StatusCode)
	}
	if res := e.do("GET", "/", "", nil); res.StatusCode != http.StatusSeeOther {
		t.Fatalf("want redirect to login, got %d", res.StatusCode)
	}
	if res := e.do("POST", "/login", `{"username":"admin","password":"nope"}`, nil); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong password: %d", res.StatusCode)
	}
	cookie := e.login()
	if res := e.do("GET", "/api/schedules", "", cookie); res.StatusCode != http.StatusOK {
		t.Fatalf("with session: %d", res.StatusCode)
	}
	if res := e.do("GET", "/", "", cookie); res.StatusCode != http.StatusOK || !strings.Contains(res.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("index: %d", res.StatusCode)
	}
	if res := e.do("GET", "/login", "", cookie); res.StatusCode != http.StatusSeeOther {
		t.Fatalf("login page while logged in should redirect: %d", res.StatusCode)
	}
}

func TestPublicEndpoints(t *testing.T) {
	e := newEnv(t, false)
	for _, p := range []string{"/login", "/static/app.js", "/static/style.css", "/static/login.js", "/healthz"} {
		if res := e.do("GET", p, "", nil); res.StatusCode != http.StatusOK {
			t.Errorf("%s: %d", p, res.StatusCode)
		}
	}
	if res := e.do("GET", "/static/", "", nil); res.StatusCode != http.StatusNotFound {
		t.Errorf("directory listing: %d", res.StatusCode)
	}
	res := e.do("GET", "/login", "", nil)
	if res.Header.Get("Content-Security-Policy") == "" || res.Header.Get("X-Frame-Options") != "DENY" {
		t.Error("security headers missing")
	}

	e.docker.pingErr = errors.New("down")
	if res := e.do("GET", "/healthz", "", nil); res.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("healthz with docker down: %d", res.StatusCode)
	}
}

func TestCSRF(t *testing.T) {
	e := newEnv(t, true) // even without login, mutations need the header
	send := func(header, ctype string) int {
		req, _ := http.NewRequest("POST", e.srv.URL+"/api/cron/preview", strings.NewReader(`{"expr":"@daily"}`))
		if header != "" {
			req.Header.Set("X-Cyclops", header)
		}
		if ctype != "" {
			req.Header.Set("Content-Type", ctype)
		}
		res, err := e.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		return res.StatusCode
	}
	if code := send("", "application/json"); code != http.StatusForbidden {
		t.Errorf("no header: %d", code)
	}
	if code := send("1", "application/x-www-form-urlencoded"); code != http.StatusUnsupportedMediaType {
		t.Errorf("form content type: %d", code)
	}
	if code := send("1", "text/plain"); code != http.StatusUnsupportedMediaType {
		t.Errorf("text content type: %d", code)
	}
	if code := send("1", "application/json; charset=utf-8"); code != http.StatusOK {
		t.Errorf("valid request: %d", code)
	}

	// Login and logout are protected too.
	req, _ := http.NewRequest("POST", e.srv.URL+"/login", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	res, _ := e.client.Do(req)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Errorf("login without header: %d", res.StatusCode)
	}
}

func TestScheduleCRUDAndRun(t *testing.T) {
	e := newEnv(t, false)
	c := e.login()

	// Create.
	res := e.do("POST", "/api/schedules", `{"name":" Nightly ","cron":"0 3 * * *","containers":["web","/db","web","future-app"]}`, c)
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create: %d", res.StatusCode)
	}
	created := decode[scheduleView](t, res)
	if created.Name != "Nightly" || !created.Enabled || created.StopTimeoutSec != 10 || created.NextRun == nil {
		t.Fatalf("bad create defaults: %+v", created)
	}
	if strings.Join(created.Containers, ",") != "web,db,future-app" {
		t.Fatalf("containers not cleaned up: %v", created.Containers)
	}

	// List and get.
	list := decode[[]scheduleView](t, e.do("GET", "/api/schedules", "", c))
	if len(list) != 1 || list[0].ID != created.ID {
		t.Fatalf("list: %+v", list)
	}
	if res := e.do("GET", "/api/schedules/"+created.ID, "", c); res.StatusCode != http.StatusOK {
		t.Fatalf("get: %d", res.StatusCode)
	}
	if res := e.do("GET", "/api/schedules/missing", "", c); res.StatusCode != http.StatusNotFound {
		t.Fatalf("get missing: %d", res.StatusCode)
	}

	// Update: disable, keep the stop timeout.
	res = e.do("PUT", "/api/schedules/"+created.ID, `{"name":"Nightly","cron":"@hourly","containers":["web","future-app"],"enabled":false}`, c)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("update: %d", res.StatusCode)
	}
	updated := decode[scheduleView](t, res)
	if updated.Enabled || updated.Cron != "@hourly" || updated.StopTimeoutSec != 10 || updated.NextRun != nil {
		t.Fatalf("bad update: %+v", updated)
	}

	// Run now: the missing container fails, the run still finishes.
	if res := e.do("POST", "/api/schedules/"+created.ID+"/run", "{}", c); res.StatusCode != http.StatusAccepted {
		t.Fatalf("run: %d", res.StatusCode)
	}
	deadline := time.Now().Add(5 * time.Second)
	var runs []store.Run
	for len(runs) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		runs = decode[[]store.Run](t, e.do("GET", "/api/schedules/"+created.ID+"/runs", "", c))
	}
	if len(runs) != 1 || runs[0].Trigger != store.TriggerManual || len(runs[0].Results) != 2 {
		t.Fatalf("runs: %+v", runs)
	}
	if !runs[0].Results[0].OK || runs[0].Results[1].OK || runs[0].Results[1].Container != "future-app" {
		t.Fatalf("results: %+v", runs[0].Results)
	}
	got := decode[scheduleView](t, e.do("GET", "/api/schedules/"+created.ID, "", c))
	if got.LastRun == nil || got.LastRun.OK || got.LastRun.Failed != 1 || got.LastRun.Total != 2 {
		t.Fatalf("last run summary: %+v", got.LastRun)
	}

	// Delete.
	if res := e.do("DELETE", "/api/schedules/"+created.ID, "", c); res.StatusCode != http.StatusNoContent {
		t.Fatalf("delete: %d", res.StatusCode)
	}
	if res := e.do("DELETE", "/api/schedules/"+created.ID, "", c); res.StatusCode != http.StatusNotFound {
		t.Fatalf("delete again: %d", res.StatusCode)
	}
	if res := e.do("POST", "/api/schedules/"+created.ID+"/run", "{}", c); res.StatusCode != http.StatusNotFound {
		t.Fatalf("run deleted: %d", res.StatusCode)
	}
}

func TestScheduleValidation(t *testing.T) {
	e := newEnv(t, true)
	cases := map[string]string{
		"no name":        `{"name":"","cron":"@daily","containers":["web"]}`,
		"bad cron":       `{"name":"x","cron":"every day","containers":["web"]}`,
		"no containers":  `{"name":"x","cron":"@daily","containers":[]}`,
		"bad name":       `{"name":"x","cron":"@daily","containers":["bad name!"]}`,
		"self":           `{"name":"x","cron":"@daily","containers":["web","cyclops"]}`,
		"timeout":        `{"name":"x","cron":"@daily","containers":["web"],"stopTimeoutSec":-1}`,
		"invalid json":   `{"name":`,
		"wrong type":     `{"name":"x","cron":"@daily","containers":"web"}`,
		"name too long":  `{"name":"` + strings.Repeat("n", 101) + `","cron":"@daily","containers":["web"]}`,
		"timeout > 3600": `{"name":"x","cron":"@daily","containers":["web"],"stopTimeoutSec":3601}`,
	}
	for name, body := range cases {
		res := e.do("POST", "/api/schedules", body, nil)
		if res.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: want 400, got %d", name, res.StatusCode)
			continue
		}
		if msg := decode[map[string]string](t, res)["error"]; msg == "" {
			t.Errorf("%s: no error message", name)
		}
	}
	if n := len(e.store.ListSchedules()); n != 0 {
		t.Fatalf("invalid schedules were saved: %d", n)
	}
}

func TestContainersAndPreview(t *testing.T) {
	e := newEnv(t, true)
	list := decode[[]docker.Container](t, e.do("GET", "/api/containers", "", nil))
	if len(list) != 3 || !list[2].Self {
		t.Fatalf("containers: %+v", list)
	}

	type preview struct {
		Valid    bool        `json:"valid"`
		Error    string      `json:"error"`
		Next     []time.Time `json:"next"`
		Timezone string      `json:"timezone"`
	}
	p := decode[preview](t, e.do("POST", "/api/cron/preview", `{"expr":"*/5 * * * *"}`, nil))
	if !p.Valid || len(p.Next) != 5 || p.Timezone != "UTC" {
		t.Fatalf("preview: %+v", p)
	}
	if p.Next[1].Sub(p.Next[0]) != 5*time.Minute {
		t.Fatalf("preview spacing: %v", p.Next)
	}
	p = decode[preview](t, e.do("POST", "/api/cron/preview", `{"expr":"nope"}`, nil))
	if p.Valid || p.Error == "" || len(p.Next) != 0 {
		t.Fatalf("invalid preview: %+v", p)
	}

	me := decode[map[string]any](t, e.do("GET", "/api/me", "", nil))
	if me["authEnabled"] != false || me["timezone"] != "UTC" {
		t.Fatalf("me: %+v", me)
	}
}
