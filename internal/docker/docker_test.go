package docker

import (
	"strings"
	"testing"
)

const id64 = "3f4e5d6c7b8a99887766554433221100ffeeddccbbaa00112233445566778899"

func TestSelfIDFromCgroupV1(t *testing.T) {
	cg := "12:pids:/docker/" + id64 + "\n11:memory:/docker/" + id64 + "\n"
	if got := selfIDFrom(cg, "", "whatever"); got != id64 {
		t.Fatalf("got %q", got)
	}
}

func TestSelfIDFromMountinfo(t *testing.T) {
	mi := "1234 1200 8:1 /var/lib/docker/containers/" + id64 + "/hostname /etc/hostname rw,relatime - ext4 /dev/sda1 rw\n"
	if got := selfIDFrom("0::/\n", mi, "cyclops"); got != id64 {
		t.Fatalf("got %q", got)
	}
}

func TestSelfIDFromHostname(t *testing.T) {
	if got := selfIDFrom("0::/\n", "", id64[:12]); got != id64[:12] {
		t.Fatalf("got %q", got)
	}
	if got := selfIDFrom("0::/\n", "", "my-laptop"); got != "" {
		t.Fatalf("non-ID hostname should give no ID, got %q", got)
	}
}

func TestIsSelf(t *testing.T) {
	if !IsSelf(id64[:12], id64) || !IsSelf(id64, id64) {
		t.Fatal("prefix and full ID should match")
	}
	if IsSelf("", id64) || IsSelf("3f4e", id64) {
		t.Fatal("empty or too-short IDs must never match")
	}
	if IsSelf(id64[:12], strings.Repeat("0", 64)) {
		t.Fatal("different ID matched")
	}
}

func TestPrimaryName(t *testing.T) {
	if got := primaryName([]string{"/web/db", "/db"}); got != "db" {
		t.Fatalf("got %q", got)
	}
	if got := primaryName([]string{"/app"}); got != "app" {
		t.Fatalf("got %q", got)
	}
	if got := primaryName(nil); got != "" {
		t.Fatalf("got %q", got)
	}
}

func TestFindByName(t *testing.T) {
	list := []Container{{ID: "1", Name: "app"}, {ID: "2", Name: "app-db"}}
	if c, ok := FindByName(list, "/app"); !ok || c.ID != "1" {
		t.Fatal("exact name not found")
	}
	if _, ok := FindByName(list, "ap"); ok {
		t.Fatal("partial name must not match")
	}
}
