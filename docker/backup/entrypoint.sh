#!/bin/bash
# entrypoint.sh — validated daily scheduler for the backup sidecar.
#
# Only a daily "minute hour * * *" expression is accepted; steps, ranges,
# lists and extra fields are rejected instead of being partly ignored. The
# timezone defaults to Europe/Rome and can be overridden with BACKUP_TZ. Each
# daily attempt is recorded durably in private metadata, so a container
# restart or a repeated minute can never silently retrigger a run or create a
# tight failure/restart loop.
#
# `--tick` evaluates the schedule exactly once and exits (0 when not due or
# already attempted, nonzero when the due run failed). It exists for
# deterministic verification and manual health checks; the default mode runs
# the same tick on a polling loop.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib.sh
. "$SCRIPT_DIR/lib.sh"

LOG_PREFIX="scheduler"

BACKUP_DIR="${BACKUP_DIR:-/backups}"
BACKUP_SCHEDULE="${BACKUP_SCHEDULE:-0 3 * * *}"
BACKUP_TZ="${BACKUP_TZ:-Europe/Rome}"

export TZ="$BACKUP_TZ"

if [ "$#" -gt 1 ]; then
  log_error "unsupported arguments"
  exit 2
fi
TICK_MODE=0
case "${1:-}" in
  "") : ;;
  --tick) TICK_MODE=1 ;;
  *)
    log_error "unsupported argument (only --tick is accepted)"
    exit 2
    ;;
esac

if ! validate_schedule "$BACKUP_SCHEDULE"; then
  log_error "unsupported schedule: only a daily 'minute hour * * *' expression is accepted"
  exit 2
fi
if ! valid_absolute_backup_dir "$BACKUP_DIR"; then
  log_error "BACKUP_DIR must be a safe absolute path"
  exit 2
fi
if [ -L "$BACKUP_DIR" ]; then
  log_error "BACKUP_DIR must not be a symlink"
  exit 2
fi
if ! ensure_metadata_dir "$BACKUP_DIR"; then
  log_error "cannot prepare the private metadata directory"
  exit 1
fi

run_scheduled_tick() (
  local now_date now_min now_hour status lock_rc status_rc
  now_date="$(date +%Y-%m-%d)"
  now_min="$((10#$(date +%M)))"
  now_hour="$((10#$(date +%H)))"

  if [ "$now_min" -ne "$CRON_MIN" ] || [ "$now_hour" -ne "$CRON_HOUR" ]; then
    return 0
  fi

  if acquire_scheduler_lock "$BACKUP_DIR"; then
    :
  else
    lock_rc=$?
    if [ "$lock_rc" -eq 1 ]; then
      log_info "another scheduler owns this tick; not retriggering"
      return 0
    fi
    log_error "the scheduler lock is unavailable"
    return 1
  fi
  if status="$(read_attempt "$BACKUP_DIR" "$now_date")"; then
    log_info "already attempted on this day (status: $status); not retriggering"
    return 0
  else
    status_rc=$?
    if [ "$status_rc" -ne 1 ]; then
      log_error "daily attempt metadata is invalid or unreadable; refusing to retry"
      return 1
    fi
  fi

  log_info "scheduled time reached; starting the daily run"
  if ! record_attempt "$BACKUP_DIR" "$now_date" "running"; then
    log_error "cannot record the durable attempt marker"
    return 1
  fi
  if /bin/bash "$SCRIPT_DIR/backup.sh"; then
    log_info "scheduled run completed"
    return 0
  fi
  # Configuration/lock failures can exit before backup.sh records a final
  # outcome. The scheduler still owns this attempt and must close its status.
  if ! record_attempt "$BACKUP_DIR" "$now_date" "failed"; then
    log_error "cannot record the failed scheduled attempt"
  fi
  log_error "scheduled run failed; no retry is scheduled for this day"
  return 1
)

if [ "$TICK_MODE" -eq 1 ]; then
  run_scheduled_tick
  exit $?
fi

log_info "scheduler started: daily at ${CRON_MIN}:${CRON_HOUR} (${TZ})"
while true; do
  if ! run_scheduled_tick; then
    log_error "scheduled tick failed; the scheduler keeps running without retrying today"
  fi
  sleep 30
done
