// Package auth implements the single local admin login: password check,
// HMAC-signed session cookie, middleware and a login rate limit.
package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const (
	// CookieName is the session cookie's name.
	CookieName = "cyclops_session"
	// SessionTTL is how long a session lasts.
	SessionTTL = 7 * 24 * time.Hour
	// MaxFailures failed logins from one IP within FailureWindow lock that IP out.
	MaxFailures   = 5
	FailureWindow = 15 * time.Minute
	// minSecretLen is the shortest session secret accepted.
	minSecretLen = 32
	secretFile   = "session.key"
)

// Options configures Auth.
type Options struct {
	Disabled     bool
	Username     string
	PasswordHash string // bcrypt; used when set
	Password     string // plain; used when PasswordHash is empty
	Secret       []byte // signs session cookies
	SecureCookie bool
	Logger       *slog.Logger
}

// Auth checks logins and sessions.
type Auth struct {
	disabled bool
	username string
	userSum  [32]byte
	hash     []byte   // bcrypt hash, or nil
	passSum  [32]byte // sha256 of the plain password when hash is nil
	key      []byte   // HMAC key for cookies
	secure   bool
	limiter  *RateLimiter
	log      *slog.Logger
	now      func() time.Time
}

// New checks the options and builds an Auth.
func New(o Options) (*Auth, error) {
	a := &Auth{disabled: o.Disabled, secure: o.SecureCookie, log: o.Logger, now: time.Now,
		limiter: NewRateLimiter(MaxFailures, FailureWindow)}
	if a.log == nil {
		a.log = slog.Default()
	}
	if a.disabled {
		return a, nil
	}
	if o.Username == "" {
		return nil, errors.New("username is empty")
	}
	if len(o.Secret) < minSecretLen {
		return nil, fmt.Errorf("session secret must be at least %d bytes", minSecretLen)
	}
	a.username = o.Username
	a.userSum = sha256.Sum256([]byte(o.Username))

	var credential []byte
	switch {
	case o.PasswordHash != "":
		if _, err := bcrypt.Cost([]byte(o.PasswordHash)); err != nil {
			return nil, errors.New("CYCLOPS_PASSWORD_HASH is not a valid bcrypt hash (in docker-compose.yml, write each $ as $$)")
		}
		a.hash = []byte(o.PasswordHash)
		credential = a.hash
	case o.Password != "":
		a.passSum = sha256.Sum256([]byte(o.Password))
		credential = a.passSum[:]
	default:
		return nil, errors.New("no password is set")
	}

	// The cookie key depends on the username and password as well as the
	// secret, so changing either signs everyone out.
	mac := hmac.New(sha256.New, o.Secret)
	mac.Write([]byte("cyclops-session\x00"))
	mac.Write([]byte(o.Username))
	mac.Write([]byte{0})
	mac.Write(credential)
	a.key = mac.Sum(nil)
	return a, nil
}

// Disabled reports whether login is turned off.
func (a *Auth) Disabled() bool { return a.disabled }

// Username is the configured admin user ("" when auth is disabled).
func (a *Auth) Username() string { return a.username }

// CheckPassword compares the credentials in constant time. The password is
// always checked, even for a wrong username, so timing does not reveal which
// part was wrong.
func (a *Auth) CheckPassword(username, password string) bool {
	if a.disabled {
		return true
	}
	u := sha256.Sum256([]byte(username))
	userOK := subtle.ConstantTimeCompare(u[:], a.userSum[:]) == 1
	var passOK bool
	if a.hash != nil {
		passOK = bcrypt.CompareHashAndPassword(a.hash, []byte(password)) == nil
	} else {
		p := sha256.Sum256([]byte(password))
		passOK = subtle.ConstantTimeCompare(p[:], a.passSum[:]) == 1
	}
	return userOK && passOK
}

// NewSessionValue returns a signed cookie value for username, valid until expires.
func (a *Auth) NewSessionValue(username string, expires time.Time) string {
	payload := base64.RawURLEncoding.EncodeToString([]byte(username)) + "." + strconv.FormatInt(expires.Unix(), 10)
	return payload + "." + base64.RawURLEncoding.EncodeToString(a.sign(payload))
}

// VerifySessionValue checks a cookie value's signature and expiry and
// returns the username it was issued to.
func (a *Auth) VerifySessionValue(value string) (string, bool) {
	i := strings.LastIndexByte(value, '.')
	if i < 0 {
		return "", false
	}
	payload, sigText := value[:i], value[i+1:]
	sig, err := base64.RawURLEncoding.DecodeString(sigText)
	if err != nil || !hmac.Equal(sig, a.sign(payload)) {
		return "", false
	}
	userText, expText, ok := strings.Cut(payload, ".")
	if !ok {
		return "", false
	}
	exp, err := strconv.ParseInt(expText, 10, 64)
	if err != nil || !a.now().Before(time.Unix(exp, 0)) {
		return "", false
	}
	user, err := base64.RawURLEncoding.DecodeString(userText)
	if err != nil || string(user) != a.username {
		return "", false
	}
	return string(user), true
}

func (a *Auth) sign(payload string) []byte {
	mac := hmac.New(sha256.New, a.key)
	mac.Write([]byte(payload))
	return mac.Sum(nil)
}

// Authenticated reports whether the request carries a valid session.
func (a *Auth) Authenticated(r *http.Request) bool {
	if a.disabled {
		return true
	}
	c, err := r.Cookie(CookieName)
	if err != nil {
		return false
	}
	_, ok := a.VerifySessionValue(c.Value)
	return ok
}

// Middleware lets requests with a valid session through. Others get a 401
// for /api/ paths and a redirect to the login page for everything else.
func (a *Auth) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.Authenticated(r) {
			next.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			writeJSONError(w, http.StatusUnauthorized, "not logged in")
			return
		}
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	})
}

// LoginHandler handles POST /login with a JSON body {"username","password"}.
func (a *Auth) LoginHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.disabled {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		ip := ClientIP(r)
		if !a.limiter.Allowed(ip) {
			w.Header().Set("Retry-After", strconv.Itoa(int(FailureWindow.Seconds())))
			writeJSONError(w, http.StatusTooManyRequests, "too many failed logins, try again later")
			return
		}
		var body struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if !a.CheckPassword(body.Username, body.Password) {
			a.limiter.Fail(ip)
			a.log.Warn("failed login", "ip", ip)
			writeJSONError(w, http.StatusUnauthorized, "wrong username or password")
			return
		}
		a.limiter.Reset(ip)
		expires := a.now().Add(SessionTTL)
		http.SetCookie(w, a.cookie(a.NewSessionValue(a.username, expires), expires))
		a.log.Info("login", "ip", ip)
		w.WriteHeader(http.StatusNoContent)
	})
}

// LogoutHandler handles POST /logout.
func (a *Auth) LogoutHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := a.cookie("", time.Unix(0, 0))
		c.MaxAge = -1
		http.SetCookie(w, c)
		w.WriteHeader(http.StatusNoContent)
	})
}

func (a *Auth) cookie(value string, expires time.Time) *http.Cookie {
	return &http.Cookie{
		Name:     CookieName,
		Value:    value,
		Path:     "/",
		Expires:  expires,
		HttpOnly: true,
		Secure:   a.secure,
		SameSite: http.SameSiteStrictMode,
	}
}

// ClientIP is the remote address of the connection, without the port.
// Forwarding headers are ignored because they can be forged.
func ClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// LoadOrCreateSecret returns fromEnv if it is set. Otherwise it reads the
// secret kept in dataDir, creating a random one the first time.
func LoadOrCreateSecret(fromEnv, dataDir string) ([]byte, error) {
	if fromEnv != "" {
		if len(fromEnv) < minSecretLen {
			return nil, fmt.Errorf("CYCLOPS_SESSION_SECRET must be at least %d characters", minSecretLen)
		}
		return []byte(fromEnv), nil
	}
	path := filepath.Join(dataDir, secretFile)
	b, err := os.ReadFile(path)
	if err == nil {
		secret, err := hex.DecodeString(strings.TrimSpace(string(b)))
		if err != nil || len(secret) < minSecretLen {
			return nil, fmt.Errorf("%s is not a valid session key; delete it to generate a new one", path)
		}
		return secret, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, []byte(hex.EncodeToString(secret)+"\n"), 0o600); err != nil {
		return nil, fmt.Errorf("save session key: %w", err)
	}
	return secret, nil
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
