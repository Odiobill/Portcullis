# Configurable client IP header — Spiderman verification

Verified on 16 November 2026 following explicit user approval to implement,
test and deploy this change for IndieNexus.

## Source and runtime

- Feature source: `a49a2aaa26eafcd1d570e66e54685457c1980c37`.
- Validation correction/deployed source: `06fee75007e8b5b489f226446d4233e723792511`.
- Local branch and deployed checkout branch: `codex/client-ip-header`.
- Deployed image: `portcullis-control-plane:client-ip-06fee75`, ID
  `sha256:a7dda2726384d28238f1787f293f25a0c17bc849fb64a5d8b02ddf6970c661c1`.
- Preserved runtime base: `sha256:4372eed916d596f3aacd88aea650eccf02177a0f9cc84287a6f388e05956e0b9`.
- Only `/usr/local/bin/control-plane` changed in that runtime. The executable
  embeds the new migration and templates, with a clean source revision stamp.
- Caddy remains 2.11.7; its SHA256 is
  `678ade3bfc088749c81a681adc603333ee0bb023b6a6cfe3c0f58bef8ff854e9`,
  equal in the new control plane, preserved old control plane and gateway.
- PostgreSQL client/server remain 18.3. No database/gateway upgrade occurred.

## Checks actually run

- Unchanged baseline Go test suite passed.
- New tests first failed because `ClientIPHeader` did not exist, then passed
  after the registry, persistence, generator and form changes.
- Fresh code review found boundary controls were removed by `TrimSpace`
  rather than rejected. A reproducing create/edit test failed; normalization
  was narrowed to ordinary spaces and the test passed. No finding remains.
- Containerized Go 1.27.4: full normal and race suites, `go vet ./...`,
  `go build ./...`, clean `gofmt -l .` and `git diff --check` passed.
- Disposable PostgreSQL 18.3 registry: original migration, two existing
  proxy/static rows, new binary migration applied once, rerun applied zero.
  Existing rows/database identifiers remained intact with NULL headers;
  database constraints rejected invalid names and static header settings.
- Isolated Caddy 2.11.7 runtime fixture: IPv4 and IPv6 requests, each with
  ordinary, forged, duplicate and Connection-nominated custom header input.
  All eight requests reached the echo upstream with exactly the socket
  client's IP. Fixture containers/network/anonymous volumes were removed.

## Rollout and rollback

The first attempt used unsupported `docker compose run --no-build`; it
failed before migration. Automatic rollback restored the old control plane;
health passed and the new column was confirmed absent. The corrected run
used `run --rm --no-deps --pull never migrate` and a fresh backup.

The successful run stopped only the control plane, made a private registry
dump and checked its archive listing, applied one additive migration, then
started the reviewed control-plane image. Existing service rows were
unchanged. Caddy, PostgreSQL, backup, Fief and Syncthing retained their exact
container IDs, images and start times. Dashboard returned 303, Fief 307,
and the checked personal static sites 200.

Protected rollback materials (including the registry dump and live config):
`/home/davide/.local/share/portcullis-rollouts/20261116-client-ip-06fee75-retry1`
on Spiderman. These are private local backups, not a claim of encryption or
off-host disaster recovery. The source bundle is also preserved there.

The live Compose file retains its pre-existing backup bind override.
`/srv/portcullis/compose.client-ip.yaml` selects the exact versioned image;
`portcullis-control-plane:latest` also points to the reviewed image, so
ordinary later Compose usage does not silently select the prior binary.

To restore the old binary, use the saved rollback override with the live
Compose file and `up -d --no-deps --no-build control_plane`. Keep the additive
nullable column. Do not automatically restore the registry or run a down
migration. An old editor does not understand configured client-IP headers;
restore feature-capable code before editing such a service after rollback.

The IndieNexus-specific www redirect is a separate operator-managed file;
the header feature never edits manual sites. Application activation and
provider acceptance are recorded in the IndieNexus deployment guide.
