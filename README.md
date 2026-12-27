# Portcullis - Secure Public Frontend Manager

Portcullis is a secure control plane for public servers hosting multiple services. It leverages Caddy, a Go control plane, and Postgres to provide a professional registration and management interface for multi-tenant environments, optionally sharing a single database instance.

See the [changelog](CHANGELOG.md) for user-facing changes. Read the
[upgrade notes](#upgrade-notes) **before pulling into an existing deployment**.

## Features

- **Go Control Plane**: Server-rendered, English-only owner dashboard (`apps/control-plane`) with cryptographically verifiable expiring sessions (ADR-0002).
- **[Linux host CLI](#linux-host-cli)** for service management, optional database provisioning, JSON output, dry runs, Caddy operations and read-only backup listings.
- **Service Management**: Register HTTP proxies for containers, host processes and LAN services, plus static sites, via the authenticated dashboard, protected by session-bound CSRF.
- **Multi-Domain Support**: Map multiple hostnames/domains to a single upstream service with automatic SSL.
- **Generated Caddyfiles**: Services are written to `sites/generated/<service-id>.caddy`, validated, then Caddy is reloaded with rollback safety.
- **Manual Operator Config**: Operator-owned Caddy blocks live in `sites/manual/*.caddy` and are never modified by Portcullis (read-only to the control plane).
- **Optional Provisioning**: Opt-in per-service creation of an isolated Postgres database/user with a random password returned once. The control plane never stores or logs it. The CLI can save it in an owner-only file. Deletion of a provisioned service fails closed (no automatic decommission).
- **DNS-01 TLS**: Modular DNS challenge support for staging/internal networks without public ports. Per-provider Caddyfile snippets for NameCheap, Cloudflare, and Route53.
- **Static File Serving**: Register static sites served directly by Caddy from `/srv/sites/<domain>`, without an app container.
- **Automatic Backups**: Nightly `pg_dump -Fc` of the registry **and** every registered service database (`docker/backup`, enabled via `--profile backup`). Each dump is staged privately, verified with `pg_restore --list`, and published atomically, with daily/weekly/monthly retention tiers (7/4/3). The sidecar receives only explicit database/schedule/retention settings, pins PostgreSQL 18 clients, and runs one validated daily `minute hour * * *` schedule at `BACKUP_TZ` (default Europe/Rome); any failed target fails the run nonzero and skips retention. The dashboard lists and downloads backups read-only.
- **On-Demand Dumps**: Session-authenticated, CSRF-protected dashboard action streaming a rate-limited `pg_dump -Fc` of a provisioned service database. No bearer token exists.
- **Explicit Migrations**: Committed versioned SQL migrations under `apps/control-plane/migrations/`, applied by a dependency-gated one-shot `migrate` Compose service; rerun-safe against the same fresh schema (ADR-0001).
- **Container Healthchecks**: Core containers monitored with Docker healthchecks (`caddy version`, `/healthz` (database-backed), `pg_isready`). The control plane starts only after migrations completed successfully.
- **Resource Limits**: Configured `mem_limit` and `cpus` on all containers to prevent runaway processes.
- **Log Rotation**: Docker `json-file` driver with `max-size: 10m, max-file: 3` on all containers.

## Version tracking

[VERSION](VERSION) contains the target version without the `v` prefix.
Portcullis uses annotated Git tags and local builds. The first release candidate is
`v0.1.0-rc.1`. See the [candidate checklist](docs/superpowers/plans/2026-12-27-first-release-candidate.md)
for the verification and tagging process.

```bash
make cli
./build/portcullis version
./build/portcullis version --json
```

`version` and `--version` identify the local executable without a socket or
login. Compare its `version` and `commit` with the control-plane build in
the signed-in dashboard footer. The Caddy, control-plane and backup images
carry `org.opencontainers.image.version` and `org.opencontainers.image.revision`.
The migration service shares the control-plane image.

| Source used by the build | Example version |
|---|---|
| Clean checkout at the matching annotated tag | `v0.1.0-rc.1` |
| Untagged commit or mismatched tag | `v0.1.0-rc.1+dev.0123456789ab` |
| Local changes, including untracked files | `v0.1.0-rc.1+dev.0123456789ab.dirty` |
| Source copy without Git metadata | `v0.1.0-rc.1+dev.unknown` |

Build from the repository root with `make cli` and `make build`. For a
custom Compose command, prefix it with `sh scripts/with-version.sh`.
The helper supplies the version and full Git revision as build arguments.
Plain `go build` and unwrapped Docker builds default to `dev` and `unknown`.
Rebuild after changing revisions or tagging. An existing image retains
the identity it had when built.

## Linux host CLI

Build the CLI from the same revision as the control plane with Go 1.27.
The command runs directly on the Linux host. The Compose definition and
control-plane image must both include the admin socket support. No schema
change is needed.

```bash
make cli
sudo install -Dm755 build/portcullis /usr/local/bin/portcullis
sudo portcullis status
sudo portcullis service list --json
```

`make install-cli` also supports `PREFIX` and `DESTDIR` for packaging.
The control-plane image includes the same binary at `/usr/local/bin/portcullis`.

### Register and manage services

```bash
sudo portcullis service create --domain app.example.com --container myapp --port 3000 --dry-run
sudo portcullis service create --domain host.example.com --host --port 8080
sudo portcullis service create --domain lan.example.com --lan 192.168.1.50 --port 9000
sudo portcullis service create --domain docs.example.com --static /srv/sites/docs
sudo portcullis service show host.example.com
sudo portcullis service edit host.example.com --port 4000 --client-ip-header X-Client-IP
sudo portcullis service delete docs.example.com --dry-run
sudo portcullis caddy validate
sudo portcullis caddy reload --dry-run
sudo portcullis backup list --json
```

- Select a service by ID or exact domain, including aliases. Quote wildcard
  labels. If a domain is ambiguous, use the ID from `service list`.
- Repeat `--domain` for aliases. On edit, supplied domains replace the
  entire list. Omitted settings persist when applicable. Use
  `--client-ip-header=` to clear the header. Switching to static clears
  proxy settings. Switching back requires an upstream and port.
- `--tls-mode` defaults to `acme` on creation. Other choices are `internal`,
  `namecheap_tls`, `cloudflare_tls` and `route53_tls`. Provider modes need the
  corresponding gateway build and configuration.
- Service dry runs perform registry input validation. Create and edit show
  the proposed Caddy block, with a placeholder ID on create. Delete checks
  eligibility. These previews make no writes, allocate no credentials and
  skip Caddy, so they cannot detect every conflict in the deployed config,
  check connectivity or prove database permissions. `caddy reload --dry-run`
  validates the current configuration without reloading it.
- Removing `--dry-run` applies the command immediately. Deletion refuses
  services with provisioned databases. `status` checks control-plane and
  registry readiness. `backup list` reads the existing archive inventory.
- Use `--json` before or after a command for one JSON object on stdout.
  Successful commands exit zero. Errors exit nonzero and include an `error`
  field in JSON mode. Passwords never appear in JSON command output.

### Provision a database

```bash
sudo install -d -m 0700 /root/portcullis-credentials
sudo portcullis service create --domain app.example.com --container myapp --port 3000 \
  --provision-db --credentials-file /root/portcullis-credentials/app.json --json
```

`--provision-db` is available on creation. Without a file, an interactive
terminal displays the generated password once. JSON and redirected output
require `--credentials-file` unless previewing. The CLI reserves a new
`0600` file before sending the command and writes `db_name`, `db_user` and
`password` as JSON. Keep it outside source trees, public sites and logs.
Choose an existing directory owned by the invoking effective user and
writable only by that user. The CLI refuses existing files, symlinks in
the path and destinations under the gateway's public `/srv/sites` mount.
A dry run checks the path syntax and public directory restriction without
opening or creating a file.

After a lost connection or failed credential handoff, inspect `service show`
before retrying. The service and database may already exist. The password
cannot be retrieved again. Arrange a password rotation if it was lost.
A compensation failure requires manual inspection of the registry, generated
configuration and database state.

### Local access and upgrades

Compose mounts `/run/portcullis` only into `control_plane`. The Linux socket
`/run/portcullis/admin.sock` has mode `0600`. Both peers verify the other
process has the same effective UID, normally root with standard Docker.
Treat access as full owner authority. Keep the directory dedicated to the
control plane, owned by that UID and protected from other writers. Check UID
mapping and mount permissions for rootless or remapped Docker deployments.

The CLI needs no dashboard passcode, registry credentials or Docker access.
It uses a short-lived session and CSRF token specific to the socket.
The dashboard and CLI share the same service lifecycle, lock and rollback
handling. Service reads wait for deployment or rollback to finish.
No CLI route is exposed over TCP. For standalone control planes,
set `PORTCULLIS_ADMIN_SOCKET` to an absolute path to enable the listener.
Leaving it unset disables the listener outside Compose. The client accepts
the same environment variable or `--socket PATH`.

## Reverse proxy targets

In **Add service** or **Edit service**, choose **Reverse proxy**, select an
upstream, and enter its HTTP port separately. TLS mode controls the public
site. Caddy uses plain HTTP to the upstream, including on port 443.

| Target | Address field | Example upstream |
|---|---|---|
| Docker container or DNS name | Name resolvable by Caddy | `web_app:3000` |
| Host machine | Leave empty, enter only the port | `host.docker.internal:8080` |
| LAN address | Private IPv4 or unique-local IPv6, without brackets | `192.168.1.50:9000` or `[fd12::5]:9000` |

For **Host machine**, Compose maps `host.docker.internal` to Docker's
[host gateway](https://docs.docker.com/reference/cli/dockerd/#configure-host-gateway-ip)
in the Caddy container. On Linux, bind the application to a private address
reachable through that gateway and restrict incoming traffic to the intended
Caddy peer. A listener bound only to host loopback is unreachable from a
bridge container. No new public port is required.

For **LAN address**, ensure Caddy has a route to the device and the device
allows connections from the gateway. IPv6 requires IPv6 connectivity.
Only publish HTTP services intended for public access. The dashboard rejects
loopback and public IP literals, known management names and port 2019. DNS
names are resolved by Caddy at request time, so use trusted names and enforce
network access with firewall rules. A successful save validates the Caddy
configuration and does not probe the upstream.

### Upgrade notes

**Before updating an existing checkout**, securely copy any required
manual routes from `sites/manual/` and local deployment reports from
`docs/verification/` outside the checkout. Git can remove previously
tracked files during an update. After updating, put the required blocks back
under `sites/manual/` and verify them before restarting or reloading Caddy.
The supplied rsync exclusions protect both site directories and local reports.

Active `*.caddy` files under `sites/manual/` and `sites/generated/` are now
ignored by Git. Back up operator files independently. Leave the generated
directory under control-plane management. No schema change is needed for
version tracking.

Rotate any credentials copied from earlier examples before upgrading.
The migrator and control plane reject the old example database password.
The control plane also rejects the old passcode and session signing key.
Coordinate database password rotation with PostgreSQL and all
clients. Editing the environment alone cannot change an initialized role.
Changing the session secret invalidates existing sessions.

- Static site roots must stay under `/srv/sites/`. Check existing roots for
  `.` and `..` path components, whitespace or control characters before
  editing. Use the direct path to the intended directory.
- The existing registry column holds all three target forms. No migration
  is required for these changes. Review existing targets against the rules
  above before editing. Existing generated files are left in place.
- Upgrade the Compose definition, root Caddyfile and control-plane image
  together. The gateway needs its new private network alias and host mapping.
  A dashboard reload alone cannot change container networking.
- The gateway and validation CLI receive an explicit set of domain, TLS and
  DNS provider settings. Check any custom manual snippets for dependencies
  on additional environment variables before rollout. The dashboard owner
  and registry credentials stay out of both Caddy environments.
- For Route 53, IAM roles need no change. If you previously supplied AWS keys
  in `.env`, use `PORTCULLIS_ROUTE53_ACCESS_KEY_ID`,
  `PORTCULLIS_ROUTE53_SECRET_ACCESS_KEY` and, for temporary credentials,
  `PORTCULLIS_ROUTE53_SESSION_TOKEN`. Compose maps these to the AWS names
  inside the containers so unrelated shell credentials stay private.
- Run a single control-plane instance per generated directory. Changes and
  manual reloads are serialized in that process. If recovery fails, inspect
  the registry, generated files and active configuration before retrying.

## Client IP headers and HTTP/3

Proxy services may opt into a **Client IP header** such as
`X-App-Client-IP`. Caddy overwrites that header with the direct
client address; the application must accept it only from its trusted Caddy
peer, never directly from arbitrary clients.

Caddy deliberately withholds that address for QUIC 0-RTT requests until
the TLS handshake completes. Services with this option therefore return
HTTP **425 Too Early** at the gateway, allowing clients to retry after the
handshake instead of forwarding an empty identity to the application.
Services without the option retain their existing routes. This uses
Caddy's `tls early_data` matcher, verified with the deployed Caddy 2.11.7.
See [Caddy's TLS matcher documentation](https://caddyserver.com/docs/caddyfile/matchers#tls).

After upgrading an existing control plane, save each affected service again
in the dashboard to regenerate, validate and reload its route through the
normal rollback-safe lifecycle. Do not edit generated Caddyfiles manually.

## Tech Stack

| Component | Technology |
|---|---|
| Gateway | Caddy (Alpine, custom build for DNS-01) |
| Control Plane | Go (net/http, server-rendered HTML, pgx) |
| Database | PostgreSQL 18 |
| Infrastructure | Docker + Docker Compose |

## Quick Start

Use a fresh clone on a Linux host with Docker Compose, Make and OpenSSL.
For a specific version, fetch tags and check out the chosen annotated tag
in that clone. A new checkout should contain no active tenant routes.

### 1. Prerequisite Networks
```bash
docker network create caddy_gateway
docker network create db_network
```

### 2. Environment Setup

For a **new installation only**, create a private environment file. This
example refuses to overwrite an existing file.

```bash
(umask 077; set -C; cat .env.example > .env)
```

Set `PORTCULLIS_DOMAIN` and choose the TLS mode. Generate **three separate**
values with `openssl rand -hex 32` and store them securely in `.env`.

| Required secret | Purpose |
|---|---|
| `DB_PASSWORD` | PostgreSQL password. Hex is safe in the connection URL. |
| `PORTCULLIS_PASSCODE` | Dashboard login |
| `PORTCULLIS_SESSION_SECRET` | Session signing, at least 32 bytes |

Compose rejects an empty or missing value before starting services.
The control plane also checks the signing secret length at startup.
Use `config --quiet` to avoid printing interpolated secrets.

### 3. Build and Start

```bash
docker compose config --quiet
make build
make up
```

Use `make up-all` to include the optional scheduled backup sidecar.

The `migrate` service applies the committed SQL migrations to the fresh
database and exits; `control_plane` depends on it completing successfully
before it starts. The registry database is disposable by design (ADR-0001):
re-running against the same fresh schema is safe, but no legacy data is
migrated.

### 4. Verify Startup

```bash
docker compose ps -a
docker logs --tail 100 portcullis_control_plane
docker compose exec -T control_plane portcullis status --json
```

Expected: `control_plane` healthy (`/healthz` returns 200 only when the
registry database answers), `migrate` exited 0.

## Isolated disposable smoke

`docker-compose.smoke.yml` runs the full stack (fresh database, migrations,
Go control plane, Caddy) in an isolated project — no host ports, no external
networks, no bind mounts into `./data` or `./sites`. It can never touch a
live deployment:

```bash
(
  set -eu
  project="portcullis-smoke-$(openssl rand -hex 8)"
  PORTCULLIS_PASSCODE=$(openssl rand -hex 16)
  PORTCULLIS_SESSION_SECRET=$(openssl rand -hex 32)
  DB_PASSWORD=$(openssl rand -hex 16)
  export PORTCULLIS_PASSCODE PORTCULLIS_SESSION_SECRET DB_PASSWORD
  export DB_USER=smoke_owner DB_NAME=smoke_registry
  export PORTCULLIS_DOMAIN=staging.localhost CADDY_TLS_MODE=internal
  smoke_compose() {
    sh scripts/with-version.sh docker compose --env-file /dev/null -f docker-compose.smoke.yml -p "$project" "$@"
  }
  trap 'smoke_compose down -v && docker image rm "$project-control-plane:smoke"' EXIT
  smoke_compose build control_plane
  smoke_compose up -d --no-build
  # The disposable project keeps its socket inside the container.
  smoke_compose exec -T control_plane portcullis version --json
  smoke_compose exec -T control_plane portcullis status --json
)
```

## Staging rsync deployment

For Heimdall-style staging deploys, sync from the repository root with `.rsyncignore` so runtime state is preserved:

```bash
rsync -az --delete --exclude-from=.rsyncignore \
  ./ \
  dietpi@Heimdall:/srv/portcullis/
```

The ignore file protects local dependencies, build outputs, secrets, Postgres data, and operator/runtime Caddy state.

After an approved update, run `make build` and `make up` from the server
checkout. rsync excludes `.git`, so a source-only deployment reports
`+dev.unknown`. Build from a tagged Git checkout for a precise revision.

**Cutover is a destructive, separately authorized operation** — see
`Projects/Portcullis/runbooks/` in the Piren vault for the reviewed
cutover/rollback runbook. Do not reset or migrate the existing database
without explicit steward approval.

## DNS-01 Configuration

Portcullis supports these TLS modes:

```text
acme
internal
namecheap_tls
cloudflare_tls
route53_tls
```

For staging/internal networks without public port 80, use DNS-01:

```env
# .env
CADDY_TLS_MODE=namecheap_tls    # or cloudflare_tls, route53_tls
CADDY_DNS_PROVIDER=namecheap    # for Docker image build
NAMECHEAP_API_KEY=your_api_key
NAMECHEAP_API_USER=your_username
```

Rebuild both the gateway and the control plane with `make build` so the
validator and gateway use the same provider plugin.

## Wildcard certificate spike

Wildcard support is intentionally a staging spike before it becomes a dashboard feature. Use the committed safe template and runbook:

```text
sites/manual/wildcard-spike.caddy.example
docs/p6-wildcard-certificate-spike.md
```

The template is not imported by default. Copy it to `sites/manual/wildcard-spike.caddy` only on Heimdall when ready to prove DNS-01 wildcard issuance.

## Service Migration (graduation)

When a provisioned service outgrows Portcullis and moves to its own VPS, use the **On-Demand Dump** dashboard action (owner session + CSRF) to stream a `pg_dump -Fc` archive, then pipe it into `pg_restore` on the new host:

```bash
pg_restore -h localhost -U postgres -d new_db service.dump
```

The dump is rate-limited to one per service per five minutes and carries no bearer token.

## Development

From the repository root, run `bash scripts/test-install.sh` to check the
Git index and parse Compose with disposable credentials. It requires Bash,
Python 3, OpenSSL and Docker Compose. Run `bash scripts/test-version.sh` to
verify version selection in a temporary Git repository. Neither starts a
service.

- Go control plane: see `apps/control-plane/README.md`.
- Agent briefing for working on this code: [AGENTS.md](./AGENTS.md).
