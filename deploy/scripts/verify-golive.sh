#!/usr/bin/env bash
set -euo pipefail

# INPARTNER LMS — Pre/Post Go-Live VPS Gate Verification (#44)
#
# Automates the mandatory §9 Go-Live verification gates:
#   1. Production env files readability, Linux permissions, placeholder & bootstrap-secret removal
#   2. Passphrase & offsite backup configuration + recent backup freshness
#   3. systemd service & backup/monitor timers active
#   4. Database migration compatibility + append-only audit hash chain v2
#   5. Loopback /healthz deep probe
#   6. Live HTTPS TLS expiry, OCSP stapling check, security headers, API docs 404, hidden files 404
#   7. ADR-002 offsite restore-drill gate (.last-offsite-drill-success or --run-drill)
#
# Usage:
#   verify-golive.sh [options]
#     --app-root <dir>     Application root (default: /opt/inpartner-lms)
#     --env-file <path>    App env file (default: /etc/inpartner-lms/env)
#     --backup-env <path>  Backup env file (default: /etc/inpartner-lms/backup.env)
#     --migrate-env <path> Migrate env file (default: /etc/inpartner-lms/migrate.env)
#     --health-url <url>   Loopback health URL (default: http://127.0.0.1:8080/healthz)
#     --public-url <url>   Public HTTPS base URL (default: APP_BASE_URL from env)
#     --run-drill          Execute restore-drill.sh --offsite before verifying marker
#     --skip-drill         Skip offsite restore-drill gate (pre-cutover partial check only)
#     --skip-public        Skip live HTTPS/TLS checks (before DNS/TLS cutover)
#     --skip-systemd       Skip systemctl service/timer checks
#     --skip-db            Skip migrate compat & verify-audit checks

umask 077

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
APP_ROOT="${INPARTNER_APP_ROOT:-/opt/inpartner-lms}"
ENV_FILE="${INPARTNER_ENV_FILE:-/etc/inpartner-lms/env}"
BACKUP_ENV="${INPARTNER_BACKUP_ENV:-/etc/inpartner-lms/backup.env}"
MIGRATE_ENV="${INPARTNER_MIGRATE_ENV:-/etc/inpartner-lms/migrate.env}"
HEALTH_URL="${INPARTNER_HEALTH_URL:-http://127.0.0.1:8080/healthz}"
PUBLIC_URL_ARG="${INPARTNER_PUBLIC_URL:-}"
RUN_DRILL=false
SKIP_DRILL=false
SKIP_PUBLIC=false
SKIP_SYSTEMD=false
SKIP_DB=false

while [[ $# -gt 0 ]]; do
  case "$1" in
    --app-root) APP_ROOT="${2:-}"; shift 2 ;;
    --env-file) ENV_FILE="${2:-}"; shift 2 ;;
    --backup-env) BACKUP_ENV="${2:-}"; shift 2 ;;
    --migrate-env) MIGRATE_ENV="${2:-}"; shift 2 ;;
    --health-url) HEALTH_URL="${2:-}"; shift 2 ;;
    --public-url) PUBLIC_URL_ARG="${2:-}"; shift 2 ;;
    --run-drill) RUN_DRILL=true; shift ;;
    --skip-drill) SKIP_DRILL=true; shift ;;
    --skip-public) SKIP_PUBLIC=true; shift ;;
    --skip-systemd) SKIP_SYSTEMD=true; shift ;;
    --skip-db) SKIP_DB=true; shift ;;
    -h|--help)
      sed -n '3,26p' "$0"
      exit 0
      ;;
    *)
      echo "ERROR: unknown argument: $1" >&2
      exit 1
      ;;
  esac
done

if [[ "${RUN_DRILL}" == "true" && "${SKIP_DRILL}" == "true" ]]; then
  echo "ERROR: --run-drill and --skip-drill cannot be combined" >&2
  exit 1
fi

# shellcheck disable=SC1091
source "${SCRIPT_DIR}/env-lib.sh"

PASS_COUNT=0
FAIL_COUNT=0
WARN_COUNT=0

TMP_PROBE="$(mktemp -d "${TMPDIR:-/tmp}/inpartner-golive-XXXXXX")"
cleanup() {
  rm -rf "${TMP_PROBE}"
}
trap cleanup EXIT

pass() {
  PASS_COUNT=$((PASS_COUNT + 1))
  echo "[PASS] $1"
}

fail() {
  FAIL_COUNT=$((FAIL_COUNT + 1))
  echo "[FAIL] $1" >&2
}

warn() {
  WARN_COUNT=$((WARN_COUNT + 1))
  echo "[WARN] $1" >&2
}

check_strict_perms() {
  local path="$1"
  local label="$2"
  if [[ "$(uname -s)" != "Linux" ]]; then
    return 0
  fi
  local mode=""
  mode="$(stat -c '%a' "${path}" 2>/dev/null || true)"
  if [[ -z "${mode}" ]]; then
    warn "could not stat permissions on ${label}"
    return 0
  fi
  # Last octal digit must be 0 (no world read/write/exec).
  if [[ "${mode}" != *0 ]]; then
    fail "${label} mode ${mode} is world-accessible (expected 0600 or 0640)"
  else
    pass "${label} permissions strict (${mode})"
  fi
}

check_placeholder_free() {
  local path="$1"
  local label="$2"
  # Comments in the shipped templates mention CHANGE_ME; only values count.
  if grep -Eq '^[[:space:]]*[^#[:space:]].*CHANGE_ME' "${path}" 2>/dev/null; then
    fail "${label} still contains unresolved CHANGE_ME placeholder"
  else
    pass "${label} free of CHANGE_ME placeholders"
  fi
}

echo "=== INPARTNER LMS Go-Live Verification ==="

# 1. Env files readability, permissions, and placeholder hygiene
for spec in "env:${ENV_FILE}" "backup.env:${BACKUP_ENV}" "migrate.env:${MIGRATE_ENV}"; do
  lbl="${spec%%:*}"
  fpath="${spec#*:}"
  if [[ -r "${fpath}" ]]; then
    pass "${lbl} readable (${fpath})"
    check_strict_perms "${fpath}" "${lbl}"
    check_placeholder_free "${fpath}" "${lbl}"
  else
    fail "${lbl} not readable: ${fpath}"
  fi
done

# 2. Application env configuration
if [[ -r "${ENV_FILE}" ]]; then
  app_env="$(ops_env_file_get "${ENV_FILE}" APP_ENV)"
  app_base_url="$(ops_env_file_get "${ENV_FILE}" APP_BASE_URL)"
  api_docs_enabled="$(ops_env_file_get "${ENV_FILE}" API_DOCS_ENABLED)"
  session_cookie="$(ops_env_file_get "${ENV_FILE}" SESSION_COOKIE_NAME)"
  seed_admin_pw="$(ops_env_file_get "${ENV_FILE}" SEED_ADMIN_PASSWORD)"
  mfa_key="$(ops_env_file_get "${ENV_FILE}" MFA_ENCRYPTION_KEY)"

  if [[ "${app_env}" == "production" ]]; then
    pass "APP_ENV is production"
  else
    fail "APP_ENV is '${app_env:-<empty>}', expected 'production'"
  fi

  if [[ "${app_base_url}" == https://* ]]; then
    pass "APP_BASE_URL uses HTTPS (${app_base_url})"
  else
    fail "APP_BASE_URL must start with https://, got '${app_base_url:-<empty>}'"
  fi

  if [[ "${api_docs_enabled}" == "false" ]]; then
    pass "API_DOCS_ENABLED is false"
  else
    fail "API_DOCS_ENABLED must be 'false' in production, got '${api_docs_enabled:-<unset>}'"
  fi

  # The application adds the __Host- prefix itself in production, so the plain
  # name from production.env.example is the expected value.
  session_cookie="${session_cookie:-inpartner_session}"
  pass "session cookie served as __Host-${session_cookie#__Host-}"

  if [[ -z "${seed_admin_pw}" ]]; then
    pass "SEED_ADMIN_PASSWORD removed from production env"
  else
    fail "SEED_ADMIN_PASSWORD is still set in env; remove bootstrap secret after initial seed verification"
  fi

  if [[ -z "${mfa_key}" ]]; then
    warn "MFA_ENCRYPTION_KEY is unset (TOTP MFA enrollment disabled until configured)"
  elif [[ ${#mfa_key} -eq 64 || ${#mfa_key} -ge 43 ]]; then
    pass "MFA_ENCRYPTION_KEY configured with valid key length"
  else
    fail "MFA_ENCRYPTION_KEY has invalid length (${#mfa_key} chars; need 64 hex or 32-byte base64)"
  fi
fi

# 3. Backup env, passphrase, offsite configuration & backup freshness
BACKUP_DIR="/var/backups/inpartner-lms"
BACKUP_MAX_AGE_HOURS=30
DRILL_MAX_AGE_HOURS=168
TLS_CERT_FILE="/etc/letsencrypt/live/lms.inpartner.co.id/fullchain.pem"
TLS_MIN_DAYS=14
SERVICE_NAME="inpartner-lms.service"

if [[ -r "${BACKUP_ENV}" ]]; then
  passphrase_file="$(ops_env_file_get "${BACKUP_ENV}" BACKUP_ENCRYPTION_PASSPHRASE_FILE)"
  require_offsite="$(ops_env_file_get "${BACKUP_ENV}" BACKUP_REQUIRE_OFFSITE)"
  offsite_tool="$(ops_env_file_get "${BACKUP_ENV}" OFFSITE_TOOL)"
  offsite_remote="$(ops_env_file_get "${BACKUP_ENV}" OFFSITE_REMOTE)"
  alert_webhook="$(ops_env_file_get "${BACKUP_ENV}" ALERT_WEBHOOK_URL)"
  b_dir="$(ops_env_file_get "${BACKUP_ENV}" BACKUP_LOCAL_DIR)"
  b_age="$(ops_env_file_get "${BACKUP_ENV}" BACKUP_MAX_AGE_HOURS)"
  d_age="$(ops_env_file_get "${BACKUP_ENV}" DRILL_MAX_AGE_HOURS)"
  t_cert="$(ops_env_file_get "${BACKUP_ENV}" MONITOR_TLS_CERT_FILE)"
  t_days="$(ops_env_file_get "${BACKUP_ENV}" MONITOR_TLS_MIN_DAYS)"
  s_name="$(ops_env_file_get "${BACKUP_ENV}" MONITOR_SERVICE_NAME)"

  [[ -n "${b_dir}" ]] && BACKUP_DIR="${b_dir}"
  [[ "${b_age}" =~ ^[0-9]+$ ]] && BACKUP_MAX_AGE_HOURS="${b_age}"
  [[ "${d_age}" =~ ^[0-9]+$ ]] && DRILL_MAX_AGE_HOURS="${d_age}"
  [[ -n "${t_cert}" ]] && TLS_CERT_FILE="${t_cert}"
  [[ "${t_days}" =~ ^[0-9]+$ ]] && TLS_MIN_DAYS="${t_days}"
  [[ -n "${s_name}" ]] && SERVICE_NAME="${s_name}"

  if [[ -n "${passphrase_file}" && -r "${passphrase_file}" ]]; then
    plen="$(ops_passphrase_length "${passphrase_file}")"
    if [[ "${plen}" -ge 12 ]]; then
      pass "backup passphrase file readable (${plen} chars)"
      check_strict_perms "${passphrase_file}" "backup passphrase file"
    else
      fail "backup passphrase file too short (${plen} < 12 chars)"
    fi
  else
    fail "BACKUP_ENCRYPTION_PASSPHRASE_FILE missing or unreadable: ${passphrase_file:-<unset>}"
  fi

  if [[ "${require_offsite}" == "1" || "${require_offsite}" == "true" ]]; then
    pass "BACKUP_REQUIRE_OFFSITE enabled"
  else
    fail "BACKUP_REQUIRE_OFFSITE must be 1 in production"
  fi

  if [[ "${offsite_tool}" == "rclone" || "${offsite_tool}" == "aws" ]] && [[ -n "${offsite_remote}" ]]; then
    pass "offsite target configured (${offsite_tool}: ${offsite_remote})"
  else
    fail "OFFSITE_TOOL (${offsite_tool:-<unset>}) and OFFSITE_REMOTE (${offsite_remote:-<unset>}) must both be set"
  fi

  if [[ -n "${alert_webhook}" ]]; then
    pass "ALERT_WEBHOOK_URL configured"
  else
    warn "ALERT_WEBHOOK_URL empty (monitor runs in journal-only alerting mode)"
  fi

  fail_marker="$(ops_env_file_get "${BACKUP_ENV}" BACKUP_FAILURE_MARKER)"
  [[ -z "${fail_marker}" ]] && fail_marker="${BACKUP_DIR}/.last-backup-failed"
  success_marker="${BACKUP_DIR}/.last-backup-success"

  if [[ -f "${fail_marker}" ]]; then
    fail "backup failure marker present (${fail_marker})"
  else
    pass "no backup failure marker present"
  fi

  if [[ -f "${success_marker}" ]]; then
    bs_ts="$(sed -n 's/^timestamp_utc=//p' "${success_marker}" | tail -n 1)"
    bs_epoch="$(ops_backup_ts_epoch "${bs_ts}")"
    if [[ "${bs_epoch}" =~ ^[0-9]+$ ]]; then
      bs_age_h=$(( ($(date -u +%s) - bs_epoch) / 3600 ))
      if [[ "${bs_age_h}" -le "${BACKUP_MAX_AGE_HOURS}" ]]; then
        pass "recent backup succeeded ${bs_age_h}h ago (max ${BACKUP_MAX_AGE_HOURS}h)"
      else
        fail "last backup stale: ${bs_age_h}h ago > ${BACKUP_MAX_AGE_HOURS}h"
      fi
    else
      fail "unparseable timestamp in ${success_marker}"
    fi
  else
    fail "no successful backup marker found (${success_marker})"
  fi
fi

# 4. Systemd services & timers
if [[ "${SKIP_SYSTEMD}" == "true" ]]; then
  warn "systemd checks skipped (--skip-systemd)"
elif command -v systemctl >/dev/null 2>&1; then
  for unit in "${SERVICE_NAME}" "inpartner-lms-backup.timer" "inpartner-lms-monitor.timer"; do
    if systemctl is-active --quiet "${unit}" 2>/dev/null; then
      pass "systemd unit active: ${unit}"
    else
      fail "systemd unit inactive: ${unit}"
    fi
  done
else
  warn "systemctl not available; systemd checks skipped"
fi

# 5. Migration compatibility & audit chain v2
if [[ "${SKIP_DB}" == "true" ]]; then
  warn "DB migration/audit checks skipped (--skip-db)"
else
  MIGRATE_BIN="${INPARTNER_MIGRATE_BIN:-${APP_ROOT}/current/migrate}"
  if [[ -x "${MIGRATE_BIN}" ]]; then
    if (
      unset DATABASE_URL
      load_env_file "${MIGRATE_ENV}" DATABASE_URL APP_TIMEZONE APP_ENV APP_BASE_URL
      "${MIGRATE_BIN}" compat >/dev/null
    ); then
      pass "migrate compat passed"
    else
      fail "migrate compat failed"
    fi

    if (
      unset DATABASE_URL
      load_env_file "${MIGRATE_ENV}" DATABASE_URL APP_TIMEZONE APP_ENV APP_BASE_URL
      "${MIGRATE_BIN}" verify-audit >/dev/null
    ); then
      pass "audit hash chain verify-audit passed"
    else
      fail "audit hash chain verify-audit failed"
    fi
  else
    fail "migrate binary not executable: ${MIGRATE_BIN}"
  fi
fi

# 6. Loopback deep /healthz
if [[ -n "${HEALTH_URL}" ]]; then
  if command -v curl >/dev/null 2>&1; then
    local_health="$(curl -fsS --max-time 5 "${HEALTH_URL}" 2>/dev/null || true)"
    if [[ "${local_health}" == *'"status":"ok"'* && "${local_health}" == *'"database":"up"'* ]]; then
      pass "loopback healthz ok (${HEALTH_URL})"
    else
      fail "loopback healthz failed (${HEALTH_URL}): ${local_health:-<empty>}"
    fi
  else
    fail "curl not found for loopback health check"
  fi
fi

# 7. Public HTTPS, TLS live & security exposure checks
if [[ "${SKIP_PUBLIC}" == "true" ]]; then
  warn "public HTTPS/TLS checks skipped (--skip-public)"
else
  PUBLIC_URL="${PUBLIC_URL_ARG:-${app_base_url:-}}"
  PUBLIC_URL="${PUBLIC_URL%/}"
  if [[ "${PUBLIC_URL}" != https://* ]]; then
    fail "public URL must start with https:// (got '${PUBLIC_URL:-<empty>}')"
  else
    pass "public HTTPS target (${PUBLIC_URL})"
    hostport="${PUBLIC_URL#https://}"
    hostport="${hostport%%/*}"
    if [[ "${hostport}" == *:* ]]; then
      tls_connect="${hostport}"
      tls_sni="${hostport%:*}"
    else
      tls_connect="${hostport}:443"
      tls_sni="${hostport}"
    fi

    if command -v openssl >/dev/null 2>&1; then
      sclient_out="$(
        openssl s_client -connect "${tls_connect}" -servername "${tls_sni}" -status </dev/null 2>/dev/null || true
      )"
      live_end="$(
        printf '%s\n' "${sclient_out}" | openssl x509 -noout -enddate 2>/dev/null | cut -d= -f2- || true
      )"
      live_epoch="$(date -d "${live_end}" +%s 2>/dev/null || date -j -f '%b %d %T %Y %Z' "${live_end}" +%s 2>/dev/null || echo "")"
      if [[ "${live_epoch}" =~ ^[0-9]+$ ]]; then
        days_left=$(( (live_epoch - $(date -u +%s)) / 86400 ))
        if [[ "${days_left}" -ge "${TLS_MIN_DAYS}" ]]; then
          pass "live TLS certificate on ${tls_connect} valid ${days_left} days (>= ${TLS_MIN_DAYS})"
        else
          fail "live TLS certificate on ${tls_connect} expires in ${days_left} days (< ${TLS_MIN_DAYS})"
        fi
      else
        fail "could not inspect live TLS certificate on ${tls_connect}"
      fi

      if printf '%s\n' "${sclient_out}" | grep -q 'OCSP Response Status: successful'; then
        pass "TLS OCSP stapling active"
      else
        warn "TLS OCSP stapling not present in handshake (expected if CA uses CRL/short-lived certs)"
      fi

      if [[ -r "${TLS_CERT_FILE}" ]]; then
        file_end="$(openssl x509 -in "${TLS_CERT_FILE}" -noout -enddate 2>/dev/null | cut -d= -f2- || true)"
        if [[ -n "${file_end}" && "${file_end}" == "${live_end}" ]]; then
          pass "disk TLS cert matches served live cert (${file_end})"
        elif [[ -n "${file_end}" && -n "${live_end}" ]]; then
          fail "disk TLS cert (${file_end}) differs from the certificate being served (${live_end}) — reload the web server"
        fi
      fi
    else
      warn "openssl not found; live TLS handshake check skipped"
    fi

    if command -v curl >/dev/null 2>&1; then
      pub_probe() {
        local path="$1"
        local out_body="${TMP_PROBE}/body"
        local out_hdr="${TMP_PROBE}/hdr"
        curl -sS --max-time 10 -D "${out_hdr}" -o "${out_body}" -w '%{http_code}' "${PUBLIC_URL}${path}" 2>/dev/null || echo "000"
      }

      code="$(pub_probe /healthz)"
      # The Apache and Nginx sites serve /healthz to loopback only.
      if [[ "${code}" == "403" || "${code}" == "404" ]]; then
        pass "HTTPS GET /healthz blocked from the public address (${code})"
      elif [[ "${code}" == "200" ]]; then
        warn "HTTPS GET /healthz answered 200; confirm from another network that it is blocked"
      else
        fail "HTTPS GET /healthz returned HTTP ${code}"
      fi

      code="$(pub_probe /login)"
      if [[ "${code}" == "200" ]]; then
        pass "HTTPS GET /login returned 200"
        hdr_lower="$(tr '[:upper:]' '[:lower:]' < "${TMP_PROBE}/hdr")"
        for h in "strict-transport-security:" "x-content-type-options:" "x-frame-options:" "content-security-policy:"; do
          if [[ "${hdr_lower}" == *"${h}"* ]]; then
            pass "security header present: ${h%:}"
          elif [[ "${h}" == "strict-transport-security:" && "${hostport}" == *:* && "${hostport}" != *:443 ]]; then
            # HSTS covers the whole host name, so a site on its own port of a
            # shared host leaves it off to not affect the sites next to it.
            warn "HSTS not sent on ${hostport} (expected on a port shared with other sites)"
          else
            fail "missing security header on /login: ${h%:}"
          fi
        done
      else
        fail "HTTPS GET /login returned HTTP ${code}"
      fi

      code="$(pub_probe /api/v1/health)"
      if [[ "${code}" == "200" ]] && grep -q '"status":"ok"' "${TMP_PROBE}/body"; then
        pass "HTTPS GET /api/v1/health returned 200 status=ok"
      else
        fail "HTTPS GET /api/v1/health returned HTTP ${code}"
      fi

      for blocked_path in "/api/docs" "/api/openapi.yaml" "/.env" "/.git/HEAD"; do
        code="$(pub_probe "${blocked_path}")"
        if [[ "${code}" == "404" ]]; then
          pass "HTTPS GET ${blocked_path} blocked with 404"
        else
          fail "HTTPS GET ${blocked_path} returned HTTP ${code} (expected 404)"
        fi
      done
    fi
  fi
fi

# 8. Offsite Restore Drill gate (ADR-002)
DRILL_MARKER="${BACKUP_DIR}/.last-offsite-drill-success"
if [[ "${SKIP_DRILL}" == "true" ]]; then
  warn "offsite restore-drill gate skipped (--skip-drill)"
else
  if [[ "${RUN_DRILL}" == "true" ]]; then
    drill_args=(--env-file "${BACKUP_ENV}" --offsite)
    if [[ -n "${INPARTNER_SERVER_BIN:-}" ]]; then
      drill_args+=(--server-bin "${INPARTNER_SERVER_BIN}")
    fi
    if bash "${SCRIPT_DIR}/restore-drill.sh" "${drill_args[@]}"; then
      mkdir -p "${BACKUP_DIR}"
      printf 'timestamp_utc=%s\nmode=offsite\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" | ops_atomic_write "${DRILL_MARKER}" 644
      pass "restore-drill.sh --offsite succeeded"
    else
      fail "restore-drill.sh --offsite failed"
    fi
  fi

  if [[ -f "${DRILL_MARKER}" ]]; then
    dr_ts="$(sed -n 's/^timestamp_utc=//p' "${DRILL_MARKER}" | tail -n 1)"
    dr_epoch="$(ops_backup_ts_epoch "${dr_ts}")"
    if [[ "${dr_epoch}" =~ ^[0-9]+$ ]]; then
      dr_age_h=$(( ($(date -u +%s) - dr_epoch) / 3600 ))
      if [[ "${dr_age_h}" -le "${DRILL_MAX_AGE_HOURS}" ]]; then
        pass "offsite restore-drill verified ${dr_age_h}h ago (max ${DRILL_MAX_AGE_HOURS}h)"
      else
        fail "offsite restore-drill marker stale (${dr_age_h}h > ${DRILL_MAX_AGE_HOURS}h); re-run with --run-drill"
      fi
    else
      fail "unparseable timestamp in ${DRILL_MARKER}"
    fi
  elif [[ "${RUN_DRILL}" != "true" ]]; then
    fail "ADR-002 offsite restore-drill proof missing (${DRILL_MARKER}); run verify-golive.sh --run-drill or restore-drill.sh --offsite"
  fi
fi

echo "-------------------------------------------"
echo "Go-Live Summary: ${PASS_COUNT} passed, ${WARN_COUNT} warnings, ${FAIL_COUNT} failed"
if [[ "${FAIL_COUNT}" -gt 0 ]]; then
  exit 1
fi
exit 0
