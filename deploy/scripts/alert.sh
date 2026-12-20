#!/usr/bin/env bash
set -uo pipefail

# INPARTNER LMS — Generic failure alert (systemd OnFailure handler)
# Usage:
#   alert.sh [--env-file <path>] [--event <name>] [--unit <unit>]
#
# Logs loudly to the journal and, if ALERT_WEBHOOK_URL is set in the backup
# env file, POSTs a generic JSON alert (event/hostname/time/stage only, no
# secrets; URL passed via curl stdin config, never argv).
# Exit 0 when logged (and webhook, if configured, delivered); 1 when a
# configured webhook could not be delivered.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ENV_FILE="/etc/inpartner-lms/backup.env"
EVENT="service_failed"
UNIT="inpartner-lms.service"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --env-file) ENV_FILE="${2:-}"; shift 2 ;;
    --event) EVENT="${2:-}"; shift 2 ;;
    --unit) UNIT="${2:-}"; shift 2 ;;
    -h|--help) echo "Usage: $0 [--env-file <path>] [--event <name>] [--unit <unit>]"; exit 0 ;;
    *) echo "ERROR: unknown argument: $1" >&2; exit 1 ;;
  esac
done

if [[ -r "${SCRIPT_DIR}/env-lib.sh" ]]; then
  # shellcheck disable=SC1091
  source "${SCRIPT_DIR}/env-lib.sh"
  if [[ -r "${ENV_FILE}" ]]; then
    if ! load_env_file "${ENV_FILE}" \
        ALERT_WEBHOOK_URL APP_ENV APP_TIMEZONE BACKUP_LOCAL_DIR BACKUP_FAILURE_MARKER; then
      echo "ALERT: could not parse ${ENV_FILE} safely; continuing with process environment only." >&2
    fi
  else
    echo "ALERT: backup env file ${ENV_FILE} not readable; continuing with process environment only." >&2
  fi
fi

HOSTNAME_VALUE="$(hostname 2>/dev/null || echo unknown)"
TIMESTAMP_UTC="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
STAGE="unknown"
if [[ "${EVENT}" == "backup_failed" ]]; then
  MARKER="${BACKUP_FAILURE_MARKER:-${BACKUP_LOCAL_DIR:-/var/backups/inpartner-lms}/.last-backup-failed}"
  if [[ -r "${MARKER}" ]]; then
    stage_line="$(grep -E '^stage=' "${MARKER}" 2>/dev/null | tail -n 1 || true)"
    [[ -n "${stage_line}" ]] && STAGE="${stage_line#stage=}"
    echo "ALERT: failure marker ${MARKER}:" >&2
    while IFS= read -r marker_line; do
      echo "ALERT:   ${marker_line}" >&2
    done < "${MARKER}"
  else
    echo "ALERT: no failure marker at ${MARKER} (failure may have happened outside backup.sh)." >&2
  fi
fi

echo "ALERT: ${UNIT} FAILED on ${HOSTNAME_VALUE} at ${TIMESTAMP_UTC} (event: ${EVENT}, stage: ${STAGE})." >&2
echo "ALERT: check: journalctl -u ${UNIT} -n 50 --no-pager" >&2

if [[ -z "${ALERT_WEBHOOK_URL:-}" ]]; then
  echo "ALERT: ALERT_WEBHOOK_URL not set; journal log only. Set it in backup.env to get pushed alerts." >&2
  exit 0
fi
if ops_send_webhook "${EVENT}" "${STAGE}" 1; then
  echo "ALERT: webhook delivered." >&2
  exit 0
fi
echo "ALERT: webhook delivery FAILED (check ALERT_WEBHOOK_URL / network)." >&2
exit 1
