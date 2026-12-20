#!/usr/bin/env bash
set -uo pipefail

# INPARTNER LMS — Backup Failure Alert (systemd OnFailure handler)
# Usage:
#   backup-alert.sh [--env-file <path>]
#
# Invoked by inpartner-lms-backup-alert.service via OnFailure= on the backup
# unit. Logs loudly to the journal and, if ALERT_WEBHOOK_URL is set in the
# backup env file, POSTs a generic JSON alert (hostname/time/stage only, no
# secrets). backup.sh also alerts directly on failure; this handler is the
# safety net for failures outside backup.sh's own traps (OOM kill, timeout,
# unit misconfiguration, ...).
#
# Exit code: 0 when the alert was logged (and webhook, if configured, was
# delivered); 1 when a configured webhook could not be delivered, so the
# alert unit itself shows as failed in the journal.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ENV_FILE="/etc/inpartner-lms/backup.env"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --env-file)
      ENV_FILE="${2:-}"
      shift 2
      ;;
    -h|--help)
      echo "Usage: $0 [--env-file <path>]"
      exit 0
      ;;
    *)
      echo "ERROR: unknown argument: $1" >&2
      exit 1
      ;;
  esac
done

if [[ -r "${SCRIPT_DIR}/env-lib.sh" && -r "${ENV_FILE}" ]]; then
  # shellcheck disable=SC1091
  source "${SCRIPT_DIR}/env-lib.sh"
  # Safe parser, allowlist only. A malformed env file must not silence the
  # alert: log it and continue with whatever is already in the environment.
  if ! load_env_file "${ENV_FILE}" \
      ALERT_WEBHOOK_URL APP_ENV APP_TIMEZONE BACKUP_LOCAL_DIR BACKUP_FAILURE_MARKER; then
    echo "ALERT: could not parse ${ENV_FILE} safely; continuing with process environment only." >&2
  fi
elif [[ ! -r "${ENV_FILE}" ]]; then
  echo "ALERT: backup env file ${ENV_FILE} not readable; continuing with process environment only." >&2
fi

HOSTNAME_VALUE="$(hostname 2>/dev/null || echo unknown)"
TIMESTAMP_UTC="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
MARKER="${BACKUP_FAILURE_MARKER:-${BACKUP_LOCAL_DIR:-/var/backups/inpartner-lms}/.last-backup-failed}"
STAGE="unknown"
if [[ -r "${MARKER}" ]]; then
  stage_line="$(grep -E '^stage=' "${MARKER}" 2>/dev/null | tail -n 1 || true)"
  if [[ -n "${stage_line}" ]]; then
    STAGE="${stage_line#stage=}"
  fi
fi

echo "ALERT: inpartner-lms-backup.service FAILED on ${HOSTNAME_VALUE} at ${TIMESTAMP_UTC} (stage: ${STAGE})." >&2
echo "ALERT: check: journalctl -u inpartner-lms-backup -n 50 --no-pager" >&2
if [[ -r "${MARKER}" ]]; then
  echo "ALERT: failure marker ${MARKER}:" >&2
  while IFS= read -r marker_line; do
    echo "ALERT:   ${marker_line}" >&2
  done < "${MARKER}"
else
  echo "ALERT: no failure marker at ${MARKER} (failure may have happened outside backup.sh)." >&2
fi

if [[ -z "${ALERT_WEBHOOK_URL:-}" ]]; then
  echo "ALERT: ALERT_WEBHOOK_URL not set; journal log only. Set it in backup.env to get pushed alerts." >&2
  exit 0
fi
if ! command -v curl >/dev/null 2>&1; then
  echo "ALERT: ALERT_WEBHOOK_URL is set but curl is not installed; webhook NOT sent." >&2
  exit 1
fi

sanitize_token() {
  printf '%s' "$1" | tr -c 'A-Za-z0-9._-' '_'
}
PAYLOAD="{\"event\":\"backup_failed\",\"service\":\"inpartner-lms-backup\",\"hostname\":\"$(sanitize_token "${HOSTNAME_VALUE}")\",\"timestamp_utc\":\"${TIMESTAMP_UTC}\",\"stage\":\"$(sanitize_token "${STAGE}")\",\"source\":\"systemd-onfailure\"}"
if curl -fsS --max-time 10 -H 'Content-Type: application/json' \
    -d "${PAYLOAD}" "${ALERT_WEBHOOK_URL}" >/dev/null 2>&1; then
  echo "ALERT: webhook delivered." >&2
  exit 0
fi
echo "ALERT: webhook delivery FAILED (check ALERT_WEBHOOK_URL / network)." >&2
exit 1
