# Working on Portcullis

Portcullis manages public services behind Caddy. **The development VPS also
hosts a live Portcullis deployment.** Keep all development in a separate
Git checkout. Treat `/srv/portcullis` as production, even when it contains
a Git repository. Development access grants no authority over live services.

## Start a new Codex session

1. Use a dedicated checkout of [Odiobill/Portcullis](https://github.com/Odiobill/Portcullis)
   owned by the development user, for example `~/src/Portcullis`. In Codex
   Web UI register the checkout's absolute path. Confirm project trust in
   the server's Codex CLI. Never register the deployment as a workspace.
2. Run `pwd -P`, `git rev-parse --show-toplevel`, `git status --short --branch`
   and `git log -1 --oneline`. Confirm the development path, branch and
   expected revision before editing. Review local diffs and coordinate with
   other sessions. A fresh clone omits uncommitted work and local-only commits.
3. Start with the [README](README.md), [changelog](CHANGELOG.md) and relevant
   tests. The [first candidate checklist](docs/superpowers/plans/2026-12-27-first-release-candidate.md)
   is historical. `v0.1.0-rc.1` was tagged at `99a7482` on 2026-12-27.
   Continue development from `main` unless directed otherwise. The current
   focus is release stabilization. M2 features are deferred.
4. The Piren vault at `Projects/Portcullis/` holds project decisions. When
   available, consult `index.md`, `decisions/` and the relevant `runbooks/`.
   Older paths, revisions and rollout notes can be stale. Use this guide
   and the checked-out source for routine development if the vault is
   unavailable. Ask the owner about unresolved decisions or conflicts.

## Protect the shared host

- A separate directory or Compose project name alone cannot isolate
  `docker-compose.yml`. It uses fixed image tags and container names,
  external networks, public ports and a host admin socket. The override
  `docker-compose.local.yml` also publishes the dashboard and database.
  Do not build or run either configuration for development. Avoid stack
  Make targets including
  `build`, `up`, `down`, `restart`, `clean` and `db-reset`.
- Treat `/run/portcullis/admin.sock` as full owner access. Even `status` and
  `--dry-run` contact the control plane. Use only the local version command
  below on the host. Keep integration commands inside the disposable stack.
- Never inspect or operate a running deployment without separate, explicit
  owner authorization. This includes pulling into it, syncing files, installing
  the CLI, deploying, cutting over, reloading Caddy, migrating or resetting
  an existing database, restoring backups and deleting volumes or data.
  Review the [upgrade notes](README.md#upgrade-notes) and applicable runbook
  before any authorized rollout. A gateway change can interrupt Codex Web UI.
- Leave `.env`, `data/`, active files in `sites/manual/` and `sites/generated/`,
  and private reports in `docs/verification/` alone. Never copy them into a
  development checkout, commit them or include them in a handoff. Preserve
  the exclusions in `.gitignore` and `.rsyncignore`.

## Development and verification

Use Linux, Git, Go 1.27 (see [go.mod](apps/control-plane/go.mod)), a C
compiler with cgo enabled for race tests, Bash, Make, Python 3, OpenSSL and
Docker Compose. No live database, Docker daemon or `.env` is needed for
the following checks. The first Go run needs module downloads or a populated
cache. Admin tests create temporary Unix sockets. If sandbox permissions
block them, request permission for the tests and keep the peer checks intact.

For every production behavior change, write a focused test, watch it fail
for the expected reason, then make it pass. Inject fakes for commands, pools,
executors and clocks. Unit tests must never contact PostgreSQL or run real
Caddy or pg_dump commands.

Run from the repository root before committing. Expect no output from
`gofmt -l`. The install script checks both Compose profiles with disposable
credentials. Plain `docker compose config` can print secrets.

```sh
(
  set -e
  cd apps/control-plane
  go version
  gofmt -l .
  go test ./... -count=1
  go test ./... -race -count=1
  go vet ./...
  go build ./...
  cd ../..
  bash scripts/test-install.sh
  bash scripts/test-version.sh
  bash docker/backup/tests/backup_test.sh
  make cli
  ./build/portcullis version --json
  git diff --check
  git status --short --branch
)
```

For integration tests use only the README's [isolated disposable smoke procedure](README.md#isolated-disposable-smoke).
Check the Docker context first. Use standalone `docker-compose.smoke.yml`,
`--env-file /dev/null`, fresh credentials and a unique project name. Keep
the socket inside the container, with no host ports, external networks or
runtime bind mounts. Clean up only that run's project, volumes and image.

## Architecture and invariants

- [Go control plane](apps/control-plane/README.md) (`portcullis/control-plane`).
  `main.go` wires the server and migrator. `internal/server` serves English
  HTML via `net/http` and templates. Keep the UI server-rendered, without a
  client framework or i18n routing. `internal/config` fails closed. Keep
  operator secrets in the environment and out of source, logs, arguments,
  test fixtures and error messages.
- `internal/session` uses expiring HMAC-signed owner sessions with HttpOnly,
  SameSite, path-scoped cookies and Secure under TLS. Verify session-bound
  CSRF tokens for mutations. The Linux CLI in `cmd/portcullis` uses
  `internal/admin` with a separate short-lived session and CSRF token, a
  mode 0600 Unix socket and matching effective UIDs on both ends. Never
  expose CLI routes over TCP.
- Dashboard and CLI share one `internal/registry` lifecycle. Serialize writes
  and reloads. Reads wait for deployment or recovery. Preserve rollback of
  generated Caddyfiles and registry compensation. Only the control plane
  writes generated routes. Manual routes are operator-owned and read-only.
  Never report failed compensation as success. Require manual inspection.
- Keep static roots under `/srv/sites/`. Preserve validation of domains,
  container/DNS, host and private LAN proxy targets, reserved management
  addresses and port 2019. When client IP forwarding is enabled, Caddy
  overwrites the selected header and returns HTTP 425 for TLS early data.
- The root `Caddyfile` binds admin to `portcullis-admin:2019` on the private
  management network. `internal/caddyops` uses fixed-argument `caddy validate`
  and `caddy reload` (target `caddy:2019`). Never publish admin, call its API
  directly or mount the Docker socket. Match DNS-01 plugins in the gateway
  and validator. Keep owner and database secrets out of Caddy's environment.
- Use pgx with PostgreSQL 18 and explicit versioned SQL in `migrations/`,
  without an ORM. The registry starts from a fresh schema. Compose waits
  for a healthy `portcullis_db` and successful one-shot `migrate` before
  starting `control_plane`. Both Go services share one image.
  `internal/provision` verifies optional project credentials before handoff.
  Reveal the password once via the dashboard, interactive terminal or a new
  0600 file outside source trees and public paths. Never put it in CLI JSON output.
  Refuse deletion of services with provisioned databases.
- Keep the Caddy log viewer and backup browser read-only. The optional
  `docker/backup` sidecar (`--profile backup`) alone creates, verifies and
  retains scheduled archives. Neither component restores them. On-demand
  dumps use authenticated, rate-limited dashboard POSTs with CSRF and
  fixed-argument `pg_dump -Fc`. Keep them off the CLI and bearer-token APIs.

## Release and handoff

Keep user-facing changes under **Unreleased**. `VERSION` and
`scripts/with-version.sh` supply build metadata to `internal/buildinfo` and
image labels. Only a clean checkout at the matching annotated tag reports
the exact release. Never move a published tag. Publishing and deployment
require separate approval.

When handing off, report the branch, commit, local-only changes, checks run
or skipped and remaining work. Verify the intended revision is available
to the other installation before assuming it can continue from a fresh clone.
