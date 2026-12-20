#!/usr/bin/env bash
set -euo pipefail

# INPARTNER LMS — Release Rollback Script
# Usage:
#   rollback.sh <target_version> [--env-file <path>]
#   rollback.sh <target_version> --migrate-down \
#     --schema-from <N> --schema-to <M> \
#     --confirm-schema-rollback <target_version>:<N>-><M> \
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
#   "<target>:<from>-><to>", and a backup file whose mandatory .sha256
#   sidecar verifies. Target schema 0 is refused (restore a backup).
# - Order with --migrate-down: stop app -> down-to using the CURRENT
#   release's migrate binary (it knows the newer migrations) -> switch
#   symlink -> start -> health. The app never serves traffic mid-rollback.
# - On success .previous_release is updated to the version rolled back
#   FROM, so the recorded previous is always the last known-good alternate.
# - Serialized with deploy/backup/restore via the shared ops flock.
#
# Path overrides (tests / non-standard layouts):
#   INPARTNER_APP_ROOT, INPARTNER_ENV_FILE, INPARTNER_SERVICE_NAME,
#   INPARTNER_HEALTH_URL, INPARTNER_HEALTH_ATTEMPTS, INPARTNER_HEALTH_INTERVAL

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

usage() {
  echo "Usage: $0 <target_version> [--env-file <path>]"
  echo "       $0 <target_version> --migrate-down --schema-from <N> --schema-to <M> --confirm-schema-rollback <target_version>:<N>-><M> --backup-file <path> [--env-file <path>]"
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --migrate-down) MIGRATE_DOWN=true; shift ;;
    --schema-from) SCHEMA_FROM="${2:-}"; shift 2 ;;
    --schema-to) SCHEMA_TO="${2:-}"; shift 2 ;;
    --confirm-schema-rollback) CONFIRM_SCHEMA_ROLLBACK="${2:-}"; shift 2 ;;
    --backup-file) BACKUP_FILE="${2:-}"; shift 2 ;;
    --env-file) ENV_FILE="${2:-}"; shift 2 ;;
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
  EXPECTED_CONFIRM="${TARGET_VERSION}:${SCHEMA_FROM}->${SCHEMA_TO}"
  if [[ "${CONFIRM_SCHEMA_ROLLBACK}" != "${EXPECTED_CONFIRM}" ]]; then
    echo "ERROR: --confirm-schema-rollback must be exactly '${EXPECTED_CONFIRM}'. Nothing was changed." >&2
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
  # Checksum sidecar is mandatory in every environment now.
  if ! ops_verify_sidecar "${BACKUP_FILE}"; then
    echo "ERROR: backup verification failed. Nothing was changed." >&2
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
  LIVE_SCHEMA="$("${CURRENT_LINK}/migrate" version 2>/dev/null | sed -n 's/^SCHEMA_VERSION=//p' | tail -n 1)"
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
  # Guards above (explicit from/to + exact confirmation + verified backup)
  # are the operator acknowledgement the Go migrate guard requires.
  if ! ALLOW_PRODUCTION_MIGRATE_DOWN="I_UNDERSTAND_SCHEMA_ROLLBACK" \
      "${CURRENT_LINK}/migrate" down-to "${SCHEMA_TO}"; then
    echo "ERROR: migrate down-to ${SCHEMA_TO} failed; symlink still points at ${CURRENT_VERSION}." >&2
    echo "       Check schema state before retrying: ${CURRENT_LINK}/migrate version" >&2
    if [[ "${SERVICE_WAS_ACTIVE}" == "true" ]]; then
      echo "[rollback] Restarting ${CURRENT_VERSION}..." >&2
      systemctl start "${SERVICE_NAME}" || true
    fi
    exit 1
  fi
fi

echo "[rollback] Switching ${CURRENT_LINK} -> ${TARGET_DIR}"
ln -sfn "${TARGET_DIR}" "${CURRENT_LINK}"
# Ensure the VERSION identity file matches the target (older releases may
# predate it); health check below proves this identity is serving.
printf '%s\n' "${TARGET_VERSION}" > "${TARGET_DIR}/VERSION" 2>/dev/null || true

echo "[rollback] Starting ${SERVICE_NAME}..."
systemctl restart "${SERVICE_NAME}"

echo "[rollback] Verifying health check at ${HEALTH_URL} (must report version ${TARGET_VERSION})..."
if body="$(ops_health_check "${HEALTH_URL}" "${TARGET_VERSION}" "${HEALTH_ATTEMPTS}" "${HEALTH_INTERVAL}")"; then
  # Record the version we came from as the new previous (anti-repeat:
  # a second identical rollback now targets the current version and is
  # refused above).
  if [[ "${CURRENT_VERSION}" != "unknown" ]]; then
    printf '%s\n' "${CURRENT_VERSION}" > "${PREV_FILE}"
    if [[ "${MIGRATE_DOWN}" == "true" ]]; then
      printf '%s\n' "${SCHEMA_FROM}" > "${PREV_SCHEMA_FILE}"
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
