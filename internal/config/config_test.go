package config

import (
	"strings"
	"testing"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoadDefaults(t *testing.T) {
	c, err := Load(env(map[string]string{"CYCLOPS_USERNAME": "admin", "CYCLOPS_PASSWORD": "pw"}))
	if err != nil {
		t.Fatal(err)
	}
	if c.Addr != ":8080" || c.DataDir != "/data" || c.Port() != "8080" {
		t.Fatalf("unexpected defaults: %+v", c)
	}
	if c.AuthDisabled || c.SecureCookie {
		t.Fatalf("flags should default to false: %+v", c)
	}
}

func TestLoadRequiresCredentials(t *testing.T) {
	cases := map[string]map[string]string{
		"nothing":     {},
		"no password": {"CYCLOPS_USERNAME": "admin"},
	}
	for name, m := range cases {
		if _, err := Load(env(m)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestLoadAuthDisabled(t *testing.T) {
	c, err := Load(env(map[string]string{"CYCLOPS_AUTH_DISABLED": "true", "CYCLOPS_ADDR": "127.0.0.1:9000"}))
	if err != nil {
		t.Fatal(err)
	}
	if !c.AuthDisabled || c.Port() != "9000" {
		t.Fatalf("unexpected config: %+v", c)
	}
}

func TestLoadRejectsBadValues(t *testing.T) {
	_, err := Load(env(map[string]string{"CYCLOPS_AUTH_DISABLED": "maybe"}))
	if err == nil || !strings.Contains(err.Error(), "CYCLOPS_AUTH_DISABLED") {
		t.Fatalf("expected a boolean error, got %v", err)
	}
	_, err = Load(env(map[string]string{"CYCLOPS_AUTH_DISABLED": "1", "CYCLOPS_ADDR": "8080"}))
	if err == nil {
		t.Fatal("expected an address error")
	}
}
