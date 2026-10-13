#!/bin/bash
# lib.sh — shared helpers for the Portcullis backup sidecar.
#
# Sourced by backup.sh, retention.sh and entrypoint.sh. It holds no
# credentials and never talks to a database: callers pass configuration
# through the environment. Every helper is fail-closed, and no helper ever
# writes a client's stderr (which may contain a DSN) into a log.

LOG_PREFIX="${LOG_PREFIX:-backup}"
# Private client output, lock files, and attempt markers must not inherit
# permissive caller umasks. Published archives receive explicit reader modes.
umask 077

log_info() { printf '[%s] %s %s\n' "$LOG_PREFIX" "$(date -Iseconds)" "$*"; }
log_warn() { printf '[%s] %s WARN: %s\n' "$LOG_PREFIX" "$(date -Iseconds)" "$*" >&2; }
log_error() { printf '[%s] %s ERROR: %s\n' "$LOG_PREFIX" "$(date -Iseconds)" "$*" >&2; }

# valid_db_name NAME — a safe, bounded, single-segment PostgreSQL database
# identifier. Rejects traversal, separators, connection-string shapes and
# anything that is not a plain identifier.
valid_db_name() {
  local name="${1:-}"
  if [[ "$name" =~ ^[A-Za-z_][A-Za-z0-9_]{0,62}$ ]]; then
    return 0
  fi
  return 1
}

# valid_retention VALUE — a small non-negative integer.
valid_retention() {
  local value="${1:-}"
  if [[ "$value" =~ ^[0-9]{1,4}$ ]]; then
    return 0
  fi
  return 1
}

# valid_absolute_backup_dir DIR — absolute, no traversal segment, no
# control characters.
valid_absolute_backup_dir() {
  local dir="${1:-}"
  if [ -z "$dir" ]; then
    return 1
  fi
  case "$dir" in
    /*) : ;;
    *) return 1 ;;
  esac
  case "/$dir/" in
    */../*) return 1 ;;
  esac
  case "$dir" in
    *$'\n'*|*$'\r'*) return 1 ;;
  esac
  return 0
}

# validate_schedule EXPR — accepts only a daily "minute hour * * *"
# expression. On success sets CRON_MIN and CRON_HOUR; everything else
# (steps, ranges, lists, extra fields, out-of-range values) is rejected
# instead of being silently ignored.
validate_schedule() {
  local expr="${1:-}"
  case "$expr" in *$'\n'*|*$'\r'*) return 1 ;; esac
  local min hour f3 f4 f5 rest
  # Field parsing must not glob-expand the literal "*" fields.
  read -r min hour f3 f4 f5 rest <<<"$expr" || return 1
  if [ -n "$rest" ]; then
    return 1
  fi
  if [ -z "$min" ] || [ -z "$hour" ] || [ -z "$f3" ] || [ -z "$f4" ] || [ -z "$f5" ]; then
    return 1
  fi
  if [ "$f3" != "*" ] || [ "$f4" != "*" ] || [ "$f5" != "*" ]; then
    return 1
  fi
  if [[ ! "$min" =~ ^[0-9]{1,2}$ ]]; then
    return 1
  fi
  if [[ ! "$hour" =~ ^[0-9]{1,2}$ ]]; then
    return 1
  fi
  if [ "$((10#$min))" -gt 59 ]; then
    return 1
  fi
  if [ "$((10#$hour))" -gt 23 ]; then
    return 1
  fi
  CRON_MIN="$((10#$min))"
  CRON_HOUR="$((10#$hour))"
  return 0
}

# --- private metadata / staging -------------------------------------------

metadata_dir() { printf '%s/.portcullis' "$1"; }
staging_dir() { printf '%s/staging' "$(metadata_dir "$1")"; }

ensure_private_dir() {
  local dir="$1"
  if [ -L "$dir" ] || { [ -e "$dir" ] && [ ! -d "$dir" ]; }; then
    return 1
  fi
  if ! mkdir -p -- "$dir" 2>/dev/null; then
    return 1
  fi
  if ! chmod 700 -- "$dir" 2>/dev/null; then
    return 1
  fi
  return 0
}

ensure_metadata_dir() { ensure_private_dir "$(metadata_dir "$1")"; }
ensure_staging_dir() { ensure_private_dir "$(staging_dir "$1")"; }

attempt_file() { printf '%s/attempt-%s.status' "$(metadata_dir "$1")" "$2"; }

# read_attempt DIR DATE — prints the recorded attempt status for DATE and
# returns 0, or returns 1 when no attempt was recorded.
read_attempt() {
  local file
  file="$(attempt_file "$1" "$2")"
  if [ -L "$file" ] || { [ -e "$file" ] && [ ! -f "$file" ]; }; then
    return 2
  fi
  if [ ! -e "$file" ]; then return 1; fi
  local status bytes
  bytes="$(wc -c < "$file" 2>/dev/null)" || return 2
  if [ "$bytes" -gt 16 ]; then return 2; fi
  status="$(cat -- "$file" 2>/dev/null)" || return 2
  case "$status" in
    running|failed|success) printf '%s\n' "$status" ;;
    *) return 2 ;;
  esac
}

# record_attempt DIR DATE STATUS — atomically records the durable attempt
# marker so a restart cannot silently retrigger the same day.
record_attempt() {
  local dir="$1"
  local date="$2"
  local status="$3"
  local tmp
  if ! ensure_metadata_dir "$dir"; then
    return 1
  fi
  tmp="$(mktemp "$(metadata_dir "$dir")/.attempt.XXXXXX" 2>/dev/null)" || return 1
  if ! printf '%s\n' "$status" > "$tmp" 2>/dev/null; then
    rm -f -- "$tmp"
    return 1
  fi
  if ! publish_atomic "$tmp" "$(attempt_file "$dir" "$date")"; then
    rm -f -- "$tmp"
    return 1
  fi
  return 0
}

# acquire_run_lock DIR — holds an exclusive advisory lock (fd 9) for the
# lifetime of the process so backup publication and retention cannot race a
# restart or a manual invocation.
acquire_run_lock() {
  local dir="$1"
  local lock
  if ! ensure_metadata_dir "$dir"; then
    return 1
  fi
  lock="$(metadata_dir "$dir")/run.lock"
  if ! valid_lock_path "$lock"; then return 1; fi
  if ! exec 9>>"$lock"; then
    return 1
  fi
  if ! flock -n 9; then
    return 1
  fi
  return 0
}

# Private lock paths may be existing regular files, never symlinks or
# special files. Append-mode opens avoid truncating an existing lock.
valid_lock_path() {
  local path="$1"
  if [ -L "$path" ] || { [ -e "$path" ] && [ ! -f "$path" ]; }; then
    return 1
  fi
}

# A separate scheduler lock protects check+record+dispatch for the entire
# tick. The child backup still owns the publication/retention run lock.
# Call from a subshell tick so descriptor 8 closes on every return path.
acquire_scheduler_lock() {
  local lock="$(metadata_dir "$1")/scheduler.lock"
  if ! valid_lock_path "$lock"; then return 2; fi
  if ! exec 8>>"$lock"; then return 2; fi
  flock -n 8
}

# publish_atomic SOURCE DEST — replaces DEST with SOURCE only when DEST is
# absent or already a regular file. A directory or special file is refused so
# an unexpected entry cannot silently redirect the publication.
publish_atomic() {
  local source="$1"
  local destination="$2"
  if [ -L "$destination" ] || { [ -e "$destination" ] && [ ! -f "$destination" ]; }; then
    return 1
  fi
  if ! mv -f -T -- "$source" "$destination"; then
    return 1
  fi
  return 0
}

# --- retention ------------------------------------------------------------

# prune_tier DIR REGEX KEEP — deletes recognized regular archives beyond
# the newest KEEP. Symlinks and unrecognized names are never touched.
prune_tier() {
  local dir="$1"
  local regex="$2"
  local keep="$3"
  local -a candidates=()
  local -a sorted=()
  local file base index
  for file in "$dir"/*.dump; do
    if [ ! -e "$file" ]; then
      continue
    fi
    if [ -L "$file" ]; then
      continue
    fi
    if [ ! -f "$file" ]; then
      continue
    fi
    base="$(basename -- "$file")"
    if [[ "$base" =~ $regex ]]; then
      candidates+=("$file")
    fi
  done
  if [ "${#candidates[@]}" -eq 0 ]; then
    return 0
  fi
  while IFS= read -r file; do
    sorted+=("$file")
  done < <(printf '%s\n' "${candidates[@]}" | LC_ALL=C sort -r)
  index=0
  for file in "${sorted[@]}"; do
    index=$((index + 1))
    if [ "$index" -gt "$keep" ]; then
      log_info "retention: pruning one recognized archive"
      if ! rm -f -- "$file"; then
        return 1
      fi
    fi
  done
  return 0
}

# retention_prune DIR DAILY WEEKLY MONTHLY — 7/4/3-style retention over
# exactly the recognized published artifacts, for the registry and every
# service directory. Symlinked or unrecognized directories are refused.
retention_prune() {
  local backup_dir="$1"
  local daily="$2"
  local weekly="$3"
  local monthly="$4"
  local dir base
  for dir in "$backup_dir"/*/; do
    if [ ! -d "$dir" ]; then
      continue
    fi
    dir="${dir%/}"
    if [ -L "$dir" ]; then
      log_warn "retention: refusing a symlinked archive directory"
      continue
    fi
    base="$(basename -- "$dir")"
    if ! valid_db_name "$base"; then
      log_warn "retention: skipping an unrecognized archive directory"
      continue
    fi
    if ! prune_tier "$dir" '^[0-9]{4}-[0-9]{2}-[0-9]{2}\.dump$' "$daily"; then
      return 1
    fi
    if ! prune_tier "$dir" '^weekly-[0-9]{4}-[0-9]{2}-[0-9]{2}\.dump$' "$weekly"; then
      return 1
    fi
    if ! prune_tier "$dir" '^monthly-[0-9]{4}-[0-9]{2}-[0-9]{2}\.dump$' "$monthly"; then
      return 1
    fi
  done
  return 0
}
