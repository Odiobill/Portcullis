#!/bin/bash
# backup_test.sh — behavior harness for the Portcullis backup sidecar.
#
# Every case runs docker/backup/* against fake psql/pg_dump/pg_restore/date/
# mv/cp binaries on PATH and a temporary backup directory. It never executes
# a real dump or restore, never contacts PostgreSQL, and never uses real
# credentials: PGPASSWORD in the harness is a synthetic marker whose only
# purpose is to prove it never reaches a log.
#
# Usage: bash docker/backup/tests/backup_test.sh
set -uo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SCRIPTS_DIR="$(cd "$HERE/.." && pwd)"
ORIGINAL_PATH="$PATH"

PASSED=0
FAILED=0
CASE=""
CASE_FAILED=0
SANDBOX=""
ARGS_LOG=""
DATE_LOG=""
LAST_OUT=""
LAST_RC=0

SECRET_MARKER="harness-secret-marker"

fail() {
  CASE_FAILED=1
  printf 'FAIL %s: %s\n' "$CASE" "$1"
}

pass_case() {
  if [ "$CASE_FAILED" -eq 0 ]; then
    printf 'PASS %s\n' "$CASE"
    PASSED=$((PASSED + 1))
  else
    FAILED=$((FAILED + 1))
  fi
  rm -rf "$SANDBOX"
}

begin_case() {
  CASE="$1"
  CASE_FAILED=0
  SANDBOX="$(mktemp -d)"
  mkdir -p "$SANDBOX/bin" "$SANDBOX/backups"
  cp "$HERE/fakes/"* "$SANDBOX/bin/"
  chmod +x "$SANDBOX/bin/"*
  ARGS_LOG="$SANDBOX/args.log"
  DATE_LOG="$SANDBOX/date.log"
  : > "$ARGS_LOG"
  : > "$DATE_LOG"
  export FAKE_ARGS_LOG="$ARGS_LOG"
  export FAKE_DATE_LOG="$DATE_LOG"
  export FAKE_REAL_MV="$(command -v mv)"
  export FAKE_REAL_CP="$(command -v cp)"
  unset FAKE_PSQL_OUTPUT FAKE_PSQL_EXIT FAKE_PSQL_STDERR \
    FAKE_PGDUMP_EXIT FAKE_PGDUMP_STDERR FAKE_PGDUMP_FAIL_FOR FAKE_PGDUMP_EMPTY FAKE_PGDUMP_PARTIAL \
    FAKE_PGRESTORE_EXIT FAKE_PGRESTORE_STDERR \
    FAKE_MV_FAIL_MATCH FAKE_CP_FAIL_MATCH FAKE_MV_BARRIER \
    FAKE_DATE FAKE_WEEKDAY FAKE_DOM FAKE_MIN FAKE_HOUR FAKE_ISO \
    BACKUP_SCHEDULE BACKUP_TZ
  unset TZ
  export BACKUP_DIR="$SANDBOX/backups"
  export PGHOST="portcullis_db"
  export PGUSER="harness_user"
  export PGPASSWORD="$SECRET_MARKER"
  export MANAGER_DB="portcullis"
  export RETENTION_DAILY=7
  export RETENTION_WEEKLY=4
  export RETENTION_MONTHLY=3
}

run_backup() { timeout 30 env "PATH=$SANDBOX/bin:$ORIGINAL_PATH" bash "$SCRIPTS_DIR/backup.sh" "$@"; }
run_retention() { timeout 30 env "PATH=$SANDBOX/bin:$ORIGINAL_PATH" bash "$SCRIPTS_DIR/retention.sh" "$@"; }
run_entrypoint() { timeout 10 env "PATH=$SANDBOX/bin:$ORIGINAL_PATH" bash "$SCRIPTS_DIR/entrypoint.sh" "$@"; }

capture() {
  LAST_OUT="$("$@" 2>&1)"
  LAST_RC=$?
}

count_lines() { grep -c -- "$1" "$2" 2>/dev/null || true; }

expect_file() { [ -f "$1" ] || fail "expected file $1"; }
expect_absent() { [ ! -e "$1" ] || fail "did not expect $1"; }
expect_grep() { grep -qF -- "$2" "$1" || fail "expected '$2' in $1"; }
expect_str_absent() { case "$1" in *"$2"*) fail "did not expect '$2' in output";; esac; }
expect_rc() { [ "$LAST_RC" -eq "$1" ] || fail "expected exit $1, got $LAST_RC"; }
expect_rc_nonzero() { [ "$LAST_RC" -ne 0 ] || fail "expected nonzero exit, got 0"; }
expect_no_tool() {
  [ "$(count_lines "$1" "$ARGS_LOG")" = "0" ] || fail "did not expect $1 to be invoked"
}
expect_empty_dir() {
  local n
  n="$(find "$1" -mindepth 1 -maxdepth 1 2>/dev/null | wc -l)"
  [ "$n" -eq 0 ] || fail "expected $1 to be empty"
}
attempt_status() { cat "$BACKUP_DIR/.portcullis/attempt-2026-10-13.status" 2>/dev/null || true; }

# --------------------------------------------------------------------------
# 1. A run with zero registered services still dumps the registry.
# --------------------------------------------------------------------------
case_zero_services_dumps_registry() {
  begin_case "zero_services_still_dumps_registry"
  export FAKE_PSQL_OUTPUT=""
  capture run_backup
  expect_rc 0
  expect_file "$BACKUP_DIR/portcullis/2026-10-13.dump"
  expect_grep "$ARGS_LOG" "pg_dump -w -Fc -d portcullis"
  expect_grep "$ARGS_LOG" "pg_restore --list"
  expect_grep "$DATE_LOG" "date +%Y-%m-%d"
  pass_case
}

# --------------------------------------------------------------------------
# 2. psql is noninteractive and stops on SQL errors.
# --------------------------------------------------------------------------
case_discovery_flags() {
  begin_case "discovery_flags"
  export FAKE_PSQL_OUTPUT=""
  capture run_backup
  expect_rc 0
  expect_grep "$ARGS_LOG" "psql -w -X"
  expect_grep "$ARGS_LOG" "pg_dump -w -Fc"
  expect_grep "$ARGS_LOG" "ON_ERROR_STOP=1"
  expect_grep "$ARGS_LOG" "-t -A"
  pass_case
}

# --------------------------------------------------------------------------
# 3. A discovery failure is never an empty-registry success.
# --------------------------------------------------------------------------
case_discovery_failure_is_not_empty_registry() {
  begin_case "discovery_failure_is_not_empty_registry"
  export FAKE_PSQL_EXIT=1
  capture run_backup
  expect_rc_nonzero
  expect_absent "$BACKUP_DIR/portcullis/2026-10-13.dump"
  expect_str_absent "$LAST_OUT" "COMPLETED"
  expect_str_absent "$LAST_OUT" "nothing to back up"
  expect_no_tool "pg_dump"
  pass_case
}

# --------------------------------------------------------------------------
# 4. Discovery deduplicates targets, including the registry name.
# --------------------------------------------------------------------------
case_dedup_targets() {
  begin_case "dedup_targets"
  export FAKE_PSQL_OUTPUT=$'appdb\nappdb\nportcullis'
  capture run_backup
  expect_rc 0
  [ "$(count_lines 'pg_dump -w -Fc -d appdb' "$ARGS_LOG")" = "1" ] || fail "appdb must be dumped exactly once"
  [ "$(count_lines 'pg_dump -w -Fc -d portcullis' "$ARGS_LOG")" = "1" ] || fail "registry must be dumped exactly once"
  expect_file "$BACKUP_DIR/appdb/2026-10-13.dump"
  expect_file "$BACKUP_DIR/portcullis/2026-10-13.dump"
  pass_case
}

# --------------------------------------------------------------------------
# 5. Unsafe discovered database names are rejected before any dump effect.
# --------------------------------------------------------------------------
case_unsafe_db_name_rejected() {
  begin_case "unsafe_db_name_rejected"
  export FAKE_PSQL_OUTPUT="../../etc/passwd"
  capture run_backup
  expect_rc_nonzero
  expect_str_absent "$LAST_OUT" "etc/passwd"
  expect_no_tool "pg_dump"
  expect_absent "$BACKUP_DIR/passwd"
  pass_case
}

# --------------------------------------------------------------------------
# 6. A failing target fails the run, but successful siblings may remain.
# --------------------------------------------------------------------------
case_dump_failure_fails_run() {
  begin_case "dump_failure_fails_run"
  export FAKE_PSQL_OUTPUT=$'appdb\notherdb'
  export FAKE_PGDUMP_FAIL_FOR="appdb"
  capture run_backup
  expect_rc_nonzero
  expect_absent "$BACKUP_DIR/appdb/2026-10-13.dump"
  expect_file "$BACKUP_DIR/otherdb/2026-10-13.dump"
  expect_str_absent "$LAST_OUT" "COMPLETED"
  case "$LAST_OUT" in *"target appdb: dump stage failed"*) : ;; *) fail "failure must identify the validated target and stage" ;; esac
  [ "$(attempt_status)" = "failed" ] || fail "attempt metadata must record the failure"
  pass_case
}

# --------------------------------------------------------------------------
# 7. An unverifiable staged dump is never published.
# --------------------------------------------------------------------------
case_verify_failure_not_published() {
  begin_case "verify_failure_not_published"
  export FAKE_PSQL_OUTPUT=""
  export FAKE_PGRESTORE_EXIT=1
  capture run_backup
  expect_rc_nonzero
  expect_absent "$BACKUP_DIR/portcullis/2026-10-13.dump"
  expect_empty_dir "$BACKUP_DIR/.portcullis/staging"
  pass_case
}

# --------------------------------------------------------------------------
# 8. An empty staged dump is never published.
# --------------------------------------------------------------------------
case_empty_dump_not_published() {
  begin_case "empty_dump_not_published"
  export FAKE_PSQL_OUTPUT=""
  export FAKE_PGDUMP_EMPTY=1
  capture run_backup
  expect_rc_nonzero
  expect_absent "$BACKUP_DIR/portcullis/2026-10-13.dump"
  expect_empty_dir "$BACKUP_DIR/.portcullis/staging"
  pass_case
}

# --------------------------------------------------------------------------
# 9. A failed retry preserves the previous good same-day archive.
# --------------------------------------------------------------------------
case_old_good_dump_preserved() {
  begin_case "old_good_dump_preserved"
  mkdir -p "$BACKUP_DIR/portcullis"
  printf 'OLDER-VERIFIED-DUMP' > "$BACKUP_DIR/portcullis/2026-10-13.dump"
  export FAKE_PSQL_OUTPUT=""
  export FAKE_PGDUMP_EXIT=1
  capture run_backup
  expect_rc_nonzero
  [ "$(cat "$BACKUP_DIR/portcullis/2026-10-13.dump")" = "OLDER-VERIFIED-DUMP" ] ||
    fail "the previous good same-day archive must survive a failed retry"
  expect_empty_dir "$BACKUP_DIR/.portcullis/staging"
  pass_case
}

# --------------------------------------------------------------------------
# 10. Raw client stderr with credentials is never echoed.
# --------------------------------------------------------------------------
case_dump_stderr_redacted() {
  begin_case "dump_stderr_redacted"
  export FAKE_PSQL_OUTPUT=""
  export FAKE_PGDUMP_EXIT=1
  export FAKE_PGDUMP_STDERR="pg_dump: connection failed dsn=postgresql://harness_user:${SECRET_MARKER}@db/portcullis"
  capture run_backup
  expect_rc_nonzero
  expect_str_absent "$LAST_OUT" "$SECRET_MARKER"
  expect_str_absent "$LAST_OUT" "dsn="
  pass_case
}

case_discovery_stderr_redacted() {
  begin_case "discovery_stderr_redacted"
  export FAKE_PSQL_EXIT=1
  export FAKE_PSQL_STDERR="psql: password authentication failed for user harness_user password=${SECRET_MARKER}"
  capture run_backup
  expect_rc_nonzero
  expect_str_absent "$LAST_OUT" "$SECRET_MARKER"
  expect_str_absent "$LAST_OUT" "password authentication"
  pass_case
}

# --------------------------------------------------------------------------
# 11. Weekly and monthly copies are published for every target, registry
#     included.
# --------------------------------------------------------------------------
case_weekly_monthly_copies() {
  begin_case "weekly_monthly_copies"
  export FAKE_PSQL_OUTPUT="appdb"
  export FAKE_WEEKDAY=7
  export FAKE_DOM=01
  capture run_backup
  expect_rc 0
  for db in portcullis appdb; do
    expect_file "$BACKUP_DIR/$db/2026-10-13.dump"
    expect_file "$BACKUP_DIR/$db/weekly-2026-10-13.dump"
    expect_file "$BACKUP_DIR/$db/monthly-2026-10-13.dump"
  done
  pass_case
}

# --------------------------------------------------------------------------
# 12. A failed atomic publish cleans up the staging artifact.
# --------------------------------------------------------------------------
case_publish_failure_cleans_stage() {
  begin_case "publish_failure_cleans_stage"
  export FAKE_PSQL_OUTPUT=""
  export FAKE_MV_FAIL_MATCH="2026-10-13.dump"
  capture run_backup
  expect_rc_nonzero
  expect_absent "$BACKUP_DIR/portcullis/2026-10-13.dump"
  expect_empty_dir "$BACKUP_DIR/.portcullis/staging"
  pass_case
}

# --------------------------------------------------------------------------
# 12b. A non-regular publication target is refused rather than redirecting
#      the rename into a directory.
# --------------------------------------------------------------------------
case_publish_refuses_non_regular_target() {
  begin_case "publish_refuses_non_regular_target"
  mkdir -p "$BACKUP_DIR/portcullis/2026-10-13.dump"
  export FAKE_PSQL_OUTPUT=""
  capture run_backup
  expect_rc_nonzero
  [ -d "$BACKUP_DIR/portcullis/2026-10-13.dump" ] || fail "the unexpected directory must be left alone"
  expect_empty_dir "$BACKUP_DIR/.portcullis/staging"
  pass_case
}

# --------------------------------------------------------------------------
# 12c. A symlinked store root is refused instead of silently followed.
# --------------------------------------------------------------------------
case_symlinked_backup_dir_refused() {
  begin_case "symlinked_backup_dir_refused"
  mkdir -p "$SANDBOX/real_store"
  rm -rf "$BACKUP_DIR"
  ln -s "$SANDBOX/real_store" "$BACKUP_DIR"
  export FAKE_PSQL_OUTPUT=""
  capture run_backup
  expect_rc 2
  expect_no_tool "pg_dump"
  capture run_retention
  expect_rc 2
  pass_case
}

# --------------------------------------------------------------------------
# 13. A failed weekly copy fails the run.
# --------------------------------------------------------------------------
case_copy_failure_fails_run() {
  begin_case "copy_failure_fails_run"
  export FAKE_PSQL_OUTPUT=""
  export FAKE_WEEKDAY=7
  export FAKE_CP_FAIL_MATCH="weekly-"
  capture run_backup
  expect_rc_nonzero
  expect_file "$BACKUP_DIR/portcullis/2026-10-13.dump"
  expect_absent "$BACKUP_DIR/portcullis/weekly-2026-10-13.dump"
  expect_str_absent "$LAST_OUT" "COMPLETED"
  pass_case
}

# --------------------------------------------------------------------------
# 14. A failed run skips retention entirely.
# --------------------------------------------------------------------------
case_failed_run_skips_retention() {
  begin_case "failed_run_skips_retention"
  mkdir -p "$BACKUP_DIR/portcullis"
  for d in 01 02 03 04 05 06 07 08 09 10; do
    printf 'x' > "$BACKUP_DIR/portcullis/2026-09-$d.dump"
  done
  export FAKE_PSQL_OUTPUT=""
  export FAKE_PGDUMP_EXIT=1
  capture run_backup
  expect_rc_nonzero
  [ "$(find "$BACKUP_DIR/portcullis" -name '2026-09-*.dump' | wc -l)" = "10" ] ||
    fail "failed runs must not prune existing archives"
  pass_case
}

# --------------------------------------------------------------------------
# 15. Retention keeps exactly 7/4/3 newest recognized artifacts per tier,
#     registry included, and leaves unrecognized files alone.
# --------------------------------------------------------------------------
case_retention_tiers() {
  begin_case "retention_tiers"
  mkdir -p "$BACKUP_DIR/portcullis"
  for d in 01 02 03 04 05 06 07 08 09 10; do
    printf 'x' > "$BACKUP_DIR/portcullis/2026-09-$d.dump"
    printf 'x' > "$BACKUP_DIR/portcullis/weekly-2026-09-$d.dump"
    printf 'x' > "$BACKUP_DIR/portcullis/monthly-2026-09-$d.dump"
  done
  printf 'keep' > "$BACKUP_DIR/portcullis/notes.txt"
  printf 'keep' > "$BACKUP_DIR/portcullis/2026-1-1.dump"
  printf 'keep' > "$BACKUP_DIR/portcullis/daily.dump"
  capture run_retention
  expect_rc 0
  [ "$(find "$BACKUP_DIR/portcullis" -name '2026-09-*.dump' | wc -l)" = "7" ] ||
    fail "daily tier must keep 7"
  [ "$(find "$BACKUP_DIR/portcullis" -name 'weekly-2026-09-*.dump' | wc -l)" = "4" ] ||
    fail "weekly tier must keep 4"
  [ "$(find "$BACKUP_DIR/portcullis" -name 'monthly-2026-09-*.dump' | wc -l)" = "3" ] ||
    fail "monthly tier must keep 3"
  expect_file "$BACKUP_DIR/portcullis/notes.txt"
  expect_file "$BACKUP_DIR/portcullis/2026-1-1.dump"
  expect_file "$BACKUP_DIR/portcullis/daily.dump"
  pass_case
}

# --------------------------------------------------------------------------
# 16. Invalid retention values are rejected without deleting anything.
# --------------------------------------------------------------------------
case_retention_rejects_invalid_values() {
  begin_case "retention_rejects_invalid_values"
  mkdir -p "$BACKUP_DIR/portcullis"
  printf 'x' > "$BACKUP_DIR/portcullis/2026-09-01.dump"
  export RETENTION_DAILY="not-a-number"
  capture run_retention
  expect_rc_nonzero
  expect_file "$BACKUP_DIR/portcullis/2026-09-01.dump"
  export RETENTION_DAILY=7
  export RETENTION_MONTHLY="-1"
  capture run_retention
  expect_rc_nonzero
  expect_file "$BACKUP_DIR/portcullis/2026-09-01.dump"
  pass_case
}

# --------------------------------------------------------------------------
# 17. Retention refuses symlinked database directories.
# --------------------------------------------------------------------------
case_retention_refuses_symlink_dir() {
  begin_case "retention_refuses_symlink_dir"
  mkdir -p "$SANDBOX/elsewhere/real"
  printf 'x' > "$SANDBOX/elsewhere/real/2026-09-01.dump"
  ln -s "$SANDBOX/elsewhere/real" "$BACKUP_DIR/evil"
  capture run_retention
  expect_rc 0
  expect_file "$SANDBOX/elsewhere/real/2026-09-01.dump"
  pass_case
}

# --------------------------------------------------------------------------
# 18. Runs are serialized by a durable lock; a concurrent run refuses to race.
# --------------------------------------------------------------------------
case_lock_serialization() {
  begin_case "lock_serialization"
  mkdir -p "$BACKUP_DIR/.portcullis"
  exec 8>"$BACKUP_DIR/.portcullis/run.lock"
  flock -n 8 || fail "harness could not take the run lock"
  export FAKE_PSQL_OUTPUT=""
  capture run_backup
  expect_rc_nonzero
  expect_no_tool "pg_dump"
  flock -u 8
  exec 8>&-
  pass_case
}

# --------------------------------------------------------------------------
# 19. A successful run records success and exposes no staged/meta artifacts.
# --------------------------------------------------------------------------
case_success_attempt_and_clean_store() {
  begin_case "success_attempt_and_clean_store"
  export FAKE_PSQL_OUTPUT="appdb"
  capture run_backup
  expect_rc 0
  [ "$(attempt_status)" = "success" ] || fail "attempt metadata must record success"
  expect_empty_dir "$BACKUP_DIR/.portcullis/staging"
  for f in "$BACKUP_DIR/portcullis"/*; do
    [ "$(basename "$f")" = "2026-10-13.dump" ] || fail "unexpected artifact $(basename "$f")"
  done
  pass_case
}

# --------------------------------------------------------------------------
# 20. Required configuration fails closed before any database effect.
# --------------------------------------------------------------------------
case_config_missing_password() {
  begin_case "config_missing_password"
  unset PGPASSWORD
  capture run_backup
  expect_rc 2
  expect_no_tool "psql"
  pass_case
}

case_config_placeholder_password() {
  begin_case "config_placeholder_password"
  export PGPASSWORD="change_me"
  capture run_backup
  expect_rc 2
  expect_no_tool "psql"
  pass_case
}

case_config_missing_manager_db() {
  begin_case "config_missing_manager_db"
  export MANAGER_DB=""
  capture run_backup
  expect_rc 2
  pass_case
}

case_config_bad_manager_db() {
  begin_case "config_bad_manager_db"
  export MANAGER_DB="../etc"
  capture run_backup
  expect_rc 2
  pass_case
}

case_config_bad_retention() {
  begin_case "config_bad_retention"
  export RETENTION_DAILY="abc"
  capture run_backup
  expect_rc 2
  pass_case
}

case_config_relative_backup_dir() {
  begin_case "config_relative_backup_dir"
  export BACKUP_DIR="relative/backups"
  capture run_backup
  expect_rc 2
  pass_case
}

# --------------------------------------------------------------------------
# 21. The scheduler accepts only a validated daily "minute hour * * *"
#     expression and rejects everything else before running anything.
# --------------------------------------------------------------------------
case_scheduler_rejects_unsupported_syntax() {
  begin_case "scheduler_rejects_unsupported_syntax"
  local expr
  for expr in "*/5 * * * *" "0 3 * * 1" "0 3 * *" "0 3 * * * extra" "60 3 * * *" "0 24 * * *" "0 3 1 * *" "x 3 * * *" $'0 3 * * *\nignored' $'0 3 * * *\r'; do
    : > "$ARGS_LOG"
    export BACKUP_SCHEDULE="$expr"
    capture run_entrypoint --tick
    expect_rc 2
    expect_no_tool "pg_dump"
  done
  pass_case
}

# --------------------------------------------------------------------------
# 22. The scheduler runs a matching daily tick and honors the default
#     Europe/Rome timezone plus an explicit override.
# --------------------------------------------------------------------------
case_scheduler_tick_runs_when_due() {
  begin_case "scheduler_tick_runs_when_due"
  export BACKUP_SCHEDULE="3 5 * * *"
  export FAKE_MIN=03 FAKE_HOUR=05
  export FAKE_PSQL_OUTPUT=""
  capture run_entrypoint --tick
  expect_rc 0
  [ "$(count_lines 'pg_dump' "$ARGS_LOG")" = "1" ] || fail "a due tick must dump once"
  expect_grep "$DATE_LOG" "TZ=Europe/Rome"
  pass_case
}

case_scheduler_tick_skips_when_not_due() {
  begin_case "scheduler_tick_skips_when_not_due"
  export BACKUP_SCHEDULE="3 5 * * *"
  export FAKE_MIN=04 FAKE_HOUR=05
  capture run_entrypoint --tick
  expect_rc 0
  expect_no_tool "pg_dump"
  pass_case
}

case_scheduler_timezone_override() {
  begin_case "scheduler_timezone_override"
  export BACKUP_SCHEDULE="3 5 * * *"
  export BACKUP_TZ="UTC"
  export FAKE_MIN=03 FAKE_HOUR=05
  capture run_entrypoint --tick
  expect_rc 0
  expect_grep "$DATE_LOG" "TZ=UTC"
  pass_case
}

# --------------------------------------------------------------------------
# 23. Durable attempt metadata prevents a restart/minute retry loop while
#     preserving the success/failure distinction.
# --------------------------------------------------------------------------
case_scheduler_no_retry_after_success() {
  begin_case "scheduler_no_retry_after_success"
  export BACKUP_SCHEDULE="3 5 * * *"
  export FAKE_MIN=03 FAKE_HOUR=05
  export FAKE_PSQL_OUTPUT=""
  capture run_entrypoint --tick
  expect_rc 0
  capture run_entrypoint --tick
  expect_rc 0
  [ "$(count_lines 'pg_dump' "$ARGS_LOG")" = "1" ] || fail "a restart must not retrigger a completed day"
  pass_case
}

case_scheduler_no_retry_after_failure() {
  begin_case "scheduler_no_retry_after_failure"
  export BACKUP_SCHEDULE="3 5 * * *"
  export FAKE_MIN=03 FAKE_HOUR=05
  export FAKE_PGDUMP_EXIT=1
  capture run_entrypoint --tick
  expect_rc_nonzero
  [ "$(attempt_status)" = "failed" ] || fail "failed attempt must be recorded"
  capture run_entrypoint --tick
  expect_rc 0
  [ "$(count_lines 'pg_dump' "$ARGS_LOG")" = "1" ] || fail "a failed day must not retry"
  pass_case
}

case_scheduler_new_day_runs_again() {
  begin_case "scheduler_new_day_runs_again"
  export BACKUP_SCHEDULE="3 5 * * *"
  export FAKE_MIN=03 FAKE_HOUR=05
  export FAKE_PSQL_OUTPUT=""
  export FAKE_PGDUMP_EXIT=1
  capture run_entrypoint --tick
  expect_rc_nonzero
  export FAKE_PGDUMP_EXIT=0
  export FAKE_DATE="2026-10-14" FAKE_DOM=14
  capture run_entrypoint --tick
  expect_rc 0
  [ "$(count_lines 'pg_dump' "$ARGS_LOG")" = "2" ] || fail "a new day must attempt again"
  pass_case
}

# --------------------------------------------------------------------------
# 24. The long-running loop starts and waits when the minute is not due.
# --------------------------------------------------------------------------
case_entrypoint_loop_starts() {
  begin_case "entrypoint_loop_starts"
  export BACKUP_SCHEDULE="3 5 * * *"
  export FAKE_MIN=04 FAKE_HOUR=05
  LAST_OUT="$(timeout 2 env "PATH=$SANDBOX/bin:$ORIGINAL_PATH" bash "$SCRIPTS_DIR/entrypoint.sh" 2>&1)"
  LAST_RC=$?
  # GNU timeout returns 124; the runtime's BusyBox timeout returns 143
  # after its deterministic SIGTERM. Neither is a scheduler failure.
  case "$LAST_RC" in 124|143) : ;; *) fail "the loop must keep running until terminated (got $LAST_RC)" ;; esac
  expect_str_absent "$LAST_OUT" "ERROR"
  case "$LAST_OUT" in *"scheduler started"*) : ;; *) fail "the loop must announce that it started";; esac
  expect_no_tool "pg_dump"
  pass_case
}

# Lead review regressions: private store boundaries and truthful status.
case_private_metadata_symlinks_refused() {
  begin_case "private_metadata_symlinks_refused"
  mkdir -p "$SANDBOX/outside"
  chmod 755 "$SANDBOX/outside"
  ln -s "$SANDBOX/outside" "$BACKUP_DIR/.portcullis"
  capture run_backup
  expect_rc_nonzero
  expect_no_tool "psql"
  [ "$(stat -c %a "$SANDBOX/outside")" = 755 ] || fail "outside permissions changed"
  expect_empty_dir "$SANDBOX/outside"
  capture run_entrypoint --tick
  expect_rc_nonzero
  expect_empty_dir "$SANDBOX/outside"
  pass_case
}

case_private_staging_symlink_refused() {
  begin_case "private_staging_symlink_refused"
  mkdir -p "$SANDBOX/outside" "$BACKUP_DIR/.portcullis"
  ln -s "$SANDBOX/outside" "$BACKUP_DIR/.portcullis/staging"
  capture run_backup
  expect_rc_nonzero
  expect_no_tool "psql"
  expect_empty_dir "$SANDBOX/outside"
  pass_case
}

case_private_lock_symlink_refused() {
  begin_case "private_lock_symlink_refused"
  mkdir -p "$BACKUP_DIR/.portcullis"
  printf 'outside sentinel' > "$SANDBOX/sentinel"
  ln -s "$SANDBOX/sentinel" "$BACKUP_DIR/.portcullis/run.lock"
  capture run_backup
  expect_rc_nonzero
  expect_no_tool "psql"
  [ "$(cat "$SANDBOX/sentinel")" = 'outside sentinel' ] || fail "outside file truncated"
  pass_case
}

case_completion_after_retention_and_metadata_only() {
  begin_case "completion_after_retention_and_metadata_only"
  export FAKE_MV_FAIL_MATCH="attempt-"
  capture run_backup
  expect_rc_nonzero
  expect_str_absent "$LAST_OUT" "COMPLETED"
  pass_case
}

case_scheduler_corrupt_status_is_bounded() {
  begin_case "scheduler_corrupt_status_is_bounded"
  mkdir -p "$BACKUP_DIR/.portcullis"
  printf '%s\n' "$SECRET_MARKER" > "$BACKUP_DIR/.portcullis/attempt-2026-10-13.status"
  export BACKUP_SCHEDULE="3 5 * * *" FAKE_MIN=03 FAKE_HOUR=05
  capture run_entrypoint --tick
  expect_rc_nonzero
  expect_str_absent "$LAST_OUT" "$SECRET_MARKER"
  expect_no_tool "pg_dump"
  pass_case
}

case_scheduler_early_failure_records_failed() {
  begin_case "scheduler_early_failure_records_failed"
  export BACKUP_SCHEDULE="3 5 * * *" FAKE_MIN=03 FAKE_HOUR=05
  unset PGHOST
  capture run_entrypoint --tick
  expect_rc_nonzero
  [ "$(attempt_status)" = failed ] || fail "a pre-dump failure must not remain marked running"
  expect_str_absent "$LAST_OUT" "COMPLETED"
  pass_case
}

case_scheduler_concurrent_ticks_share_one_attempt() {
  begin_case "scheduler_concurrent_ticks_share_one_attempt"
  export BACKUP_SCHEDULE="3 5 * * *" FAKE_MIN=03 FAKE_HOUR=05
  # Pause first scheduler just before its durable marker is published.
  FAKE_MV_BARRIER="$SANDBOX/barrier" run_entrypoint --tick > "$SANDBOX/first.out" 2>&1 &
  local first=$! tries=0
  while [ ! -f "$SANDBOX/barrier.ready" ] && [ "$tries" -lt 100 ]; do
    sleep 0.02
    tries=$((tries + 1))
  done
  [ -f "$SANDBOX/barrier.ready" ] || fail "first scheduler did not reach the marker seam"
  capture run_entrypoint --tick
  expect_rc 0
  : > "$SANDBOX/barrier.release"
  wait "$first" || fail "first scheduled run failed"
  [ "$(count_lines 'pg_dump' "$ARGS_LOG")" = 1 ] || fail "concurrent ticks must start only one attempt"
  pass_case
}

case_zero_services_dumps_registry
case_discovery_flags
case_discovery_failure_is_not_empty_registry
case_dedup_targets
case_unsafe_db_name_rejected
case_dump_failure_fails_run
case_verify_failure_not_published
case_empty_dump_not_published
case_old_good_dump_preserved
case_dump_stderr_redacted
case_discovery_stderr_redacted
case_weekly_monthly_copies
case_publish_failure_cleans_stage
case_publish_refuses_non_regular_target
case_symlinked_backup_dir_refused
case_copy_failure_fails_run
case_failed_run_skips_retention
case_retention_tiers
case_retention_rejects_invalid_values
case_retention_refuses_symlink_dir
case_lock_serialization
case_success_attempt_and_clean_store
case_config_missing_password
case_config_placeholder_password
case_config_missing_manager_db
case_config_bad_manager_db
case_config_bad_retention
case_config_relative_backup_dir
case_scheduler_rejects_unsupported_syntax
case_scheduler_tick_runs_when_due
case_scheduler_tick_skips_when_not_due
case_scheduler_timezone_override
case_scheduler_no_retry_after_success
case_scheduler_no_retry_after_failure
case_scheduler_new_day_runs_again
case_entrypoint_loop_starts
case_private_metadata_symlinks_refused
case_private_staging_symlink_refused
case_private_lock_symlink_refused
case_completion_after_retention_and_metadata_only
case_scheduler_corrupt_status_is_bounded
case_scheduler_early_failure_records_failed
case_scheduler_concurrent_ticks_share_one_attempt

printf '\n%s passed, %s failed\n' "$PASSED" "$FAILED"
[ "$FAILED" -eq 0 ]
