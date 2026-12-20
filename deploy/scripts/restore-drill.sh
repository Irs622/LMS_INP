#!/usr/bin/env bash
set -euo pipefail

# INPARTNER LMS — Non-Destructive End-to-End Backup & Restore Verification Drill
# Usage:
#   restore-drill.sh [--env-file <path>]

umask 077

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/../.." && pwd)"
ENV_FILE=""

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

# Safe env parser shared with the other ops scripts: never sources the
# env file as shell code and only exports allowlisted variables.
# shellcheck source=deploy/scripts/env-lib.sh
source "${SCRIPT_DIR}/env-lib.sh"

if [[ -n "${ENV_FILE}" ]]; then
  if [[ ! -r "${ENV_FILE}" ]]; then
    echo "ERROR: env file not readable: ${ENV_FILE}" >&2
    exit 1
  fi
  load_env_file "${ENV_FILE}" DATABASE_URL STORAGE_DIR BACKUP_ENCRYPTION_PASSPHRASE_FILE APP_ENV APP_TIMEZONE
elif [[ -z "${DATABASE_URL:-}" ]]; then
  if [[ -r "/etc/inpartner-lms/backup.env" ]]; then
    load_env_file "/etc/inpartner-lms/backup.env" DATABASE_URL STORAGE_DIR BACKUP_ENCRYPTION_PASSPHRASE_FILE APP_ENV APP_TIMEZONE
  elif [[ -r "${ROOT_DIR}/.env" ]]; then
    load_env_file "${ROOT_DIR}/.env" DATABASE_URL STORAGE_DIR BACKUP_ENCRYPTION_PASSPHRASE_FILE APP_ENV APP_TIMEZONE
  fi
fi

if [[ -z "${DATABASE_URL:-}" ]]; then
  echo "ERROR: DATABASE_URL is required (set in env or pass --env-file)" >&2
  exit 1
fi

for cmd in pg_dump pg_restore psql openssl tar; do
  if ! command -v "${cmd}" >/dev/null 2>&1; then
    echo "ERROR: required command not found: ${cmd}" >&2
    exit 1
  fi
done

DRILL_DIR="$(mktemp -d)"
TS="$(date -u +%Y%m%d%H%M%S)"
SCRATCH_DB="inpartner_lms_drill_${TS}"

replace_db_in_url() {
  local dsn="$1"
  local new_db="$2"
  local base="${dsn%%\?*}"
  local query=""
  if [[ "${dsn}" == *\?* ]]; then
    query="?${dsn#*\?}"
  fi
  local prefix="${base%/*}"
  echo "${prefix}/${new_db}${query}"
}

ADMIN_DB_URL="$(replace_db_in_url "${DATABASE_URL}" "postgres")"
SCRATCH_DB_URL="$(replace_db_in_url "${DATABASE_URL}" "${SCRATCH_DB}")"

cleanup() {
  psql "${ADMIN_DB_URL}" -v ON_ERROR_STOP=0 -c "DROP DATABASE IF EXISTS ${SCRATCH_DB} WITH (FORCE);" >/dev/null 2>&1 || true
  rm -rf "${DRILL_DIR}"
}
trap cleanup EXIT

KEY_FILE="${BACKUP_ENCRYPTION_PASSPHRASE_FILE:-}"
if [[ -z "${KEY_FILE}" || ! -r "${KEY_FILE}" ]]; then
  KEY_FILE="${DRILL_DIR}/ephemeral.key"
  openssl rand -base64 32 > "${KEY_FILE}"
  chmod 600 "${KEY_FILE}"
fi

echo "[drill] 1/4 Creating encrypted backup into ${DRILL_DIR}/backups..."
backup_out="$(
  APP_ENV="drill" \
  OFFSITE_TOOL="none" \
  OFFSITE_REMOTE="" \
  BACKUP_REQUIRE_OFFSITE="0" \
  ALERT_WEBHOOK_URL="" \
  BACKUP_FAILURE_MARKER="${DRILL_DIR}/backup-failure.marker" \
  BACKUP_ENCRYPTION_PASSPHRASE_FILE="${KEY_FILE}" \
  "${SCRIPT_DIR}/backup.sh" --output-dir "${DRILL_DIR}/backups"
)"
ARCHIVE_PATH="$(echo "${backup_out}" | awk -F= '/^BACKUP_FILE=/{print $2}' | tail -n 1)"
if [[ -z "${ARCHIVE_PATH}" || ! -f "${ARCHIVE_PATH}" ]]; then
  echo "ERROR: backup.sh did not produce expected archive" >&2
  exit 1
fi

echo "[drill] 2/4 Creating isolated scratch database ${SCRATCH_DB}..."
psql "${ADMIN_DB_URL}" -v ON_ERROR_STOP=1 -c "CREATE DATABASE ${SCRATCH_DB};" >/dev/null

echo "[drill] 3/4 Restoring encrypted backup into scratch database and staging storage..."
restore_args=(
  --archive "${ARCHIVE_PATH}"
  --passphrase-file "${KEY_FILE}"
  --database-url "${SCRATCH_DB_URL}"
  --confirm-target "${SCRATCH_DB}"
)
if [[ -n "${STORAGE_DIR:-}" && -d "${STORAGE_DIR}" ]]; then
  restore_args+=(--storage-dir "${DRILL_DIR}/restored_storage")
fi
"${SCRIPT_DIR}/restore.sh" "${restore_args[@]}"

echo "[drill] 4/4 Comparing row counts across critical tables..."
tables=(roles system_settings users courses enrollments assessments certificates audit_logs)
for tbl in "${tables[@]}"; do
  src_cnt="$(psql "${DATABASE_URL}" -v ON_ERROR_STOP=1 -tAc "SELECT COUNT(*) FROM ${tbl};" | tr -d '[:space:]')"
  dst_cnt="$(psql "${SCRATCH_DB_URL}" -v ON_ERROR_STOP=1 -tAc "SELECT COUNT(*) FROM ${tbl};" | tr -d '[:space:]')"
  if [[ "${src_cnt}" != "${dst_cnt}" ]]; then
    echo "ERROR: row count mismatch on table ${tbl}: source=${src_cnt} restored=${dst_cnt}" >&2
    exit 1
  fi
  echo "  - ${tbl}: ${dst_cnt} rows (match)"
done

if [[ -n "${STORAGE_DIR:-}" && -d "${STORAGE_DIR}" ]]; then
  src_files="$(find "${STORAGE_DIR}" -type f | wc -l | tr -d '[:space:]')"
  dst_files="$(find "${DRILL_DIR}/restored_storage" -type f | wc -l | tr -d '[:space:]')"
  if [[ "${src_files}" != "${dst_files}" ]]; then
    echo "ERROR: storage file count mismatch: source=${src_files} restored=${dst_files}" >&2
    exit 1
  fi
  echo "  - storage files: ${dst_files} files (match)"
fi

echo "[PASS] Restore drill verified: DB row counts and storage files match 100%."
