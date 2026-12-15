# Security policy

## Supported versions

Only the latest release gets security fixes. Cyclops is before 1.0, so a fix ships as a new release rather than a backport to older ones.

| Version | Supported |
|---|---|
| Latest `0.x` release | Yes |
| Anything older | No |

## Reporting a vulnerability

**Please do not open a public issue for a security problem.**

Report it privately through GitHub: go to the repository's **Security** tab and choose **Report a vulnerability**. Only the maintainer can see the report.

Please include:

- the version or image digest you tested
- what an attacker can do, and what they need first (network access, a login, access to the Docker socket and so on)
- steps or a proof of concept to reproduce it

You should get a reply within 7 days. If the problem is confirmed, a fix will be released and a GitHub security advisory published, crediting you unless you would rather not be named.

## What counts

Cyclops controls Docker, and **access to the Docker socket is root-equivalent on the host**. Treat Cyclops, and anyone who can log in to it, accordingly. These are therefore in scope:

- getting past the login, or forging or reusing a session
- cross-site request forgery, cross-site scripting or clickjacking against the UI
- restarting, or otherwise acting on, containers without being logged in
- getting past the login rate limit
- anything that makes Cyclops reach Docker API calls beyond listing and restarting containers

These are expected behaviour, described in the [README](README.md#security), and not vulnerabilities on their own:

- a logged-in admin having full control of the containers Cyclops can see
- `CYCLOPS_AUTH_DISABLED=true` leaving the UI open, when it is not behind an authenticating proxy
- every user behind a reverse proxy sharing one rate limit
- traffic in plain HTTP when Cyclops is not behind HTTPS
