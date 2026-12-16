# Cyclops

Restart Docker containers on cron schedules, from a small web UI.

Cyclops runs as a container next to the ones it looks after. You create schedules in the browser: each one has a cron expression and a list of containers, and when it fires Cyclops restarts those containers one at a time, in order.

![The schedule editor](docs/screenshot.png)

- One static Go binary in a distroless image (about 20 MB), no database: everything lives in one JSON file.
- Standard 5-field cron expressions plus `@hourly`, `@daily`, `@weekly`, `@every 6h` and so on, with a live preview of the next five runs as you type.
- Containers are picked **by name**. A name is looked up again on every run, so `docker compose up` recreating a container does not break its schedule, and you can add a container that does not exist yet.
- Run history (the last 50 runs per schedule) with the result for each container.
- One local admin login, or none when Cyclops sits behind an authenticating proxy.

## Quick start

```sh
mkdir cyclops && cd cyclops
curl -LO https://raw.githubusercontent.com/IanTerHaar/cyclops/main/docker-compose.yml
curl -L -o .env https://raw.githubusercontent.com/IanTerHaar/cyclops/main/.env.example

# Make a bcrypt hash of your password and put it in .env as CYCLOPS_PASSWORD_HASH
echo -n 'your password' | docker run --rm -i ghcr.io/ianterhaar/cyclops hash-password

docker compose up -d
```

Open <http://localhost:8080> and log in. To build the image yourself instead of pulling it, clone the repo and run `docker compose up -d --build`.

In `.env`, keep the hash in single quotes (`CYCLOPS_PASSWORD_HASH='$2a$10$...'`). If you put it straight into `docker-compose.yml` instead, write every `$` as `$$`; otherwise compose treats them as variables and Cyclops refuses to start with a "not a valid bcrypt hash" error.

## Configuration

All settings are environment variables.

| Variable | Default | Meaning |
|---|---|---|
| `CYCLOPS_USERNAME` | | The admin username. Required unless auth is disabled. |
| `CYCLOPS_PASSWORD_HASH` | | bcrypt hash of the admin password. Preferred. |
| `CYCLOPS_PASSWORD` | | Plain admin password, used only if no hash is set. |
| `CYCLOPS_AUTH_DISABLED` | `false` | `true` turns the login off. Only do this behind a proxy that authenticates users. |
| `CYCLOPS_SESSION_SECRET` | generated | Key (32+ characters) that signs session cookies. If unset, Cyclops generates one and keeps it in `/data/session.key`. |
| `CYCLOPS_SECURE_COOKIE` | `false` | `true` marks the session cookie `Secure`. Set it when Cyclops is served over HTTPS. |
| `TZ` | `UTC` | Time zone the cron expressions are read in, for example `Europe/London`. |
| `CYCLOPS_ADDR` | `:8080` | Listen address. |
| `CYCLOPS_DATA_DIR` | `/data` | Where `cyclops.json` and `session.key` are kept. |
| `DOCKER_HOST` | `unix:///var/run/docker.sock` | Docker endpoint, for example a socket proxy. `DOCKER_CERT_PATH` and `DOCKER_TLS_VERIFY` work too. |

If no login is configured and auth is not disabled, Cyclops refuses to start and says what is missing.

## How restarts work

- When a schedule fires, its containers are restarted **one at a time, in the listed order** (you can reorder them in the editor). Each restart gives the container the schedule's stop timeout (default 10 s) to exit before Docker kills it, then waits for it to start again.
- A container that is missing, or that fails to restart, is recorded as a failure and the run carries on with the next one.
- A schedule never overlaps itself. If it fires while its previous run is still going, the new run is skipped and a warning is logged. **Run now** answers 409 in the same case.
- Cyclops will not restart its own container, which would kill the run partway through. It finds its own container ID at startup, greys itself out in the container picker, refuses to save a schedule that names it, and refuses at run time as well.
- Stopped containers are started: a Docker restart of a stopped container simply starts it.

## Security

**Access to the Docker socket is root-equivalent on the host.** Anything that can talk to the socket can start a privileged container that mounts the host's filesystem. Treat Cyclops, and anyone who can log in to it, accordingly:

- Don't expose port 8080 to the internet. Put it behind a reverse proxy with HTTPS (and set `CYCLOPS_SECURE_COOKIE=true`), or reach it over a VPN.
- Use a strong password, stored as a bcrypt hash.
- Consider a socket proxy (below), so that Cyclops only reaches the parts of the API it needs.

What Cyclops itself does:

- Passwords are compared in constant time and never logged. After 5 failed logins from one IP address within 15 minutes, that address gets `429 Too Many Requests` until the window passes. The limit uses the connection's address. Behind a reverse proxy, every user shares the proxy's address, so the limit applies to all of them together.
- Sessions are `HttpOnly`, `SameSite=Strict` cookies signed with HMAC-SHA256 and valid for 7 days. Changing the username or password signs everyone out.
- Every request that changes something must send a JSON content type and an `X-Cyclops` header, which a cross-site form or script cannot do without a CORS preflight that Cyclops never allows.
- Pages are served with a strict Content Security Policy and are not frameable.

To report a vulnerability, see [SECURITY.md](SECURITY.md).

### Using a socket proxy

[tecnativa/docker-socket-proxy](https://github.com/Tecnativa/docker-socket-proxy) sits between Cyclops and the socket and only lets through the API sections you enable. Cyclops needs `CONTAINERS` (to list and restart) and `POST` (restart is a POST):

```yaml
services:
  socket-proxy:
    image: tecnativa/docker-socket-proxy
    restart: unless-stopped
    environment:
      CONTAINERS: 1
      POST: 1
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock:ro

  cyclops:
    image: ghcr.io/ianterhaar/cyclops:latest
    container_name: cyclops
    restart: unless-stopped
    depends_on: [socket-proxy]
    ports:
      - "8080:8080"
    volumes:
      - ./data:/data
    environment:
      DOCKER_HOST: tcp://socket-proxy:2375
      TZ: ${TZ:-UTC}
      CYCLOPS_USERNAME: ${CYCLOPS_USERNAME:-admin}
      CYCLOPS_PASSWORD_HASH: ${CYCLOPS_PASSWORD_HASH:-}
```

The proxy's port is not published; only containers on the same network can reach it. This narrows the risk rather than removing it: `CONTAINERS=1` with `POST=1` still allows creating containers.

### Running as a non-root user

The image runs as root by default so it can read the socket. To run it as an unprivileged user instead, give that user the group that owns the socket and make `./data` writable by it:

```sh
stat -c %g /var/run/docker.sock      # the docker group's ID, for example 988
mkdir -p data && sudo chown 65532:65532 data
```

```yaml
services:
  cyclops:
    # ...as in docker-compose.yml, plus:
    user: "65532:65532"
    group_add:
      - "988"   # the group ID from stat
```

Socket access still amounts to root on the host, but nothing else inside the container does.

## Cron expressions

Fields are `minute hour day-of-month month day-of-week`:

| Expression | Fires |
|---|---|
| `0 3 * * *` | every day at 03:00 |
| `*/15 * * * *` | every 15 minutes |
| `0 4 * * 1-5` | 04:00 on weekdays |
| `0 3 * * 0` | Sundays at 03:00 |
| `@hourly`, `@daily`, `@weekly`, `@monthly` | at the start of each hour, day, week or month |
| `@every 6h` | every 6 hours from when the schedule was loaded |
| `CRON_TZ=America/New_York 0 9 * * *` | 09:00 New York time, whatever `TZ` is |

## Dashboard icons

Cyclops serves its icon in three versions, without a login, for dashboards such as [Homepage](https://gethomepage.dev):

| Path | Use on |
|---|---|
| `/static/favicon.svg` | any background (full colour) |
| `/static/icon-black.svg` | light backgrounds |
| `/static/icon-white.svg` | dark backgrounds |

For example, as Homepage labels on the Cyclops container:

```yaml
labels:
  homepage.group: Infrastructure
  homepage.name: Cyclops
  homepage.href: http://your-host:8080
  homepage.icon: http://your-host:8080/static/icon-white.svg
```

The browser loads the icon, so use an address it can reach, not the container name.

## API

Every endpoint below except `/healthz` needs a session cookie (from `POST /login`) unless auth is disabled. Requests that change data need `Content-Type: application/json` and `X-Cyclops: 1`.

| Method and path | Does |
|---|---|
| `GET /healthz` | 200 if the Docker daemon answers a ping, 503 if not. No auth. |
| `POST /login`, `POST /logout` | `{"username","password"}` → session cookie / clear it. |
| `GET /api/containers` | Every container: name, image, state, status, and whether it is Cyclops itself. |
| `GET /api/schedules`, `POST /api/schedules` | List, or create from `{"name","cron","containers":[…],"enabled","stopTimeoutSec"}`. |
| `GET`, `PUT`, `DELETE /api/schedules/{id}` | Read, replace or delete one schedule. |
| `POST /api/schedules/{id}/run` | Run now (202; 409 if already running). |
| `GET /api/schedules/{id}/runs` | Run history, newest first. |
| `POST /api/cron/preview` | `{"expr"}` → whether it is valid, and the next 5 fire times. |

## Development

Needs Go (the version in `go.mod`) and Docker.

```sh
go test -race ./...                  # unit tests
golangci-lint run                    # lint (config in .golangci.yml)
docker compose up -d --build         # run it locally with a .env file
```

Without a local Go toolchain: `docker run --rm -v "$PWD":/src -w /src golang:1.27 go test ./...`.

The code is laid out as:

```
cmd/cyclops/          entry point; `healthcheck`, `hash-password` and `version` subcommands
internal/config/      environment variables
internal/store/       schedules and run history in one JSON file
internal/docker/      listing and restarting containers; finding our own container
internal/scheduler/   cron, one run at a time per schedule
internal/auth/        login, session cookie, rate limit
internal/web/         JSON API and the embedded UI (plain HTML, CSS and JavaScript, no build step)
```

### Releases

To release, open **Actions → release → Run workflow** on `main` and enter a version such as `1.2.3` (or `1.3.0-rc.1` for a pre-release). The workflow runs the tests, builds an amd64 + arm64 image, pushes it to `ghcr.io/<owner>/cyclops`, and then creates the tag `v1.2.3` on the commit it built. It refuses a version that is not semver or whose tag already exists. Pushing a `v*` tag yourself still works too.

A stable version is pushed with the tags `1.2.3`, `1.2`, `1` and `latest`; a pre-release only with its own tag. The workflow uses the built-in `GITHUB_TOKEN`, so no secrets need setting up. The first time, make the package public under the repository's **Packages** settings if others should be able to pull it.

## License

[MIT](LICENSE)
