# Changelog

Portcullis uses semantic versions and annotated Git tags. Changes stay
under **Unreleased** until the corresponding tag exists. The first
candidate target is `v0.1.0-rc.1`.

## Unreleased

### Added

- English owner dashboard and Linux administration CLI for static sites,
  container and DNS proxies, Docker host listeners and private LAN addresses.
- Multiple domains, selectable TLS modes, optional client IP forwarding,
  generated Caddy configuration and operator-managed site blocks.
- Optional per-service PostgreSQL databases with verified, one-time
  credentials. The CLI supports JSON, dry runs and private credential files.
- Optional scheduled backups, read-only archive browsing and authenticated
  on-demand database dumps.
- Local `portcullis version` and JSON output, authenticated dashboard build
  information and OCI version and revision labels on project images.

### Changed

- Builds use the root `VERSION` file and Git state. Untagged, dirty and
  source-only builds carry development identifiers.
- Active `*.caddy` site blocks are operator state. Fresh clones include
  empty site directories and an inactive wildcard example.

### Fixed

- Registry reads wait for deployment and compensation. Failed Caddy changes
  preserve the previous configuration when recovery succeeds.
- Ambiguous CLI arguments and duplicate socket fields fail before mutation.

### Security

- Compose rejects missing or empty database, owner and session secrets.
  The example environment leaves all three blank. The control plane rejects
  the old example credentials and the migrator rejects the old database
  password. Registry URL parsing errors omit connection details.
- Staging sync excludes local environment overrides. Disposable smoke
  projects each build their own control-plane image.
- The gateway management network and owner-only CLI socket stay private.
  The dashboard and CLI share mutation checks and rollback handling.
- Credential output refuses public site paths, symlinks and existing files.

### Upgrade notes

**Before updating a Git checkout**, read the [upgrade notes](README.md#upgrade-notes).
Git may remove previously tracked manual routes and local deployment
reports during the update. Preserve any required files outside the checkout first.
Replace any credentials copied from an older example using the appropriate
rotation procedure. Milestone 1.6 adds no database migration.
