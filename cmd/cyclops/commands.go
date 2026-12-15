package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const usageText = `usage:
  cyclops                  run the server
  cyclops healthcheck      exit 0 if the local server and Docker are healthy (for HEALTHCHECK)
  cyclops hash-password    read a password on stdin and print its bcrypt hash
  cyclops version          print the version
`

// runCommand handles subcommands. It returns false if args name none.
func runCommand(args []string, stdin io.Reader, stdout, stderr io.Writer) (code int, handled bool) {
	if len(args) == 0 {
		return 0, false
	}
	switch args[0] {
	case "healthcheck":
		if err := healthcheck(healthcheckURL(os.Getenv("CYCLOPS_ADDR"))); err != nil {
			fmt.Fprintln(stderr, "unhealthy:", err)
			return 1, true
		}
		return 0, true
	case "hash-password":
		hash, err := hashPassword(stdin)
		if err != nil {
			fmt.Fprintln(stderr, "cyclops:", err)
			return 1, true
		}
		fmt.Fprintln(stdout, hash)
		return 0, true
	case "version", "--version":
		fmt.Fprintln(stdout, version)
		return 0, true
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usageText)
		return 0, true
	default:
		fmt.Fprintf(stderr, "unknown command %q\n%s", args[0], usageText)
		return 2, true
	}
}

// healthcheckURL builds the /healthz URL on loopback from CYCLOPS_ADDR.
func healthcheckURL(addr string) string {
	port := "8080"
	if addr != "" {
		if _, p, err := net.SplitHostPort(addr); err == nil && p != "" {
			port = p
		}
	}
	return "http://127.0.0.1:" + port + "/healthz"
}

func healthcheck(url string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		return fmt.Errorf("%s: %s", res.Status, strings.TrimSpace(string(body)))
	}
	return nil
}

// hashPassword reads one line from r and returns its bcrypt hash.
func hashPassword(r io.Reader) (string, error) {
	line, err := bufio.NewReader(r).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	pw := strings.TrimRight(line, "\r\n")
	if pw == "" {
		return "", errors.New("no password on stdin (try: echo -n 'secret' | cyclops hash-password)")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	return string(hash), nil
}
