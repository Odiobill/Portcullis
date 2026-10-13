#!/bin/bash
# retention.sh — prune old backups per the 7/4/3-style retention policy.
#
# Standalone/manual entry point. It shares the run lock with backup.sh, so a
# manual prune can never race an in-flight run's publication, and it only
# ever touches recognized published artifacts inside validated per-database
# directories. Symlinked directories are refused.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib.sh
. "$SCRIPT_DIR/lib.sh"

LOG_PREFIX="retention"

BACKUP_DIR="${BACKUP_DIR:-/backups}"
RETENTION_DAILY="${RETENTION_DAILY:-7}"
RETENTION_WEEKLY="${RETENTION_WEEKLY:-4}"
RETENTION_MONTHLY="${RETENTION_MONTHLY:-3}"

if ! valid_absolute_backup_dir "$BACKUP_DIR"; then
  log_error "BACKUP_DIR must be a safe absolute path"
  exit 2
fi
if [ -L "$BACKUP_DIR" ]; then
  log_error "BACKUP_DIR must not be a symlink"
  exit 2
fi
for value in "$RETENTION_DAILY" "$RETENTION_WEEKLY" "$RETENTION_MONTHLY"; do
  if ! valid_retention "$value"; then
    log_error "retention values must be non-negative integers"
    exit 2
  fi
done
if [ ! -d "$BACKUP_DIR" ]; then
  log_error "the backup directory is not available"
  exit 1
fi
if ! ensure_metadata_dir "$BACKUP_DIR"; then
  log_error "cannot prepare the private metadata directory"
  exit 1
fi
if ! acquire_run_lock "$BACKUP_DIR"; then
  log_error "another run holds the lock; refusing to prune concurrently"
  exit 3
fi

if ! retention_prune "$BACKUP_DIR" "$RETENTION_DAILY" "$RETENTION_WEEKLY" "$RETENTION_MONTHLY"; then
  log_error "retention prune failed"
  exit 1
fi

log_info "retention complete"
exit 0
