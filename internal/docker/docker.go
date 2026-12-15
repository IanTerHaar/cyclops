// Package docker lists and restarts containers through the Docker Engine API.
package docker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"
)

// ErrNotFound is returned when no container has the requested name.
var ErrNotFound = errors.New("container not found")

// ErrSelf is returned when asked to restart the container Cyclops runs in.
var ErrSelf = errors.New("refusing to restart the cyclops container itself")

// Container is the part of a container's state that Cyclops shows.
type Container struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Image  string `json:"image"`
	State  string `json:"state"`
	Status string `json:"status"`
	// Self is true for the container Cyclops itself runs in.
	Self bool `json:"self"`
}

// Restarter is what the scheduler and web server need from Docker.
type Restarter interface {
	// ListContainers returns every container, running or not, sorted by name.
	ListContainers(ctx context.Context) ([]Container, error)
	// Restart restarts the container with exactly this name, waiting up to
	// timeout for it to stop before it is killed.
	Restart(ctx context.Context, name string, timeout time.Duration) error
}

// Client is the real Restarter, backed by the Docker Engine API.
type Client struct {
	cli    *client.Client
	selfID string
}

// New connects using the standard environment (DOCKER_HOST, DOCKER_CERT_PATH,
// DOCKER_TLS_VERIFY), falling back to the local Unix socket.
func New() (*Client, error) {
	cli, err := client.New(client.FromEnv)
	if err != nil {
		return nil, err
	}
	return &Client{cli: cli, selfID: DetectSelfID()}, nil
}

// SelfID is the (possibly abbreviated) ID of the container Cyclops runs in, or "".
func (c *Client) SelfID() string { return c.selfID }

// Ping checks that the daemon answers.
func (c *Client) Ping(ctx context.Context) error {
	_, err := c.cli.Ping(ctx, client.PingOptions{})
	return err
}

// Close releases the client's connections.
func (c *Client) Close() error { return c.cli.Close() }

// ListContainers implements Restarter.
func (c *Client) ListContainers(ctx context.Context) ([]Container, error) {
	res, err := c.cli.ContainerList(ctx, client.ContainerListOptions{All: true})
	if err != nil {
		return nil, err
	}
	out := make([]Container, 0, len(res.Items))
	for _, s := range res.Items {
		out = append(out, Container{
			ID:     s.ID,
			Name:   primaryName(s.Names),
			Image:  s.Image,
			State:  string(s.State),
			Status: s.Status,
			Self:   IsSelf(c.selfID, s.ID),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Restart implements Restarter. The name is looked up afresh on every call,
// so a container that was recreated under the same name is still found.
// Docker would also accept an ID prefix here; looking the name up first
// makes sure only an exact name match is restarted.
func (c *Client) Restart(ctx context.Context, name string, timeout time.Duration) error {
	list, err := c.ListContainers(ctx)
	if err != nil {
		return fmt.Errorf("list containers: %w", err)
	}
	target, ok := FindByName(list, name)
	if !ok {
		return ErrNotFound
	}
	if target.Self {
		return ErrSelf
	}
	secs := int(timeout / time.Second)
	_, err = c.cli.ContainerRestart(ctx, target.ID, client.ContainerRestartOptions{Timeout: &secs})
	if cerrdefs.IsNotFound(err) {
		return ErrNotFound
	}
	return err
}

// FindByName returns the container whose name is exactly name (a leading "/" is ignored).
func FindByName(list []Container, name string) (Container, bool) {
	name = strings.TrimPrefix(name, "/")
	for _, c := range list {
		if c.Name == name {
			return c, true
		}
	}
	return Container{}, false
}

// primaryName picks the container's own name. Docker lists names with a
// leading slash; legacy links add extra names such as "/other/alias".
func primaryName(names []string) string {
	for _, n := range names {
		n = strings.TrimPrefix(n, "/")
		if !strings.Contains(n, "/") {
			return n
		}
	}
	if len(names) > 0 {
		return strings.TrimPrefix(names[0], "/")
	}
	return ""
}

// IsSelf reports whether containerID belongs to the container with selfID,
// which may be a full ID or a 12-character prefix.
func IsSelf(selfID, containerID string) bool {
	return len(selfID) >= 12 && strings.HasPrefix(containerID, selfID)
}

var (
	fullIDRe  = regexp.MustCompile(`[0-9a-f]{64}`)
	shortIDRe = regexp.MustCompile(`^[0-9a-f]{12,64}$`)
	// Docker bind-mounts /etc/hostname from /var/lib/docker/containers/<id>/hostname.
	mountIDRe = regexp.MustCompile(`/containers/([0-9a-f]{64})/hostname`)
)

// DetectSelfID works out the ID of the container this process runs in,
// or returns "" when it is not in a container (or the ID cannot be found).
func DetectSelfID() string {
	cgroup, _ := os.ReadFile("/proc/self/cgroup")
	mountinfo, _ := os.ReadFile("/proc/self/mountinfo")
	hostname, _ := os.Hostname()
	return selfIDFrom(string(cgroup), string(mountinfo), hostname)
}

func selfIDFrom(cgroup, mountinfo, hostname string) string {
	// cgroup v1, and v2 with cgroupns=host: the path contains the full ID.
	if id := fullIDRe.FindString(cgroup); id != "" {
		return id
	}
	// cgroup v2 with a private cgroup namespace shows only "0::/".
	if m := mountIDRe.FindStringSubmatch(mountinfo); m != nil {
		return m[1]
	}
	// Last resort: Docker sets the hostname to the short ID unless told otherwise.
	if shortIDRe.MatchString(hostname) {
		return hostname
	}
	return ""
}
