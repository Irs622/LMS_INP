#!/usr/bin/env bash
set -uo pipefail

# INPARTNER LMS — Operational monitor (run by inpartner-lms-monitor.timer)
# Usage:
#   monitor.sh [--env-file <path>]
#
# Checks, alerting via journal + ALERT_WEBHOOK_URL (generic payload, URL
# never in argv) and exiting nonzero when any check fails:
#   1. App service active; crash-loop detection via systemd NRestarts delta
#      since the previous run (state file).
#   2. Disk usage of MONITOR_DISK_PATHS below MONITOR_DISK_MAX_PCT.
#   3. TLS certificate file expiry at least MONITOR_TLS_MIN_DAYS away.
#   4. Backup freshness: .last-backup-success younger than
#      BACKUP_MAX_AGE_HOURS, and no .last-backup-failed marker present.
# Configuration lives in backup.env (see deploy/env/backup.env.example):
#   MONITOR_SERVICE_NAME (default inpartner-lms.service)
#   MONITOR_DISK_PATHS   (default "/ /var/lib/inpartner-lms /var/backups/inpartner-lms")
#   MONITOR_DISK_MAX_PCT (default 85)
#   MONITOR_TLS_CERT_FILE (default /etc/letsencrypt/live/lms.inpartner.co.id/fullchain.pem; empty disables)
#   MONITOR_TLS_HOST     (optional live host[:port] for openssl s_client probe)
#   MONITOR_TLS_MIN_DAYS (default 14)
#   BACKUP_MAX_AGE_HOURS (default 30; daily backup + margin)
#   MONITOR_STATE_FILE   (default <BACKUP_LOCAL_DIR>/.monitor-state)

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ENV_FILE="/etc/inpartner-lms/backup.env"
while [[ $# -gt 0 ]]; do
  case "$1" in
    --env-file) ENV_FILE="${2:-}"; shift 2 ;;
    -h|--help) echo "Usage: $0 [--env-file <path>]"; exit 0 ;;
    *) echo "ERROR: unknown argument: $1" >&2; exit 1 ;;
  esac
done

# shellcheck disable=SC1091
source "${SCRIPT_DIR}/env-lib.sh"
if [[ -r "${ENV_FILE}" ]]; then
  load_env_file "${ENV_FILE}" \
    ALERT_WEBHOOK_URL APP_ENV APP_TIMEZONE BACKUP_LOCAL_DIR BACKUP_FAILURE_MARKER \
    BACKUP_MAX_AGE_HOURS MONITOR_DISK_PATHS MONITOR_DISK_MAX_PCT \
    MONITOR_TLS_CERT_FILE MONITOR_TLS_HOST MONITOR_TLS_MIN_DAYS MONITOR_SERVICE_NAME MONITOR_STATE_FILE \
    MONITOR_HEALTH_URL MONITOR_DEADMAN_URL MONITOR_ALERT_REPEAT_HOURS \
    || echo "WARN: could not parse ${ENV_FILE}; using process environment/defaults" >&2
fi

SERVICE_NAME="${MONITOR_SERVICE_NAME:-inpartner-lms.service}"
DISK_PATHS="${MONITOR_DISK_PATHS:-/ /var/lib/inpartner-lms /var/backups/inpartner-lms}"
DISK_MAX_PCT="${MONITOR_DISK_MAX_PCT:-85}"
TLS_CERT_FILE="${MONITOR_TLS_CERT_FILE-/etc/letsencrypt/live/lms.inpartner.co.id/fullchain.pem}"
TLS_HOST="${MONITOR_TLS_HOST:-}"
TLS_MIN_DAYS="${MONITOR_TLS_MIN_DAYS:-14}"
BACKUP_MAX_AGE_HOURS="${BACKUP_MAX_AGE_HOURS:-30}"
BACKUP_DIR="${BACKUP_LOCAL_DIR:-/var/backups/inpartner-lms}"
STATE_FILE="${MONITOR_STATE_FILE:-${BACKUP_DIR}/.monitor-state}"
HEALTH_URL="${MONITOR_HEALTH_URL-http://127.0.0.1:8080/healthz}"
DEADMAN_URL="${MONITOR_DEADMAN_URL:-}"
ALERT_REPEAT_HOURS="${MONITOR_ALERT_REPEAT_HOURS:-6}"

FAILURES=0
FAILED_CHECKS=""
NRESTARTS_NOW=""
PREV_ALERTS=""
if [[ -r "${STATE_FILE}" ]]; then
  PREV_ALERTS="$(sed -n 's/^alert_\([A-Za-z0-9_]*\)=\([0-9]*\)$/\1:\2/p' "${STATE_FILE}")"
fi
alert() {
  # $1 = check name, $2 = detail (no secrets). Webhook delivery is decided
  # at the end (dedup): a check that keeps failing alerts once, then at
  # most every MONITOR_ALERT_REPEAT_HOURS, and once more on recovery.
  FAILURES=$((FAILURES + 1))
  FAILED_CHECKS="${FAILED_CHECKS} $1"
  echo "ALERT: monitor check '$1' FAILED: $2" >&2
}
ok() { echo "[monitor] ok: $1"; }

# 1. Service active + crash-loop (NRestarts delta).
if command -v systemctl >/dev/null 2>&1; then
  if systemctl is-active --quiet "${SERVICE_NAME}" 2>/dev/null; then
    ok "${SERVICE_NAME} active"
  else
    alert "service_down" "${SERVICE_NAME} is not active"
  fi
  nrestarts="$(systemctl show "${SERVICE_NAME}" -p NRestarts --value 2>/dev/null || echo "")"
  if [[ "${nrestarts}" =~ ^[0-9]+$ ]]; then
    prev_restarts=""
    if [[ -r "${STATE_FILE}" ]]; then
      prev_restarts="$(sed -n 's/^nrestarts=//p' "${STATE_FILE}" | tail -n 1)"
    fi
    if [[ "${prev_restarts}" =~ ^[0-9]+$ && "${nrestarts}" -gt $((prev_restarts + 2)) ]]; then
      alert "crash_loop" "${SERVICE_NAME} restarted $((nrestarts - prev_restarts)) times since last monitor run (NRestarts ${prev_restarts} -> ${nrestarts})"
    else
      ok "no crash loop (NRestarts=${nrestarts})"
    fi
    NRESTARTS_NOW="${nrestarts}"
  fi
else
  echo "[monitor] WARN: systemctl not available; service checks skipped" >&2
fi

# 2. Disk usage.
for path in ${DISK_PATHS}; do
  if [[ ! -e "${path}" ]]; then
    echo "[monitor] WARN: disk path ${path} does not exist; skipped" >&2
    continue
  fi
  pct="$(df -P "${path}" 2>/dev/null | awk 'NR==2{gsub(/%/,"",$5); print $5}')"
  if [[ "${pct}" =~ ^[0-9]+$ ]]; then
    if [[ "${pct}" -ge "${DISK_MAX_PCT}" ]]; then
      alert "disk_full" "${path} at ${pct}% (threshold ${DISK_MAX_PCT}%)"
    else
      ok "disk ${path} ${pct}% < ${DISK_MAX_PCT}%"
    fi
  fi
done

# 3. TLS expiry.
if [[ -n "${TLS_CERT_FILE}" ]]; then
  if [[ -r "${TLS_CERT_FILE}" ]] && command -v openssl >/dev/null 2>&1; then
    enddate="$(openssl x509 -in "${TLS_CERT_FILE}" -noout -enddate 2>/dev/null | cut -d= -f2-)"
    end_epoch="$(date -d "${enddate}" +%s 2>/dev/null || date -j -f '%b %d %T %Y %Z' "${enddate}" +%s 2>/dev/null || echo "")"
    if [[ "${end_epoch}" =~ ^[0-9]+$ ]]; then
      days_left=$(( (end_epoch - $(date +%s)) / 86400 ))
      if [[ "${days_left}" -lt "${TLS_MIN_DAYS}" ]]; then
        alert "tls_expiring" "certificate ${TLS_CERT_FILE} expires in ${days_left} days (${enddate}); check certbot renewal"
      else
        ok "TLS certificate valid ${days_left} more days"
      fi
    else
      alert "tls_unreadable" "could not parse expiry of ${TLS_CERT_FILE}"
    fi
  else
    alert "tls_missing" "TLS certificate file not readable: ${TLS_CERT_FILE} (set MONITOR_TLS_CERT_FILE= to disable if TLS terminates elsewhere)"
  fi
fi

# 3b. Optional live TLS probe (verifies the certificate actually served by nginx,
# catching renewals where certbot updated the file without reloading nginx).
if [[ -n "${TLS_HOST}" ]]; then
  if command -v openssl >/dev/null 2>&1; then
    tls_connect="${TLS_HOST}"
    if [[ "${tls_connect}" != *:* ]]; then
      tls_connect="${tls_connect}:443"
    fi
    tls_sni="${tls_connect%:*}"
    live_enddate="$(
      openssl s_client -connect "${tls_connect}" -servername "${tls_sni}" </dev/null 2>/dev/null \
        | openssl x509 -noout -enddate 2>/dev/null | cut -d= -f2- || true
    )"
    live_epoch="$(date -d "${live_enddate}" +%s 2>/dev/null || date -j -f '%b %d %T %Y %Z' "${live_enddate}" +%s 2>/dev/null || echo "")"
    if [[ "${live_epoch}" =~ ^[0-9]+$ ]]; then
      live_days_left=$(( (live_epoch - $(date +%s)) / 86400 ))
      if [[ "${live_days_left}" -lt "${TLS_MIN_DAYS}" ]]; then
        alert "tls_live_expiring" "live TLS certificate on ${tls_connect} expires in ${live_days_left} days (${live_enddate}); check nginx reload after certbot renewal"
      else
        ok "live TLS certificate on ${tls_connect} valid ${live_days_left} more days"
      fi
    else
      alert "tls_live_unreachable" "could not probe live TLS certificate from ${tls_connect}"
    fi
  else
    echo "[monitor] WARN: openssl not available; live TLS probe skipped" >&2
  fi
fi

# 4. Deep health endpoint: service-active alone does not prove the app can
# serve (schema mismatch / root-owned storage / broken write path all
# report degraded here while systemd still says active).
if [[ -n "${HEALTH_URL}" ]]; then
  if command -v curl >/dev/null 2>&1; then
    health_body="$(curl -fsS --max-time 5 "${HEALTH_URL}" 2>/dev/null || true)"
    if [[ "${health_body}" == *'"status":"ok"'* ]]; then
      ok "healthz ok (${HEALTH_URL})"
    else
      alert "healthz_down" "${HEALTH_URL} did not report status ok: ${health_body:-<no response>}"
    fi
  else
    echo "[monitor] WARN: curl not available; healthz check skipped" >&2
  fi
fi

# 5. Backup freshness.
FAIL_MARKER="${BACKUP_FAILURE_MARKER:-${BACKUP_DIR}/.last-backup-failed}"
SUCCESS_MARKER="${BACKUP_DIR}/.last-backup-success"
if [[ -f "${FAIL_MARKER}" ]]; then
  alert "backup_failed_marker" "last backup failed (marker ${FAIL_MARKER}); check journalctl -u inpartner-lms-backup"
fi
if [[ -f "${SUCCESS_MARKER}" ]]; then
  success_ts="$(sed -n 's/^timestamp_utc=//p' "${SUCCESS_MARKER}" | tail -n 1)"
  success_epoch="$(date -d "${success_ts}" +%s 2>/dev/null || echo "")"
  if [[ "${success_epoch}" =~ ^[0-9]+$ ]]; then
    age_hours=$(( ($(date +%s) - success_epoch) / 3600 ))
    if [[ "${age_hours}" -gt "${BACKUP_MAX_AGE_HOURS}" ]]; then
      alert "backup_stale" "last successful backup ${age_hours}h ago (max ${BACKUP_MAX_AGE_HOURS}h)"
    else
      ok "backup fresh (${age_hours}h old, max ${BACKUP_MAX_AGE_HOURS}h)"
    fi
  else
    alert "backup_stale" "unparseable timestamp in ${SUCCESS_MARKER}"
  fi
else
  alert "backup_stale" "no successful backup recorded (${SUCCESS_MARKER} missing)"
fi

# --- Alert dedup / recovery / dead-man / state -------------------------------
now_epoch="$(date -u +%s)"
repeat_secs=$((ALERT_REPEAT_HOURS * 3600))
new_state=""
if [[ -n "${NRESTARTS_NOW}" ]]; then
  new_state="${new_state}nrestarts=${NRESTARTS_NOW}
"
fi
new_state="${new_state}checked_utc=$(date -u +%Y-%m-%dT%H:%M:%SZ)
"
for check in ${FAILED_CHECKS}; do
  prev_epoch="$(printf '%s\n' "${PREV_ALERTS}" | sed -n "s/^${check}:\([0-9]*\)$/\1/p" | tail -n 1)"
  if [[ -z "${prev_epoch}" ]]; then
    ops_send_webhook "monitor_${check}" "${check}" 1 || true
    new_state="${new_state}alert_${check}=${now_epoch}
"
  elif [[ $((now_epoch - prev_epoch)) -ge ${repeat_secs} ]]; then
    ops_send_webhook "monitor_${check}_still_failing" "${check}" 1 || true
    new_state="${new_state}alert_${check}=${now_epoch}
"
  else
    echo "[monitor] alert for '${check}' deduplicated (last sent $(( (now_epoch - prev_epoch) / 60 ))m ago, repeat after ${ALERT_REPEAT_HOURS}h)" >&2
    new_state="${new_state}alert_${check}=${prev_epoch}
"
  fi
done
# Recovery: previously alerting, now passing.
for entry in ${PREV_ALERTS}; do
  prev_check="${entry%%:*}"
  case " ${FAILED_CHECKS} " in
    *" ${prev_check} "*) ;;
    *)
      echo "[monitor] recovered: ${prev_check}"
      ops_send_webhook "monitor_${prev_check}_recovered" "${prev_check}" 0 || true
      ;;
  esac
done
mkdir -p "$(dirname "${STATE_FILE}")" 2>/dev/null || true
printf '%s' "${new_state}" | ops_atomic_write "${STATE_FILE}" 600 2>/dev/null || true

if [[ "${FAILURES}" -gt 0 ]]; then
  echo "[monitor] ${FAILURES} check(s) FAILED" >&2
  exit 1
fi
# Dead-man switch: ping only on a fully healthy run. If the monitor, the
# host, or the network dies, the external service alerts on the silence —
# the one failure mode a local monitor can never report itself.
if [[ -n "${DEADMAN_URL}" ]]; then
  esc_url="${DEADMAN_URL//\\/\\\\}"
  esc_url="${esc_url//\"/\\\"}"
  if printf 'url = "%s"\nmax-time = 10\nfail\nsilent\nshow-error\n' "${esc_url}" \
      | curl --config - >/dev/null 2>&1; then
    ok "dead-man ping delivered"
  else
    echo "[monitor] WARN: dead-man ping failed (external switch will alert on silence)" >&2
  fi
fi
echo "[monitor] all checks passed"
exit 0
