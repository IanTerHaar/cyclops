// Package config reads Cyclops settings from environment variables.
package config

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
)

// Config holds every setting Cyclops reads at startup.
type Config struct {
	// Addr is the listen address of the web server (CYCLOPS_ADDR, default ":8080").
	Addr string
	// DataDir holds cyclops.json and the generated session key (CYCLOPS_DATA_DIR, default "/data").
	DataDir string

	// Username is the single admin user (CYCLOPS_USERNAME).
	Username string
	// PasswordHash is a bcrypt hash of the admin password (CYCLOPS_PASSWORD_HASH). Preferred over Password.
	PasswordHash string
	// Password is the plain admin password (CYCLOPS_PASSWORD), used when no hash is set.
	Password string
	// AuthDisabled turns the login off, for running behind an auth proxy (CYCLOPS_AUTH_DISABLED).
	AuthDisabled bool
	// SessionSecret signs session cookies (CYCLOPS_SESSION_SECRET). Generated and kept in DataDir if empty.
	SessionSecret string
	// SecureCookie adds the Secure flag to the session cookie (CYCLOPS_SECURE_COOKIE).
	SecureCookie bool
}

// Load reads the configuration using getenv (normally os.Getenv) and checks it.
func Load(getenv func(string) string) (*Config, error) {
	c := &Config{
		Addr:          strings.TrimSpace(getenv("CYCLOPS_ADDR")),
		DataDir:       strings.TrimSpace(getenv("CYCLOPS_DATA_DIR")),
		Username:      strings.TrimSpace(getenv("CYCLOPS_USERNAME")),
		PasswordHash:  strings.TrimSpace(getenv("CYCLOPS_PASSWORD_HASH")),
		Password:      getenv("CYCLOPS_PASSWORD"),
		SessionSecret: getenv("CYCLOPS_SESSION_SECRET"),
	}
	if c.Addr == "" {
		c.Addr = ":8080"
	}
	if c.DataDir == "" {
		c.DataDir = "/data"
	}

	var err error
	if c.AuthDisabled, err = parseBool(getenv, "CYCLOPS_AUTH_DISABLED"); err != nil {
		return nil, err
	}
	if c.SecureCookie, err = parseBool(getenv, "CYCLOPS_SECURE_COOKIE"); err != nil {
		return nil, err
	}

	if _, _, err := net.SplitHostPort(c.Addr); err != nil {
		return nil, fmt.Errorf("CYCLOPS_ADDR %q is not a valid listen address (want host:port or :port): %w", c.Addr, err)
	}

	if !c.AuthDisabled {
		if c.Username == "" {
			return nil, errors.New("no login is configured: set CYCLOPS_USERNAME and CYCLOPS_PASSWORD_HASH (or CYCLOPS_PASSWORD), " +
				"or set CYCLOPS_AUTH_DISABLED=true if Cyclops runs behind an authenticating proxy")
		}
		if c.PasswordHash == "" && c.Password == "" {
			return nil, errors.New("CYCLOPS_USERNAME is set but no password is: set CYCLOPS_PASSWORD_HASH (a bcrypt hash, preferred) or CYCLOPS_PASSWORD")
		}
	}
	return c, nil
}

// Port returns the port part of Addr.
func (c *Config) Port() string {
	_, port, _ := net.SplitHostPort(c.Addr)
	return port
}

func parseBool(getenv func(string) string, key string) (bool, error) {
	v := strings.TrimSpace(getenv(key))
	if v == "" {
		return false, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("%s=%q is not a boolean (use true or false)", key, v)
	}
	return b, nil
}
