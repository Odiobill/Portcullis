# Portcullis control plane

The Go control plane serves an authenticated owner dashboard and a
[local administration CLI](../../README.md#linux-host-cli). Both use
short-lived or expiring signed sessions, CSRF checks and the same registry
lifecycle. The CLI uses a separate owner-only Linux socket.

## Build and run

Follow the [installation guide](../../README.md#quick-start) to configure
PostgreSQL, Caddy and the owner secrets. For configuration outside Compose,
see the [runtime reference](#runtime-configuration-reference) below.

From the repository root, `make cli` and `make build` embed the same
[version information](../../README.md#version-tracking) in both Go binaries.
Use `build/portcullis version --json` for the local CLI. The authenticated
dashboard footer identifies the running control plane. Both values are
embedded at compile time. Plain Go builds report `dev` and `unknown`.

## Test

```sh
go test ./...
go build ./...
```

## Registry schema, Caddyfile core, and service lifecycle (Slices 2–3)

- Versioned SQL migrations live in `migrations/` (`000001_create_services.up.sql` / `.down.sql`),
  defining the fresh Postgres `services` registry (ADR-0001 fresh-database
  direction; no legacy-schema compatibility). They are **not** applied by these slices.
- `internal/registry` validates proxy/static services (unsafe inputs and Caddy-injection
  attempts fail closed), deterministically generates Caddy site blocks (`import <tls-mode>`,
  `reverse_proxy`, `root *` + `file_server`), and deploys/removes generated files atomically
  inside one configured generated directory with an injected validate/reload `Operator`.
  Any validate/reload failure rolls back the prior file state and re-applies the prior active
  config; the original failure is returned. `sites/manual` is never touched; a generated
  directory at or beneath `manual` is rejected fail-closed.
- `internal/registry/repo.go` is the pgx persistence boundary (parameterized queries only,
  injectable `Executor`, no live connection in these slices). `internal/registry/lifecycle.go`
  orchestrates create/edit/delete across the repository and the Store with explicit
  compensation; a compensation failure surfaces as `*CompensationError`, never success.
- `internal/session/csrf.go` provides session-bound HMAC CSRF tokens; every lifecycle
  mutation route verifies them before any repository or Caddy effect.
- **Dependency rationale:** `github.com/jackc/pgx/v5` is the deliberate persistence driver
  required by ADR-0001 (see go.mod comment). The repository is fully tested against an
  in-memory pgx double; no database is connected to, migrated, or reset in these slices.

Out of scope for Slices 2–3: applying migrations, Caddy execution, backups, Compose wiring,
and deployment (see `Projects/Portcullis/go-replacement-work-slices.md`).

## Backup browser (Slice 4b, B2)

`internal/backups` is a read-only browser over one configured absolute
backup directory (default `/backups`). It lists the documented one-level
store: safe legacy root archives plus recognized
`<database>/<YYYY-MM-DD>.dump`, `weekly-<YYYY-MM-DD>.dump`, and
`monthly-<YYYY-MM-DD>.dump` artifacts for validated database directories.
Results are newest first with a deterministic database/name tie-break, and
a download is selected by exactly one root basename or exactly
`database/basename` (`GET /backups/{name}` or
`GET /backups/{db}/{name}`) after owner-session verification. Headers always
use the validated artifact basename, never the raw selection.

Containment is descriptor-relative: the root is opened with
`O_DIRECTORY|O_NOFOLLOW`, each database directory is opened relative to that
descriptor with `O_DIRECTORY|O_NOFOLLOW`, and each artifact is opened
relative to the directory descriptor with `O_NOFOLLOW|O_NONBLOCK|O_CLOEXEC`,
verifying regularity on the opened descriptor. A final-component
`O_NOFOLLOW` alone would not stop an intermediate directory swap; holding
the descriptors does.

Hidden entries, `.portcullis` metadata, private staging, run locks, attempt
status files, temporary/unfinished files, symlinks, directories, FIFOs, and
other non-regular entries are never listable or downloadable. Listing is
bounded (`MaxDatabases`, `MaxRootArtifacts`, `MaxArtifactsPerDatabase`,
`MaxListedArtifacts`, and a per-directory entry cap); exceeding a bound is
an explicit `ErrLimitExceeded` state, never a misleading empty or truncated
inventory. All failures return bounded English errors without host paths.
Downloads stream with `application/octet-stream`, safe attachment
disposition, and correct length. No backup creation, deletion, retention,
restore, or upload exists, and no backup-trigger endpoint is exposed.

## Opt-in project database provisioning (Slice 4c1)

`internal/provision` derives server-owned database/role names from the
opaque service ID, generates a cryptographically random alphanumeric
password, and executes the PostgreSQL administration statements
(`CREATE ROLE`/`CREATE DATABASE`/`GRANT`) through an injected executor.
Identifiers are strictly validated and quoted; the generated password
never appears in errors or logs and is shown exactly once on an
authenticated no-store credential page. `registry.Lifecycle.
CreateProvisioned` orchestrates registry/Caddy/provisioner: provisioning
failure removes the service again via the accepted compensation path,
and failed compensation surfaces as `*CompensationError`. Deleting a
service that carries provisioned DB identifiers fails closed (409):
automatic database decommissioning is intentionally not implemented.

## Session-authenticated migration dumps (Slice 4c2)

`internal/dump` provides a session+CSRF-protected, rate-limited
`pg_dump -Fc` streaming boundary. The target service is resolved only
through the injected registry; the argument array is fixed and
shell-free (`--host`, `--user`, `-Fc`, `--no-password`, database name)
with credentials — when a deployment supplies one — flowing only via
the environment hook, never arguments. At most one dump per service per
five minutes (in-memory limiter; resets on process restart; rejected
attempts never consume quota). Successful starts stream
`application/octet-stream` with safe attachment disposition; the child
process is terminated on client disconnect, and post-header process
failures are logged without secrets and abort the HTTP response so a
partial archive cannot appear complete. No bearer-token authentication exists.

## Compose runtime wiring (Slice 5)

`main.go` is the production runtime for the Compose `control_plane` service.
Startup wiring is explicit and fails closed:

1. `config.LoadRuntime()` — passcode, session secret, and the registry
   database URL are mandatory; every path defaults to the accepted
   deployment boundary (generated Caddyfile directory, Caddyfile, private
   admin endpoint `caddy:2019`, Caddy log, backup directory). Relative
   directories are rejected.
2. `pgxpool` connects to the fresh registry database and must answer a ping,
   or the process exits.
3. Dependencies are constructed exactly as accepted in Slices 2–4: the
   Caddy validate/reload operator, the read-only log reader, the
   generated-only Caddyfile store (`sites/manual` is never part of its
   configuration), the pgx repository and lifecycle (with the optional
   provisioner attached), the read-only backup browser, and the
   fixed-argument `pg_dump` boundary. The dump host/user derive from the
   registry DSN; credential material flows only through the child
   environment hook, never through arguments.

### Migrations: `control-plane migrate`

The `migrate` subcommand applies the committed versioned SQL migrations from
the embedded `migrations/` directory. Each migration runs in its own
transaction and is recorded in `schema_migrations`; already-recorded
versions are skipped, so reruns (Compose retries/restarts) are safe no-ops.
This is the only migration mechanism; no legacy-data compatibility path exists.

### Health

`GET /healthz` is an unauthenticated readiness probe returning `200 ok` only
when the registry database answers a ping (2-second timeout), so the
container never advertises a ready registry before the schema is usable.

### Runtime configuration reference

Both the migrator and the control plane parse the registry URL before
connecting. They reject the previous example password and omit the URL
from parsing errors. The control plane also rejects blank owner secrets
and credentials copied from the old example. The migrator needs only
`PORTCULLIS_DATABASE_URL`.

| Variable | Meaning | Default |
| --- | --- | --- |
| `PORTCULLIS_PASSCODE` | Owner passcode (required). | — |
| `PORTCULLIS_SESSION_SECRET` | Session signing secret, ≥32 bytes (required). | — |
| `PORTCULLIS_DATABASE_URL` | PostgreSQL URL of the fresh registry database (required). | — |
| `PORTCULLIS_GENERATED_DIR` | Writable generated-Caddyfile directory (absolute). | `/etc/caddy/sites/generated` |
| `PORTCULLIS_CADDY_CONFIG` | Root Caddyfile for validate/reload. | `/etc/caddy/Caddyfile` |
| `PORTCULLIS_CADDY_ADMIN` | Private Caddy admin endpoint. | `caddy:2019` |
| `PORTCULLIS_CADDY_LOG` | Caddy log file for the bounded reader. | `/var/log/caddy/portcullis.log` |
| `PORTCULLIS_BACKUP_DIR` | Read-only backup directory. | `/backups` |
| `PORTCULLIS_ADDR` | HTTP listen address. | `:8080` |
| `PORTCULLIS_ADMIN_SOCKET` | Absolute path for the owner-only CLI socket. | Disabled outside Compose, `/run/portcullis/admin.sock` in Compose. |

Secrets are supplied via the environment only; they never appear in logs,
arguments, or source fixtures. The Docker image (`Dockerfile`) is a static
CGO-disabled Go build on Alpine with the `caddy` binary (validate/reload)
and a version-matched `postgresql18-client` (`pg_dump`) installed.

## Routing and recovery

The [proxy target guide](../../README.md#reverse-proxy-targets) covers
Docker names, the Docker host and private network addresses. Proxy targets
share the existing `proxy_container` and `proxy_port` columns. The address
is stored without brackets. The generator adds IPv6 brackets when joining
the port. The target selector is derived from the stored address.

All mutations and manual Caddy reloads pass through a single process-local
gate. Queued work honors request cancellation. Recovery after a failed
deployment uses an independent, bounded registry context. Restoring a file,
validating the restored configuration or reloading it can all fail, and
each failure requires manual inspection. Recovery never reloads a
configuration that failed validation.

The HTTP server allows 5 seconds for headers, 20 seconds to read a request,
3 minutes for ordinary response writes and 1 minute of idle time. Authenticated
dashboard operations have a 90-second context. Backup downloads and dumps
have separate one-hour limits. Each Caddy command has a 15-second deadline
independent of client cancellation so recovery can finish. The production
runner discards raw CLI diagnostics to keep provider credentials out of logs.

## Optional upstream client IP header

Proxy services can set **Client IP header (optional)** in the create/edit form.
Caddy then overwrites that upstream request header with the direct connecting
client's IP using `{http.request.remote.host}`. The value cannot be supplied by
the caller. For example, set `X-App-Client-IP` and configure the application
to trust that header only from the Caddy peer address. Header names are case-insensitive.

Leave the setting blank to preserve the existing proxy output. Static services,
unsafe names, HTTP framing/routing headers and standard forwarding headers are
rejected. A CDN or additional proxy requires a separate trust-chain design.
Run the versioned registry migration before starting an updated control plane.
The migration adds a nullable column and preserves all existing services.
