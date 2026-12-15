package auth

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

var testSecret = []byte(strings.Repeat("s", 32))

func newAuth(t *testing.T, o Options) *Auth {
	t.Helper()
	if o.Secret == nil {
		o.Secret = testSecret
	}
	o.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	a, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestCheckPasswordPlainAndHash(t *testing.T) {
	plain := newAuth(t, Options{Username: "admin", Password: "correct horse"})
	hash, _ := bcrypt.GenerateFromPassword([]byte("correct horse"), bcrypt.MinCost)
	hashed := newAuth(t, Options{Username: "admin", PasswordHash: string(hash)})

	for name, a := range map[string]*Auth{"plain": plain, "hash": hashed} {
		if !a.CheckPassword("admin", "correct horse") {
			t.Errorf("%s: right password rejected", name)
		}
		if a.CheckPassword("admin", "wrong") || a.CheckPassword("root", "correct horse") || a.CheckPassword("", "") {
			t.Errorf("%s: wrong credentials accepted", name)
		}
	}
}

func TestNewRejectsBadOptions(t *testing.T) {
	cases := map[string]Options{
		"bad hash":     {Username: "a", PasswordHash: "not-bcrypt", Secret: testSecret},
		"short secret": {Username: "a", Password: "p", Secret: []byte("short")},
		"no password":  {Username: "a", Secret: testSecret},
		"no username":  {Password: "p", Secret: testSecret},
	}
	for name, o := range cases {
		if _, err := New(o); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestSessionSignAndVerify(t *testing.T) {
	a := newAuth(t, Options{Username: "ad.min", Password: "pw"})
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	a.now = func() time.Time { return now }

	v := a.NewSessionValue("ad.min", now.Add(SessionTTL))
	if u, ok := a.VerifySessionValue(v); !ok || u != "ad.min" {
		t.Fatalf("valid session rejected: %q %v", u, ok)
	}

	// Expired.
	a.now = func() time.Time { return now.Add(SessionTTL + time.Second) }
	if _, ok := a.VerifySessionValue(v); ok {
		t.Fatal("expired session accepted")
	}
	a.now = func() time.Time { return now }

	// Tampered: a later expiry with the old signature.
	parts := strings.Split(v, ".")
	parts[1] = "9999999999"
	if _, ok := a.VerifySessionValue(strings.Join(parts, ".")); ok {
		t.Fatal("tampered expiry accepted")
	}
	// Tampered signature.
	if _, ok := a.VerifySessionValue(v[:len(v)-2] + "AA"); ok {
		t.Fatal("tampered signature accepted")
	}
	for _, junk := range []string{"", ".", "a.b.c", "nodots"} {
		if _, ok := a.VerifySessionValue(junk); ok {
			t.Fatalf("junk %q accepted", junk)
		}
	}

	// A different secret, or a changed password, invalidates sessions.
	other := newAuth(t, Options{Username: "ad.min", Password: "pw", Secret: []byte(strings.Repeat("x", 32))})
	other.now = a.now
	if _, ok := other.VerifySessionValue(v); ok {
		t.Fatal("session from another secret accepted")
	}
	changed := newAuth(t, Options{Username: "ad.min", Password: "new"})
	changed.now = a.now
	if _, ok := changed.VerifySessionValue(v); ok {
		t.Fatal("session survived a password change")
	}
}

func TestRateLimiter(t *testing.T) {
	l := NewRateLimiter(5, 15*time.Minute)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	l.now = func() time.Time { return now }

	for i := range 5 {
		if !l.Allowed("1.2.3.4") {
			t.Fatalf("blocked after %d failures", i)
		}
		l.Fail("1.2.3.4")
	}
	if l.Allowed("1.2.3.4") {
		t.Fatal("not blocked after 5 failures")
	}
	if !l.Allowed("5.6.7.8") {
		t.Fatal("other IPs must not be blocked")
	}
	now = now.Add(15*time.Minute + time.Second)
	if !l.Allowed("1.2.3.4") {
		t.Fatal("still blocked after the window")
	}
	l.Fail("1.2.3.4")
	l.Reset("1.2.3.4")
	if len(l.failures) != 0 {
		t.Fatal("reset did not clear failures")
	}
}

func TestMiddleware(t *testing.T) {
	a := newAuth(t, Options{Username: "admin", Password: "pw"})
	h := a.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTeapot) }))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/schedules", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("api without session: %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("page without session: %d %q", rec.Code, rec.Header().Get("Location"))
	}

	rec = httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/schedules", nil)
	req.AddCookie(&http.Cookie{Name: CookieName, Value: "forged.123.abc"})
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("forged session: %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest("GET", "/api/schedules", nil)
	req.AddCookie(&http.Cookie{Name: CookieName, Value: a.NewSessionValue("admin", time.Now().Add(time.Hour))})
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusTeapot {
		t.Fatalf("valid session: %d", rec.Code)
	}

	off := newAuth(t, Options{Disabled: true})
	rec = httptest.NewRecorder()
	off.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTeapot) })).
		ServeHTTP(rec, httptest.NewRequest("GET", "/api/x", nil))
	if rec.Code != http.StatusTeapot {
		t.Fatalf("disabled auth blocked a request: %d", rec.Code)
	}
}

func TestLoginHandler(t *testing.T) {
	a := newAuth(t, Options{Username: "admin", Password: "pw", SecureCookie: true})
	login := func(body, ip string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/login", strings.NewReader(body))
		req.RemoteAddr = ip + ":5555"
		rec := httptest.NewRecorder()
		a.LoginHandler().ServeHTTP(rec, req)
		return rec
	}

	rec := login(`{"username":"admin","password":"pw"}`, "10.0.0.1")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("good login: %d", rec.Code)
	}
	c := rec.Result().Cookies()[0]
	if c.Name != CookieName || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode {
		t.Fatalf("bad cookie: %+v", c)
	}
	if _, ok := a.VerifySessionValue(c.Value); !ok {
		t.Fatal("issued cookie does not verify")
	}

	for i := range 5 {
		if rec := login(`{"username":"admin","password":"nope"}`, "10.0.0.2"); rec.Code != http.StatusUnauthorized {
			t.Fatalf("bad login %d: %d", i, rec.Code)
		}
	}
	if rec := login(`{"username":"admin","password":"pw"}`, "10.0.0.2"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("want 429 after 5 failures, got %d", rec.Code)
	}
	if rec := login(`{"username":"admin","password":"pw"}`, "10.0.0.3"); rec.Code != http.StatusNoContent {
		t.Fatalf("another IP should still log in: %d", rec.Code)
	}
	if rec := login(`not json`, "10.0.0.4"); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad body: %d", rec.Code)
	}
}

func TestLogoutClearsCookie(t *testing.T) {
	a := newAuth(t, Options{Username: "admin", Password: "pw"})
	rec := httptest.NewRecorder()
	a.LogoutHandler().ServeHTTP(rec, httptest.NewRequest("POST", "/logout", nil))
	c := rec.Result().Cookies()[0]
	if c.Name != CookieName || c.Value != "" || c.MaxAge >= 0 {
		t.Fatalf("cookie not cleared: %+v", c)
	}
}

func TestLoadOrCreateSecret(t *testing.T) {
	dir := t.TempDir()
	s1, err := LoadOrCreateSecret("", dir)
	if err != nil || len(s1) != 32 {
		t.Fatalf("create: %v %d", err, len(s1))
	}
	s2, err := LoadOrCreateSecret("", dir)
	if err != nil || string(s1) != string(s2) {
		t.Fatal("secret not reused")
	}
	if fi, err := os.Stat(filepath.Join(dir, secretFile)); err != nil || fi.Size() == 0 {
		t.Fatal("secret not saved")
	}
	if s, err := LoadOrCreateSecret(strings.Repeat("e", 40), dir); err != nil || len(s) != 40 {
		t.Fatal("env secret not used")
	}
	if _, err := LoadOrCreateSecret("short", dir); err == nil {
		t.Fatal("short env secret accepted")
	}
}
