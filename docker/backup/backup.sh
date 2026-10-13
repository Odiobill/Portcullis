#!/bin/bash
# backup.sh — dump the registry database plus every registered service
# database into the existing one-level layout.
#
# Reliability contract (ADR-0003 / backup-and-provisioning-update-plan):
#   * required database configuration fails closed (no change_me fallback);
#   * discovery uses noninteractive psql that stops on SQL errors, and a
#     discovery failure is never reported as an empty registry;
#   * the registry is always a required target, even with zero services;
#   * targets are deduplicated and validated before any file/process effect;
#   * every dump is staged privately, verified with pg_restore --list, then
#     published atomically, so a partial or unverified file is never exposed;
#   * a failed target fails the run while successful siblings may remain;
#   * retention runs only after a fully successful run and shares the run
#     lock with publication.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib.sh
. "$SCRIPT_DIR/lib.sh"

LOG_PREFIX="backup"

BACKUP_DIR="${BACKUP_DIR:-/backups}"
MANAGER_DB="${MANAGER_DB:-}"
PGHOST="${PGHOST:-}"
PGUSER="${PGUSER:-}"
PGPASSWORD="${PGPASSWORD:-}"
PGPORT="${PGPORT:-5432}"
RETENTION_DAILY="${RETENTION_DAILY:-7}"
RETENTION_WEEKLY="${RETENTION_WEEKLY:-4}"
RETENTION_MONTHLY="${RETENTION_MONTHLY:-3}"

config_error() {
  log_error "configuration error: $1"
  exit 2
}

# --- fail-closed configuration -------------------------------------------
if [ -z "$PGHOST" ]; then config_error "PGHOST is required"; fi
if [ -z "$PGUSER" ]; then config_error "PGUSER is required"; fi
if [ -z "$PGPASSWORD" ]; then config_error "PGPASSWORD is required"; fi
if [ "$PGPASSWORD" = "change_me" ]; then config_error "PGPASSWORD must not be the placeholder value"; fi
if [ -z "$MANAGER_DB" ]; then config_error "MANAGER_DB is required"; fi
if ! valid_db_name "$MANAGER_DB"; then config_error "MANAGER_DB is not a safe database name"; fi
for value in "$RETENTION_DAILY" "$RETENTION_WEEKLY" "$RETENTION_MONTHLY"; do
  if ! valid_retention "$value"; then
    config_error "retention values must be non-negative integers"
  fi
done
if ! valid_absolute_backup_dir "$BACKUP_DIR"; then
  config_error "BACKUP_DIR must be a safe absolute path"
fi
if [ -L "$BACKUP_DIR" ]; then
  config_error "BACKUP_DIR must not be a symlink"
fi

export PGHOST PGUSER PGPASSWORD PGPORT

if ! mkdir -p -- "$BACKUP_DIR" 2>/dev/null; then
  log_error "cannot create the backup directory"
  exit 1
fi
chmod 750 -- "$BACKUP_DIR" 2>/dev/null || true
if ! ensure_metadata_dir "$BACKUP_DIR"; then
  log_error "cannot prepare the private metadata directory"
  exit 1
fi
if ! ensure_staging_dir "$BACKUP_DIR"; then
  log_error "cannot prepare the private staging directory"
  exit 1
fi

# One lock spans dump, verification, publication and retention.
if ! acquire_run_lock "$BACKUP_DIR"; then
  log_error "another backup run holds the run lock; refusing to race"
  exit 3
fi

TODAY="$(date +%Y-%m-%d)"
WEEKDAY="$(date +%u)"
DOM="$(date +%d)"

# --- discovery ------------------------------------------------------------
# psql -X ignores any psqlrc, ON_ERROR_STOP turns a SQL error into a
# nonzero exit, and -t -A yields one bare name per line. The client stderr
# is captured to a private file and deliberately never echoed.
DISCOVERY_OUT="$(staging_dir "$BACKUP_DIR")/.discovery.$$.out"
DISCOVERY_ERR="$(staging_dir "$BACKUP_DIR")/.discovery.$$.err"
cleanup_discovery() { rm -f -- "$DISCOVERY_OUT" "$DISCOVERY_ERR"; }

if ! psql -X -q -t -A -v ON_ERROR_STOP=1 -d "$MANAGER_DB" \
  -c "SELECT db_name FROM services WHERE db_name IS NOT NULL" \
  >"$DISCOVERY_OUT" 2>"$DISCOVERY_ERR"; then
  cleanup_discovery
  log_error "registry discovery failed; refusing to treat it as an empty registry"
  record_attempt "$BACKUP_DIR" "$TODAY" "failed" || true
  exit 1
fi

RAW_SERVICES=()
if [ -s "$DISCOVERY_OUT" ]; then
  while IFS= read -r line; do
    RAW_SERVICES+=("$line")
  done < "$DISCOVERY_OUT"
fi
cleanup_discovery

# --- deduplicated, validated target list ---------------------------------
TARGETS=()
declare -A SEEN=()

add_target() {
  local name="$1"
  if [ -z "$name" ]; then
    return 0
  fi
  if ! valid_db_name "$name"; then
    log_error "registry discovery returned an unsafe database name; refusing to continue"
    return 1
  fi
  if [ -z "${SEEN[$name]:-}" ]; then
    SEEN["$name"]=1
    TARGETS+=("$name")
  fi
  return 0
}

if ! add_target "$MANAGER_DB"; then
  record_attempt "$BACKUP_DIR" "$TODAY" "failed" || true
  exit 1
fi
for name in "${RAW_SERVICES[@]}"; do
  if ! add_target "$name"; then
    record_attempt "$BACKUP_DIR" "$TODAY" "failed" || true
    exit 1
  fi
done

# --- per-target dump / verify / publish ----------------------------------
# publish_copy atomically installs a weekly/monthly copy from an already
# verified published archive.
publish_copy() {
  local source="$1"
  local destination="$2"
  local tmp
  tmp="$(staging_dir "$BACKUP_DIR")/.copy-$$-$(basename -- "$destination")"
  rm -f -- "$tmp"
  if ! cp -p -- "$source" "$tmp"; then
    rm -f -- "$tmp"
    return 1
  fi
  chmod 640 -- "$tmp" 2>/dev/null || true
  if ! publish_atomic "$tmp" "$destination"; then
    rm -f -- "$tmp"
    return 1
  fi
  return 0
}

dump_one() {
  local db="$1"
  local dir="$BACKUP_DIR/$db"
  local stage err daily
  if [ -L "$dir" ]; then
    log_error "the archive directory for one target is a symlink; refusing"
    return 1
  fi
  if ! mkdir -p -- "$dir" 2>/dev/null; then
    log_error "cannot create the archive directory for one target"
    return 1
  fi
  if [ ! -d "$dir" ]; then
    log_error "the archive directory for one target is not a directory"
    return 1
  fi
  chmod 750 -- "$dir" 2>/dev/null || true

  stage="$(staging_dir "$BACKUP_DIR")/$db-$TODAY-$$.dump"
  err="$(staging_dir "$BACKUP_DIR")/.client-$$.err"
  rm -f -- "$stage" "$err"

  if ! pg_dump -Fc -d "$db" -f "$stage" 2>"$err"; then
    rm -f -- "$stage" "$err"
    log_error "dump stage failed for one target (client output withheld)"
    return 1
  fi
  if [ ! -s "$stage" ]; then
    rm -f -- "$stage" "$err"
    log_error "dump stage produced no data for one target"
    return 1
  fi
  if ! pg_restore --list "$stage" >/dev/null 2>"$err"; then
    rm -f -- "$stage" "$err"
    log_error "staged archive verification failed for one target"
    return 1
  fi
  rm -f -- "$err"
  if ! chmod 640 -- "$stage" 2>/dev/null; then
    rm -f -- "$stage"
    log_error "cannot restrict staged archive permissions for one target"
    return 1
  fi

  daily="$dir/$TODAY.dump"
  # Atomic rename: an existing good same-day archive is replaced only by a
  # fully verified staged dump, and a failure here leaves it untouched.
  if ! publish_atomic "$stage" "$daily"; then
    rm -f -- "$stage"
    log_error "atomic publication failed for one target"
    return 1
  fi

  if [ "$WEEKDAY" = "7" ]; then
    if ! publish_copy "$daily" "$dir/weekly-$TODAY.dump"; then
      log_error "weekly archive copy failed for one target"
      return 1
    fi
  fi
  if [ "$DOM" = "01" ]; then
    if ! publish_copy "$daily" "$dir/monthly-$TODAY.dump"; then
      log_error "monthly archive copy failed for one target"
      return 1
    fi
  fi
  log_info "published a verified archive for one target"
  return 0
}

RUN_FAILED=0
for db in "${TARGETS[@]}"; do
  if ! dump_one "$db"; then
    RUN_FAILED=1
  fi
done

if [ "$RUN_FAILED" -ne 0 ]; then
  log_error "backup run FAILED: at least one required target has no verified published archive"
  record_attempt "$BACKUP_DIR" "$TODAY" "failed" || true
  exit 1
fi

log_info "backup run COMPLETED: registry and every discovered database published a verified archive"

# Retention is part of the serialized run and never follows a failed backup.
if ! retention_prune "$BACKUP_DIR" "$RETENTION_DAILY" "$RETENTION_WEEKLY" "$RETENTION_MONTHLY"; then
  log_error "retention failed after a successful run"
  record_attempt "$BACKUP_DIR" "$TODAY" "failed" || true
  exit 1
fi

record_attempt "$BACKUP_DIR" "$TODAY" "success" || {
  log_error "cannot record the run attempt metadata"
  exit 1
}
exit 0
