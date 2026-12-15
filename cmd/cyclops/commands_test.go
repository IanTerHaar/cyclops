package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

func TestHealthcheckURL(t *testing.T) {
	cases := map[string]string{
		"":               "http://127.0.0.1:8080/healthz",
		":9000":          "http://127.0.0.1:9000/healthz",
		"0.0.0.0:7000":   "http://127.0.0.1:7000/healthz",
		"not-an-address": "http://127.0.0.1:8080/healthz",
	}
	for addr, want := range cases {
		if got := healthcheckURL(addr); got != want {
			t.Errorf("%q: got %q, want %q", addr, got, want)
		}
	}
}

func TestHealthcheck(t *testing.T) {
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) }))
	defer srv.Close()

	if err := healthcheck(srv.URL); err != nil {
		t.Fatalf("healthy server: %v", err)
	}
	status = http.StatusServiceUnavailable
	if err := healthcheck(srv.URL); err == nil {
		t.Fatal("expected an error for 503")
	}
	srv.Close()
	if err := healthcheck(srv.URL); err == nil {
		t.Fatal("expected an error when nothing listens")
	}
}

func TestHashPassword(t *testing.T) {
	hash, err := hashPassword(strings.NewReader("s3cret\n"))
	if err != nil {
		t.Fatal(err)
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte("s3cret")) != nil {
		t.Fatal("hash does not match the password")
	}
	if _, err := hashPassword(strings.NewReader("")); err == nil {
		t.Fatal("empty password accepted")
	}
}

func TestRunCommand(t *testing.T) {
	if _, handled := runCommand(nil, nil, nil, nil); handled {
		t.Fatal("no args should start the server")
	}
	var out, errOut bytes.Buffer
	if code, _ := runCommand([]string{"version"}, nil, &out, &errOut); code != 0 || strings.TrimSpace(out.String()) != version {
		t.Fatalf("version: %d %q", code, out.String())
	}
	if code, _ := runCommand([]string{"bogus"}, nil, &out, &errOut); code != 2 {
		t.Fatalf("unknown command: %d", code)
	}
}
