#!/usr/bin/env bash
set -euo pipefail

# INPARTNER LMS — Release Rollback Script
# Usage:
#   rollback.sh [target_version] [--env-file <path>]
#   rollback.sh [target_version] --migrate-down \
#     --confirm-schema-rollback <target_version> --backup-file <path>
#
# Application rollback (symlink switch + restart + health check) is separate
# from schema rollback. The schema is NOT touched unless --migrate-down is
# given, and --migrate-down is refused unless ALL of these hold:
#   - --confirm-schema-rollback exactly matches the target version,
#   - --backup-file points to an existing non-empty backup whose .sha256
#     sidecar verifies (sidecar is mandatory when APP_ENV=production),
#   - the operator has seen the destructive-down-migration warning below.
# All checks run before anything is changed.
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
ENV_FILE="${INPARTNER_ENV_FILE:-/etc/inpartner-lms/env}"
SERVICE_NAME="${INPARTNER_SERVICE_NAME:-inpartner-lms.service}"
HEALTH_URL="${INPARTNER_HEALTH_URL:-http://127.0.0.1:8080/healthz}"
HEALTH_ATTEMPTS="${INPARTNER_HEALTH_ATTEMPTS:-15}"
HEALTH_INTERVAL="${INPARTNER_HEALTH_INTERVAL:-1}"

TARGET_VERSION=""
MIGRATE_DOWN=false
CONFIRM_SCHEMA_ROLLBACK=""
BACKUP_FILE=""

usage() {
  echo "Usage: $0 [target_version] [--env-file <path>]"
  echo "       $0 [target_version] --migrate-down --confirm-schema-rollback <target_version> --backup-file <path> [--env-file <path>]"
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --migrate-down)
      MIGRATE_DOWN=true
      shift
      ;;
    --confirm-schema-rollback)
      CONFIRM_SCHEMA_ROLLBACK="${2:-}"
      shift 2
      ;;
    --backup-file)
      BACKUP_FILE="${2:-}"
      shift 2
      ;;
    --env-file)
      ENV_FILE="${2:-}"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    --*)
      echo "ERROR: unknown argument: $1" >&2
      usage >&2
      exit 1
      ;;
    *)
      if [[ -z "${TARGET_VERSION}" ]]; then
        TARGET_VERSION="$1"
        shift
      else
        echo "ERROR: unexpected argument: $1" >&2
        exit 1
      fi
      ;;
  esac
done

if [[ -z "${TARGET_VERSION}" && -r "${PREV_FILE}" ]]; then
  TARGET_VERSION="$(tr -d '[:space:]' < "${PREV_FILE}")"
fi

if [[ -z "${TARGET_VERSION}" ]]; then
  echo "ERROR: target_version not specified and ${PREV_FILE} not found" >&2
  exit 1
fi
if [[ "${TARGET_VERSION}" == *"/"* || "${TARGET_VERSION}" == *".."* ]]; then
  echo "ERROR: invalid target_version: ${TARGET_VERSION}" >&2
  exit 1
fi

# App-config variables the migrate binary may need. Secrets unrelated to
# migrations (seed passwords etc.) are deliberately not exported.
APP_ENV_VARS=(
  APP_ADDR APP_BASE_URL APP_ENV APP_TIMEZONE DATABASE_URL LOG_LEVEL
  SESSION_COOKIE_NAME SESSION_TTL_HOURS STORAGE_DIR TRUSTED_PROXIES
)

if [[ "${MIGRATE_DOWN}" == "true" ]]; then
  echo "[rollback] ============================================================" >&2
  echo "[rollback] WARNING: SCHEMA ROLLBACK (--migrate-down) requested." >&2
  echo "[rollback] This runs ONE Goose down migration. Down migrations can" >&2
  echo "[rollback] be DESTRUCTIVE: down 00001 drops 23 tables (all LMS data)." >&2
  echo "[rollback] Application rollback alone does not need this. Only" >&2
  echo "[rollback] proceed with a verified backup taken immediately before." >&2
  echo "[rollback] ============================================================" >&2

  if [[ -z "${CONFIRM_SCHEMA_ROLLBACK}" ]]; then
    echo "ERROR: --migrate-down requires --confirm-schema-rollback ${TARGET_VERSION} (exact target version). Nothing was changed." >&2
    exit 1
  fi
  if [[ "${CONFIRM_SCHEMA_ROLLBACK}" != "${TARGET_VERSION}" ]]; then
    echo "ERROR: --confirm-schema-rollback '${CONFIRM_SCHEMA_ROLLBACK}' does not match target version '${TARGET_VERSION}'. Nothing was changed." >&2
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

  # Determine APP_ENV for the production sidecar rule. Prefer the env file
  # (parsed safely, allowlist only); fall back to the process environment.
  if [[ -r "${ENV_FILE}" ]]; then
    load_env_file "${ENV_FILE}" APP_ENV DATABASE_URL APP_TIMEZONE
  fi
  if [[ -f "${BACKUP_FILE}.sha256" ]]; then
    echo "[rollback] Verifying backup checksum sidecar ${BACKUP_FILE}.sha256 ..."
    if command -v sha256sum >/dev/null 2>&1; then
      if ! (cd "$(dirname "${BACKUP_FILE}")" && sha256sum -c "$(basename "${BACKUP_FILE}.sha256")"); then
        echo "ERROR: backup checksum verification FAILED for ${BACKUP_FILE}. Nothing was changed." >&2
        exit 1
      fi
    elif command -v shasum >/dev/null 2>&1; then
      if ! (cd "$(dirname "${BACKUP_FILE}")" && shasum -a 256 -c "$(basename "${BACKUP_FILE}.sha256")"); then
        echo "ERROR: backup checksum verification FAILED for ${BACKUP_FILE}. Nothing was changed." >&2
        exit 1
      fi
    else
      echo "ERROR: neither sha256sum nor shasum is installed; cannot verify backup. Nothing was changed." >&2
      exit 1
    fi
  elif [[ "${APP_ENV:-}" == "production" ]]; then
    echo "ERROR: APP_ENV=production requires a checksum sidecar ${BACKUP_FILE}.sha256 next to --backup-file. Nothing was changed." >&2
    exit 1
  else
    echo "[rollback] WARN: no checksum sidecar ${BACKUP_FILE}.sha256 (mandatory in production); proceeding because APP_ENV is not production." >&2
  fi

  if [[ ! -r "${ENV_FILE}" ]]; then
    echo "ERROR: cannot run --migrate-down without readable env file ${ENV_FILE}. Nothing was changed." >&2
    exit 1
  fi
  if [[ ! -x "${CURRENT_LINK}/migrate" ]]; then
    echo "ERROR: cannot run --migrate-down without ${CURRENT_LINK}/migrate. Nothing was changed." >&2
    exit 1
  fi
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
echo "[rollback] Application rollback: ${CURRENT_VERSION} -> ${TARGET_VERSION} (symlink + restart + health check)."
if [[ "${MIGRATE_DOWN}" == "true" ]]; then
  echo "[rollback] Schema rollback: ONE down migration, confirmed for ${TARGET_VERSION}, backup ${BACKUP_FILE}."
else
  echo "[rollback] Schema: NOT touched (no --migrate-down)."
fi

if [[ "${MIGRATE_DOWN}" == "true" ]]; then
  echo "[rollback] Running one-step Goose down migration from current release..."
  load_env_file "${ENV_FILE}" "${APP_ENV_VARS[@]}"
  # Guards above (exact confirmation + verified backup) are the operator
  # acknowledgement the Go migrate guard requires in production.
  ALLOW_PRODUCTION_MIGRATE_DOWN="I_UNDERSTAND_SCHEMA_ROLLBACK" \
    "${CURRENT_LINK}/migrate" down
fi

echo "[rollback] Switching ${CURRENT_LINK} -> ${TARGET_DIR}"
ln -sfn "${TARGET_DIR}" "${CURRENT_LINK}"

echo "[rollback] Restarting ${SERVICE_NAME}..."
systemctl restart "${SERVICE_NAME}"

echo "[rollback] Verifying health check at ${HEALTH_URL}..."
attempt=1
while [[ "${attempt}" -le "${HEALTH_ATTEMPTS}" ]]; do
  if body="$(curl -fsS --max-time 3 "${HEALTH_URL}" 2>/dev/null)" && [[ "${body}" == *'"status":"ok"'* ]]; then
    echo "[rollback] Rolled back cleanly to ${TARGET_VERSION}."
    exit 0
  fi
  attempt=$((attempt + 1))
  if [[ "${attempt}" -le "${HEALTH_ATTEMPTS}" ]]; then
    sleep "${HEALTH_INTERVAL}"
  fi
done

echo "ERROR: health check failed after rollback to ${TARGET_VERSION} (was ${CURRENT_VERSION})." >&2
if [[ "${MIGRATE_DOWN}" == "true" ]]; then
  echo "       NOTE: the down migration already ran; schema was rolled back one step. Backup: ${BACKUP_FILE}" >&2
else
  echo "       NOTE: schema was not touched by this rollback." >&2
fi
journalctl -u "${SERVICE_NAME}" -n 30 --no-pager >&2 || true
exit 1
