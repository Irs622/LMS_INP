#!/usr/bin/env bash
set -euo pipefail

# INPARTNER LMS — Release Rollback Script
# Usage:
#   rollback.sh <target_version> [--env-file <path>]
#   rollback.sh <target_version> --migrate-down \
#     --schema-from <N> --schema-to <M> \
#     --confirm-schema-rollback '<target_version>:<N>-><M>:<sha12>' \
#     --backup-file <path> [--env-file <path>]
#
# Rules:
# - Target version is EXPLICIT and required (no implicit .previous_release
#   default), and rolling back to the already-current version is refused,
#   so re-running the same command can never repeat a schema downgrade.
# - Application rollback (stop -> symlink switch -> start -> health check
#   proving the target version identity) is separate from schema rollback.
# - Schema rollback requires ALL of: explicit --schema-from/--schema-to
#   matching the LIVE schema version, exact confirmation token
#   "<target>:<from>-><to>:<sha12>" (first 12 characters of the backup's
#   SHA-256), and a full backup of the --schema-from schema whose
#   mandatory .sha256 sidecar verifies. Target schema 0 is refused (restore a backup).
# - Order with --migrate-down: stop app -> down-to using the CURRENT
#   release's migrate binary (it knows the newer migrations) -> switch
#   symlink -> start -> health. The app never serves traffic mid-rollback.
# - On success .previous_release is updated to the version rolled back
#   FROM, so the recorded previous is always the last known-good alternate.
# - Serialized with deploy/backup/restore via the shared ops flock.
#
# Path overrides (tests / non-standard layouts):
#   INPARTNER_APP_ROOT, INPARTNER_ENV_FILE, INPARTNER_MIGRATE_ENV,
#   INPARTNER_SERVICE_NAME, INPARTNER_HEALTH_URL,
#   INPARTNER_HEALTH_ATTEMPTS, INPARTNER_HEALTH_INTERVAL

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
if [[ ! -r "${SCRIPT_DIR}/env-lib.sh" ]]; then
  echo "ERROR: env-lib.sh not found next to rollback.sh (${SCRIPT_DIR})" >&2
  exit 1
fi
# shellcheck disable=SC1091
source "${SCRIPT_DIR}/env-lib.sh"

APP_ROOT="${INPARTNER_APP_ROOT:-/opt/inpartner-lms}"
RELEASES_DIR="${APP_ROOT}/releases"
CURRENT_LINK="${APP_ROOT}/current"
PREV_FILE="${APP_ROOT}/.previous_release"
PREV_SCHEMA_FILE="${APP_ROOT}/.previous_schema"
ENV_FILE="${INPARTNER_ENV_FILE:-/etc/inpartner-lms/env}"
MIGRATE_ENV_FILE="${INPARTNER_MIGRATE_ENV:-/etc/inpartner-lms/migrate.env}"
SERVICE_NAME="${INPARTNER_SERVICE_NAME:-inpartner-lms.service}"
HEALTH_URL="${INPARTNER_HEALTH_URL:-http://127.0.0.1:8080/healthz}"
HEALTH_ATTEMPTS="${INPARTNER_HEALTH_ATTEMPTS:-15}"
HEALTH_INTERVAL="${INPARTNER_HEALTH_INTERVAL:-1}"

TARGET_VERSION=""
MIGRATE_DOWN=false
SCHEMA_FROM=""
SCHEMA_TO=""
CONFIRM_SCHEMA_ROLLBACK=""
BACKUP_FILE=""
BACKUP_ENV_FILE="${INPARTNER_BACKUP_ENV:-/etc/inpartner-lms/backup.env}"
ACK_SCHEMA_COMPAT=""

usage() {
  echo "Usage: $0 <target_version> [--env-file <path>]"
  echo "       $0 <target_version> --migrate-down --schema-from <N> --schema-to <M> --confirm-schema-rollback '<target_version>:<N>-><M>:<first 12 characters of the backup SHA-256>' --backup-file <path> [--env-file <path>]"
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --migrate-down) MIGRATE_DOWN=true; shift ;;
    --schema-from) SCHEMA_FROM="${2:-}"; shift 2 ;;
    --schema-to) SCHEMA_TO="${2:-}"; shift 2 ;;
    --confirm-schema-rollback) CONFIRM_SCHEMA_ROLLBACK="${2:-}"; shift 2 ;;
    --backup-file) BACKUP_FILE="${2:-}"; shift 2 ;;
    --backup-env-file) BACKUP_ENV_FILE="${2:-}"; shift 2 ;;
    --ack-schema-compat) ACK_SCHEMA_COMPAT="${2:-}"; shift 2 ;;
    --env-file) ENV_FILE="${2:-}"; shift 2 ;;
    --migrate-env-file) MIGRATE_ENV_FILE="${2:-}"; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    --*) echo "ERROR: unknown argument: $1" >&2; usage >&2; exit 1 ;;
    *)
      if [[ -z "${TARGET_VERSION}" ]]; then
        TARGET_VERSION="$1"; shift
      else
        echo "ERROR: unexpected argument: $1" >&2; exit 1
      fi
      ;;
  esac
done

if [[ -z "${TARGET_VERSION}" ]]; then
  echo "ERROR: explicit target_version is required (implicit rollback to .previous_release is refused: it made repeated runs keep downgrading the schema)." >&2
  if [[ -r "${PREV_FILE}" ]]; then
    echo "       Recorded previous release: $(tr -d '[:space:]' < "${PREV_FILE}") — pass it explicitly if that is the intent." >&2
  fi
  usage >&2
  exit 1
fi
if [[ "${TARGET_VERSION}" == *"/"* || "${TARGET_VERSION}" == *".."* || "${TARGET_VERSION}" == *" "* ]]; then
  echo "ERROR: invalid target_version: ${TARGET_VERSION}" >&2
  exit 1
fi

TARGET_DIR="${RELEASES_DIR}/${TARGET_VERSION}"
if [[ ! -x "${TARGET_DIR}/server" ]]; then
  echo "ERROR: target release binary not found: ${TARGET_DIR}/server" >&2
  exit 1
fi

CURRENT_VERSION="unknown"
if [[ -L "${CURRENT_LINK}" ]]; then
  CURRENT_VERSION="$(basename "$(readlink "${CURRENT_LINK}")")"
fi
if [[ "${CURRENT_VERSION}" == "${TARGET_VERSION}" ]]; then
  echo "ERROR: already running ${TARGET_VERSION}; refusing a repeated rollback (it would repeat any schema downgrade)." >&2
  exit 1
fi

mkdir -p "${APP_ROOT}"
ops_acquire_lock "${APP_ROOT}/.ops.lock" "${INPARTNER_OPS_LOCK_WAIT:-30}" || exit 1

APP_ENV_VARS=(
  APP_ADDR APP_BASE_URL APP_ENV APP_TIMEZONE APP_VERSION DATABASE_URL LOG_LEVEL
  SESSION_COOKIE_NAME SESSION_TTL_HOURS SESSION_IDLE_TIMEOUT_MINUTES
  API_DOCS_ENABLED STORAGE_DIR TRUSTED_PROXIES
)

load_migrate_dsn() {
  # Resolves MIGRATE_DATABASE_URL from MIGRATE_ENV_FILE (required in
  # production) without overwriting the running app env's DATABASE_URL.
  MIGRATE_DATABASE_URL=""
  if [[ -r "${MIGRATE_ENV_FILE}" ]]; then
    local mig_mode=""
    mig_mode="$(stat -c '%a' "${MIGRATE_ENV_FILE}" 2>/dev/null || stat -f '%Lp' "${MIGRATE_ENV_FILE}" 2>/dev/null || echo "")"
    if [[ -n "${mig_mode}" && "${mig_mode}" != "600" && "${mig_mode}" != "400" ]]; then
      if [[ "${APP_ENV:-}" == "production" ]]; then
        echo "ERROR: migrate env file ${MIGRATE_ENV_FILE} has unsafe permissions (${mig_mode}); require 0600 or 0400 root:root in production. Nothing was changed." >&2
        exit 1
      fi
      echo "[rollback] WARN: migrate env file permissions (${mig_mode}) should be 600 or 400: ${MIGRATE_ENV_FILE}" >&2
    fi
    MIGRATE_DATABASE_URL="$(ops_env_file_get "${MIGRATE_ENV_FILE}" DATABASE_URL)"
    if [[ -z "${MIGRATE_DATABASE_URL}" ]]; then
      echo "ERROR: DATABASE_URL is missing in migrate env file ${MIGRATE_ENV_FILE}. Nothing was changed." >&2
      exit 1
    fi
  elif [[ "${APP_ENV:-}" == "production" ]]; then
    echo "ERROR: missing migrate env file: ${MIGRATE_ENV_FILE} (required in production for migrate operations). Create ${MIGRATE_ENV_FILE} (0600 root:root) from deploy/env/migrate.env.example. Nothing was changed." >&2
    exit 1
  else
    MIGRATE_DATABASE_URL="${DATABASE_URL:-}"
  fi
}

if [[ "${MIGRATE_DOWN}" == "true" ]]; then
  echo "[rollback] ============================================================" >&2
  echo "[rollback] WARNING: SCHEMA ROLLBACK (--migrate-down) requested." >&2
  echo "[rollback] Down migrations can be DESTRUCTIVE or irreversible:" >&2
  echo "[rollback]   00008 certificate links break (token plaintext is gone)," >&2
  echo "[rollback]   00003/00004/00005 destroy pending/draft/retry data (guarded)," >&2
  echo "[rollback]   00007 revokes ALL sessions (everyone logs in again)," >&2
  echo "[rollback]   down 00001 drops 23 tables (refused here: restore instead)." >&2
  echo "[rollback] Application rollback alone does not need this." >&2
  echo "[rollback] ============================================================" >&2

  if [[ ! "${SCHEMA_FROM}" =~ ^[0-9]+$ || ! "${SCHEMA_TO}" =~ ^[0-9]+$ ]]; then
    echo "ERROR: --migrate-down requires explicit --schema-from <N> --schema-to <M> (integers). Nothing was changed." >&2
    exit 1
  fi
  if [[ "${SCHEMA_TO}" -ge "${SCHEMA_FROM}" ]]; then
    echo "ERROR: --schema-to (${SCHEMA_TO}) must be lower than --schema-from (${SCHEMA_FROM}). Nothing was changed." >&2
    exit 1
  fi
  if [[ "${SCHEMA_TO}" -eq 0 ]]; then
    echo "ERROR: schema rollback to 0 is refused (down 00001 drops all tables). Restore a verified backup instead. Nothing was changed." >&2
    exit 1
  fi
  if [[ -z "${BACKUP_FILE}" ]]; then
    echo "ERROR: --migrate-down requires --backup-file <path> (verified backup taken before schema rollback). Nothing was changed." >&2
    exit 1
  fi
  if [[ ! -f "${BACKUP_FILE}" || ! -s "${BACKUP_FILE}" ]]; then
    echo "ERROR: --backup-file does not exist or is empty: ${BACKUP_FILE}. Nothing was changed." >&2
    exit 1
  fi
  # Guard is more than a sidecar: decrypt-verify the whole archive and
  # require metadata proving it is a FULL backup of THIS schema, fresh
  # enough to be a meaningful safety net.
  if ! ops_verify_sidecar "${BACKUP_FILE}"; then
    echo "ERROR: backup verification failed. Nothing was changed." >&2
    exit 1
  fi
  OPS_BIN="$(ops_require_binary ops "${SCRIPT_DIR}")" || exit 1
  load_env_file "${BACKUP_ENV_FILE}" BACKUP_ENCRYPTION_PASSPHRASE_FILE ROLLBACK_BACKUP_MAX_AGE_HOURS 2>/dev/null || true
  if [[ -z "${BACKUP_ENCRYPTION_PASSPHRASE_FILE:-}" || ! -r "${BACKUP_ENCRYPTION_PASSPHRASE_FILE}" ]]; then
    echo "ERROR: cannot verify --backup-file contents: BACKUP_ENCRYPTION_PASSPHRASE_FILE unreadable (from ${BACKUP_ENV_FILE}). A sidecar alone does not prove a restorable backup. Nothing was changed." >&2
    exit 1
  fi
  if ! backup_verify_out="$("${OPS_BIN}" verify-archive \
      --passphrase-file "${BACKUP_ENCRYPTION_PASSPHRASE_FILE}" --in "${BACKUP_FILE}")"; then
    echo "ERROR: backup archive failed AEAD/checksum/metadata verification. Nothing was changed." >&2
    exit 1
  fi
  backup_meta() { printf '%s\n' "${backup_verify_out}" | sed -n "s/^METADATA_$1=//p" | tail -n 1; }
  if [[ "$(backup_meta MODE)" != "full" || "$(backup_meta HAS_STORAGE)" != "true" ]]; then
    echo "ERROR: --backup-file is not a full backup with storage (mode=$(backup_meta MODE) has_storage=$(backup_meta HAS_STORAGE)). Schema rollback requires a full pre-rollback snapshot. Nothing was changed." >&2
    exit 1
  fi
  backup_schema="$(backup_meta SCHEMA_VERSION)"
  if [[ "${backup_schema}" != "${SCHEMA_FROM}" ]]; then
    echo "ERROR: --backup-file schema_version=${backup_schema:-unknown} != --schema-from ${SCHEMA_FROM}: the safety backup does not match the schema being rolled back. Nothing was changed." >&2
    exit 1
  fi
  backup_ts="$(backup_meta TIMESTAMP_UTC)"
  backup_epoch="$(ops_backup_ts_epoch "${backup_ts}")"
  max_age_hours="${ROLLBACK_BACKUP_MAX_AGE_HOURS:-168}"
  if [[ "${backup_epoch}" =~ ^[0-9]+$ && "${max_age_hours}" =~ ^[0-9]+$ ]]; then
    backup_age_hours=$(( ($(date -u +%s) - backup_epoch) / 3600 ))
    if [[ "${backup_age_hours}" -gt "${max_age_hours}" ]]; then
      echo "ERROR: --backup-file is ${backup_age_hours}h old (max ${max_age_hours}h, ROLLBACK_BACKUP_MAX_AGE_HOURS). Take a fresh full backup first. Nothing was changed." >&2
      exit 1
    fi
  else
    echo "ERROR: --backup-file metadata timestamp_utc='${backup_ts}' is unparseable; cannot prove freshness. Nothing was changed." >&2
    exit 1
  fi
  # Ack token binds target, schema move, AND the exact verified backup.
  backup_sha12="$(ops_sha256_file "${BACKUP_FILE}" | cut -c1-12)"
  EXPECTED_CONFIRM="${TARGET_VERSION}:${SCHEMA_FROM}->${SCHEMA_TO}:${backup_sha12}"
  echo "[rollback] Preflight: backup verified full+storage, schema=${backup_schema}, age=${backup_age_hours}h, sha256[0:12]=${backup_sha12}."
  if [[ "${CONFIRM_SCHEMA_ROLLBACK}" != "${EXPECTED_CONFIRM}" ]]; then
    echo "ERROR: --confirm-schema-rollback must be exactly '${EXPECTED_CONFIRM}' (ack binds the verified backup). Nothing was changed." >&2
    exit 1
  fi
  if [[ ! -r "${ENV_FILE}" ]]; then
    echo "ERROR: cannot run --migrate-down without readable env file ${ENV_FILE}. Nothing was changed." >&2
    exit 1
  fi
  if [[ ! -x "${CURRENT_LINK}/migrate" ]]; then
    echo "ERROR: cannot run --migrate-down without ${CURRENT_LINK}/migrate. Nothing was changed." >&2
    exit 1
  fi
  # Bind to the LIVE schema version before stopping anything.
  load_env_file "${ENV_FILE}" "${APP_ENV_VARS[@]}"
  load_migrate_dsn
  LIVE_SCHEMA="$(DATABASE_URL="${MIGRATE_DATABASE_URL}" "${CURRENT_LINK}/migrate" version 2>/dev/null | sed -n 's/^SCHEMA_VERSION=//p' | tail -n 1)"
  if [[ ! "${LIVE_SCHEMA}" =~ ^[0-9]+$ ]]; then
    echo "ERROR: could not read live schema version via ${CURRENT_LINK}/migrate version. Nothing was changed." >&2
    exit 1
  fi
  if [[ "${LIVE_SCHEMA}" != "${SCHEMA_FROM}" ]]; then
    echo "ERROR: live schema version is ${LIVE_SCHEMA}, not --schema-from ${SCHEMA_FROM}. Refusing to guess; nothing was changed." >&2
    echo "       Re-check with: ${CURRENT_LINK}/migrate version" >&2
    exit 1
  fi
fi

# Binary<->schema compatibility preflight (before stopping anything): the
# target binary must expect exactly the schema it will serve. Known
# mismatch is refused outright; unknown expectation (legacy binary) needs
# an explicit ack naming the live schema.
TARGET_EXPECTED=""
if [[ -x "${TARGET_DIR}/migrate" ]]; then
  TARGET_EXPECTED="$(ops_expected_schema "${TARGET_DIR}/migrate")"
fi
LIVE_SCHEMA_NOW=""
if [[ -r "${ENV_FILE}" && -x "${CURRENT_LINK}/migrate" ]]; then
  load_env_file "${ENV_FILE}" "${APP_ENV_VARS[@]}"
  load_migrate_dsn
  LIVE_SCHEMA_NOW="$(DATABASE_URL="${MIGRATE_DATABASE_URL}" "${CURRENT_LINK}/migrate" version 2>/dev/null | sed -n 's/^SCHEMA_VERSION=//p' | tail -n 1)"
  [[ "${LIVE_SCHEMA_NOW}" =~ ^[0-9]+$ ]] || LIVE_SCHEMA_NOW=""
fi
SCHEMA_AFTER_ROLLBACK="${LIVE_SCHEMA_NOW}"
if [[ "${MIGRATE_DOWN}" == "true" ]]; then
  SCHEMA_AFTER_ROLLBACK="${SCHEMA_TO}"
fi
if [[ -n "${TARGET_EXPECTED}" && -n "${SCHEMA_AFTER_ROLLBACK}" ]]; then
  if [[ "${TARGET_EXPECTED}" != "${SCHEMA_AFTER_ROLLBACK}" ]]; then
    echo "ERROR: target release ${TARGET_VERSION} expects schema ${TARGET_EXPECTED}, but after this rollback the schema would be ${SCHEMA_AFTER_ROLLBACK}. Refusing an incompatible rollback; nothing was changed." >&2
    if [[ "${MIGRATE_DOWN}" != "true" ]]; then
      echo "       Add --migrate-down --schema-from ${SCHEMA_AFTER_ROLLBACK} --schema-to ${TARGET_EXPECTED} with a verified full backup, or roll forward instead." >&2
    fi
    exit 1
  fi
  echo "[rollback] Preflight: target expects schema ${TARGET_EXPECTED}; schema after rollback ${SCHEMA_AFTER_ROLLBACK}. Compatible."
else
  expected_ack="${TARGET_VERSION}:${SCHEMA_AFTER_ROLLBACK:-unknown}"
  if [[ "${ACK_SCHEMA_COMPAT}" != "${expected_ack}" ]]; then
    echo "ERROR: cannot prove schema compatibility (target expected='${TARGET_EXPECTED:-unknown}', schema after='${SCHEMA_AFTER_ROLLBACK:-unknown}')." >&2
    echo "       Verify manually (target migrate expected vs live migrate version), then ack exactly: --ack-schema-compat ${expected_ack}. Nothing was changed." >&2
    exit 1
  fi
  echo "[rollback] Preflight: schema compatibility acked by operator (${expected_ack}); deep /healthz remains the final gate."
fi
# Target identity from the binary stamp, not the directory name alone.
TARGET_STAMP="$(ops_binary_version "${TARGET_DIR}/server")"
if [[ -n "${TARGET_STAMP}" && "${TARGET_STAMP}" != "dev" && "${TARGET_STAMP}" != "${TARGET_VERSION}" ]]; then
  echo "ERROR: target server binary stamp is '${TARGET_STAMP}', not '${TARGET_VERSION}'. Refusing to roll back to a mislabeled release. Nothing was changed." >&2
  exit 1
fi

echo "[rollback] Application rollback: ${CURRENT_VERSION} -> ${TARGET_VERSION} (stop + symlink + start + version health check)."
if [[ "${MIGRATE_DOWN}" == "true" ]]; then
  echo "[rollback] Schema rollback: ${SCHEMA_FROM} -> ${SCHEMA_TO}, confirmed '${EXPECTED_CONFIRM}', backup ${BACKUP_FILE}."
else
  echo "[rollback] Schema: NOT touched (no --migrate-down)."
fi

# Stop the app first: neither schema nor binary changes under live traffic.
SERVICE_WAS_ACTIVE=false
if command -v systemctl >/dev/null 2>&1 && systemctl is-active --quiet "${SERVICE_NAME}" 2>/dev/null; then
  SERVICE_WAS_ACTIVE=true
  echo "[rollback] Stopping ${SERVICE_NAME}..."
  systemctl stop "${SERVICE_NAME}"
fi

if [[ "${MIGRATE_DOWN}" == "true" ]]; then
  echo "[rollback] Running migrate down-to ${SCHEMA_TO} from current release (app stopped)..."
  load_env_file "${ENV_FILE}" "${APP_ENV_VARS[@]}"
  load_migrate_dsn
  # Guards above (explicit from/to + exact confirmation + verified backup)
  # are the operator acknowledgement the Go migrate guard requires.
  if ! DATABASE_URL="${MIGRATE_DATABASE_URL}" ALLOW_PRODUCTION_MIGRATE_DOWN="I_UNDERSTAND_SCHEMA_ROLLBACK" \
      "${CURRENT_LINK}/migrate" down-to "${SCHEMA_TO}"; then
    SCHEMA_NOW="$(DATABASE_URL="${MIGRATE_DATABASE_URL}" "${CURRENT_LINK}/migrate" version 2>/dev/null | sed -n 's/^SCHEMA_VERSION=//p' | tail -n 1 || true)"
    echo "ERROR: migrate down-to ${SCHEMA_TO} failed; symlink still points at ${CURRENT_VERSION}." >&2
    echo "       Schema before rollback: ${SCHEMA_FROM}; live schema now: ${SCHEMA_NOW:-unknown}." >&2
    if [[ "${SERVICE_WAS_ACTIVE}" == "true" ]]; then
      if [[ -n "${SCHEMA_NOW}" && "${SCHEMA_NOW}" == "${SCHEMA_FROM}" ]]; then
        echo "[rollback] Live schema still matches ${CURRENT_VERSION} (${SCHEMA_FROM}); restarting..." >&2
        systemctl start "${SERVICE_NAME}" || true
      else
        echo "CRITICAL: partial schema rollback detected (live schema=${SCHEMA_NOW:-unknown}, expected=${SCHEMA_FROM})." >&2
        echo "          Keeping ${SERVICE_NAME} STOPPED so the binary does not serve traffic on an incompatible schema." >&2
        echo "          Check '${CURRENT_LINK}/migrate version' and restore from backup or roll forward." >&2
      fi
    fi
    exit 1
  fi
fi

echo "[rollback] Switching ${CURRENT_LINK} -> ${TARGET_DIR}"
ln -sfn "${TARGET_DIR}" "${CURRENT_LINK}"
if [[ -z "${TARGET_STAMP}" || "${TARGET_STAMP}" == "dev" ]]; then
  # Legacy unstamped binary: VERSION file is its only identity source.
  echo "[rollback] WARN: target binary is unstamped; identity falls back to VERSION file." >&2
  printf '%s\n' "${TARGET_VERSION}" > "${TARGET_DIR}/VERSION" 2>/dev/null || true
  ops_chown_app "${TARGET_DIR}/VERSION" || true
fi

echo "[rollback] Starting ${SERVICE_NAME}..."
systemctl restart "${SERVICE_NAME}"

echo "[rollback] Verifying health check at ${HEALTH_URL} (must report version ${TARGET_VERSION})..."
if body="$(ops_health_check "${HEALTH_URL}" "${TARGET_VERSION}" "${HEALTH_ATTEMPTS}" "${HEALTH_INTERVAL}")"; then
  # Record the version we came from as the new previous (anti-repeat:
  # a second identical rollback now targets the current version and is
  # refused above).
  if [[ "${CURRENT_VERSION}" != "unknown" ]]; then
    printf '%s\n' "${CURRENT_VERSION}" | ops_atomic_write "${PREV_FILE}" 640
    if [[ "${MIGRATE_DOWN}" == "true" ]]; then
      printf '%s\n' "${SCHEMA_FROM}" | ops_atomic_write "${PREV_SCHEMA_FILE}" 640
    fi
  fi
  echo "[rollback] Rolled back cleanly to ${TARGET_VERSION}: ${body}"
  exit 0
fi

echo "ERROR: health check failed after rollback to ${TARGET_VERSION} (was ${CURRENT_VERSION})." >&2
echo "       (Health requires status ok AND version=${TARGET_VERSION}.)" >&2
if [[ "${MIGRATE_DOWN}" == "true" ]]; then
  echo "       NOTE: the schema already moved ${SCHEMA_FROM} -> ${SCHEMA_TO}. Backup: ${BACKUP_FILE}" >&2
else
  echo "       NOTE: schema was not touched by this rollback." >&2
fi
journalctl -u "${SERVICE_NAME}" -n 30 --no-pager >&2 || true
exit 1
