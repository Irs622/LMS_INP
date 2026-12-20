#!/usr/bin/env bash
set -euo pipefail

# INPARTNER LMS — Encrypted PostgreSQL + Storage Backup Script
# Usage:
#   backup.sh [--db-only] [--output-dir <dir>] [--env-file <path>]
#
# Offsite policy (fail fast, before any dump):
#   OFFSITE_TOOL must be chosen explicitly: none | rclone | aws.
#   OFFSITE_TOOL=none is refused when BACKUP_REQUIRE_OFFSITE=1/true or
#   APP_ENV=production. rclone/aws require OFFSITE_REMOTE.
# On any failure a marker file is written and, if ALERT_WEBHOOK_URL is set,
# a generic JSON alert (no secrets) is POSTed; alert failures never mask
# the original backup error.

umask 077

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
if [[ ! -r "${SCRIPT_DIR}/env-lib.sh" ]]; then
  echo "ERROR: env-lib.sh not found next to backup.sh (${SCRIPT_DIR})" >&2
  exit 1
fi
# shellcheck disable=SC1091
source "${SCRIPT_DIR}/env-lib.sh"

DB_ONLY=false
OUTPUT_DIR_OVERRIDE=""
ENV_FILE=""
BACKUP_STAGE="args"
OUT_DIR=""
WORK_DIR=""

sanitize_token() {
  # Hostname/stage go into a JSON payload; keep only safe characters.
  printf '%s' "$1" | tr -c 'A-Za-z0-9._-' '_'
}

send_alert_webhook() {
  # $1 = event name, $2 = exit code. Generic payload only: no env values,
  # no URLs, no paths that could carry credentials.
  local event="$1" rc="$2"
  if [[ -z "${ALERT_WEBHOOK_URL:-}" ]]; then
    return 0
  fi
  if ! command -v curl >/dev/null 2>&1; then
    echo "WARN: ALERT_WEBHOOK_URL is set but curl is not installed; alert not sent" >&2
    return 0
  fi
  local payload
  payload="{\"event\":\"$(sanitize_token "${event}")\",\"service\":\"inpartner-lms-backup\",\"hostname\":\"$(sanitize_token "$(hostname 2>/dev/null || echo unknown)")\",\"timestamp_utc\":\"$(date -u +%Y-%m-%dT%H:%M:%SZ)\",\"stage\":\"$(sanitize_token "${BACKUP_STAGE}")\",\"exit_code\":${rc}}"
  if ! curl -fsS --max-time 10 -H 'Content-Type: application/json' \
      -d "${payload}" "${ALERT_WEBHOOK_URL}" >/dev/null 2>&1; then
    echo "WARN: failed to send backup alert webhook (original backup error is unchanged)" >&2
  fi
  return 0
}

failure_marker_path() {
  if [[ -n "${BACKUP_FAILURE_MARKER:-}" ]]; then
    printf '%s' "${BACKUP_FAILURE_MARKER}"
  else
    printf '%s/.last-backup-failed' "${OUT_DIR:-${OUTPUT_DIR_OVERRIDE:-${BACKUP_LOCAL_DIR:-/var/backups/inpartner-lms}}}"
  fi
}

record_failure() {
  local rc="$1"
  local marker
  marker="$(failure_marker_path)"
  if mkdir -p "$(dirname "${marker}")" 2>/dev/null; then
    {
      echo "timestamp_utc=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
      echo "hostname=$(hostname 2>/dev/null || echo unknown)"
      echo "stage=${BACKUP_STAGE}"
      echo "exit_code=${rc}"
    } > "${marker}" 2>/dev/null || true
    chmod 600 "${marker}" 2>/dev/null || true
  fi
  echo "ERROR: backup FAILED at stage '${BACKUP_STAGE}' (exit ${rc}); failure marker: ${marker}" >&2
  send_alert_webhook "backup_failed" "${rc}"
}

fail() {
  echo "ERROR: $*" >&2
  record_failure 1
  exit 1
}

on_error() {
  local rc=$?
  record_failure "${rc}"
  exit "${rc}"
}

cleanup() {
  if [[ -n "${WORK_DIR}" && -d "${WORK_DIR}" ]]; then
    rm -rf "${WORK_DIR}"
  fi
}
trap cleanup EXIT
trap on_error ERR

while [[ $# -gt 0 ]]; do
  case "$1" in
    --db-only)
      DB_ONLY=true
      shift
      ;;
    --output-dir)
      OUTPUT_DIR_OVERRIDE="${2:-}"
      shift 2
      ;;
    --env-file)
      ENV_FILE="${2:-}"
      shift 2
      ;;
    -h|--help)
      echo "Usage: $0 [--db-only] [--output-dir <dir>] [--env-file <path>]"
      exit 0
      ;;
    *)
      fail "unknown argument: $1"
      ;;
  esac
done

BACKUP_STAGE="env"
BACKUP_ENV_VARS=(
  DATABASE_URL STORAGE_DIR BACKUP_LOCAL_DIR BACKUP_RETENTION_DAYS
  BACKUP_ENCRYPTION_PASSPHRASE_FILE BACKUP_REQUIRE_OFFSITE
  BACKUP_FAILURE_MARKER OFFSITE_TOOL OFFSITE_REMOTE AWS_ENDPOINT_URL
  ALERT_WEBHOOK_URL APP_ENV APP_TIMEZONE
)
if [[ -n "${ENV_FILE}" ]]; then
  if [[ ! -r "${ENV_FILE}" ]]; then
    fail "env file not readable: ${ENV_FILE}"
  fi
  load_env_file "${ENV_FILE}" "${BACKUP_ENV_VARS[@]}"
elif [[ -z "${DATABASE_URL:-}" && -r "/etc/inpartner-lms/backup.env" ]]; then
  load_env_file "/etc/inpartner-lms/backup.env" "${BACKUP_ENV_VARS[@]}"
fi

# --- Offsite policy: validate before touching the database (fail fast). ---
BACKUP_STAGE="validate-offsite"
OFFSITE_BACKEND="${OFFSITE_TOOL:-}"
if [[ -z "${OFFSITE_BACKEND}" ]]; then
  fail "OFFSITE_TOOL is not set: choose explicitly one of none, rclone, or aws (see deploy/env/backup.env.example). Refusing to guess whether this backup leaves the host."
fi
case "${OFFSITE_BACKEND}" in
  none|rclone|aws) ;;
  *)
    fail "unsupported OFFSITE_TOOL: ${OFFSITE_BACKEND} (expected none, rclone, or aws)"
    ;;
esac
REQUIRE_OFFSITE=false
case "${BACKUP_REQUIRE_OFFSITE:-}" in
  1|true|True|TRUE|yes|Yes|YES) REQUIRE_OFFSITE=true ;;
esac
if [[ "${OFFSITE_BACKEND}" == "none" ]]; then
  if [[ "${REQUIRE_OFFSITE}" == "true" ]]; then
    fail "OFFSITE_TOOL=none but BACKUP_REQUIRE_OFFSITE=${BACKUP_REQUIRE_OFFSITE}: offsite copy is required. Configure rclone/aws + OFFSITE_REMOTE, or unset BACKUP_REQUIRE_OFFSITE only for a deliberate local-only drill/test backup."
  fi
  if [[ "${APP_ENV:-}" == "production" ]]; then
    fail "OFFSITE_TOOL=none with APP_ENV=production: production backups must leave the host. Configure rclone/aws + OFFSITE_REMOTE."
  fi
  echo "[backup] WARN: OFFSITE_TOOL=none (explicit): archive will stay on this host only." >&2
else
  if [[ -z "${OFFSITE_REMOTE:-}" ]]; then
    fail "OFFSITE_TOOL=${OFFSITE_BACKEND} requires OFFSITE_REMOTE to be set"
  fi
fi

BACKUP_STAGE="validate"
require_cmd() {
  if ! command -v "$1" >/dev/null 2>&1; then
    fail "required command not found: $1"
  fi
}

hash_files() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$@"
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$@"
  else
    fail "neither sha256sum nor shasum is installed"
  fi
}

require_cmd pg_dump
require_cmd openssl
require_cmd tar
if [[ "${OFFSITE_BACKEND}" != "none" ]]; then
  require_cmd "${OFFSITE_BACKEND}"
fi

if [[ -z "${DATABASE_URL:-}" ]]; then
  fail "DATABASE_URL is required"
fi
if [[ -z "${BACKUP_ENCRYPTION_PASSPHRASE_FILE:-}" || ! -r "${BACKUP_ENCRYPTION_PASSPHRASE_FILE}" ]]; then
  fail "BACKUP_ENCRYPTION_PASSPHRASE_FILE is missing or unreadable"
fi

key_mode="$(stat -c '%a' "${BACKUP_ENCRYPTION_PASSPHRASE_FILE}" 2>/dev/null || stat -f '%Lp' "${BACKUP_ENCRYPTION_PASSPHRASE_FILE}" 2>/dev/null || echo "")"
if [[ -n "${key_mode}" && "${key_mode}" != "600" && "${key_mode}" != "400" ]]; then
  echo "WARN: encryption key file permissions (${key_mode}) should be 600 or 400: ${BACKUP_ENCRYPTION_PASSPHRASE_FILE}" >&2
fi

OUT_DIR="${OUTPUT_DIR_OVERRIDE:-${BACKUP_LOCAL_DIR:-/var/backups/inpartner-lms}}"
RETENTION_DAYS="${BACKUP_RETENTION_DAYS:-14}"
STORAGE_PATH="${STORAGE_DIR:-}"

mkdir -p "${OUT_DIR}"
chmod 750 "${OUT_DIR}" || true

WORK_DIR="$(mktemp -d)"

TS="$(date -u +%Y%m%dT%H%M%SZ)"
MODE="full"
if [[ "${DB_ONLY}" == "true" ]]; then
  MODE="db-only"
fi

BACKUP_STAGE="dump"
echo "[backup] Dumping PostgreSQL database..."
pg_dump \
  --format=custom \
  --compress=6 \
  --no-owner \
  --no-privileges \
  --file="${WORK_DIR}/db.dump" \
  "${DATABASE_URL}"

HAS_STORAGE=false
if [[ "${DB_ONLY}" != "true" && -n "${STORAGE_PATH}" ]]; then
  BACKUP_STAGE="storage"
  if [[ -d "${STORAGE_PATH}" ]]; then
    echo "[backup] Archiving storage directory: ${STORAGE_PATH}"
    tar -C "${STORAGE_PATH}" -czf "${WORK_DIR}/storage.tar.gz" .
    HAS_STORAGE=true
  else
    echo "[backup] WARN: STORAGE_DIR does not exist (${STORAGE_PATH}); archive will NOT contain storage files." >&2
  fi
fi

RELEASE_TARGET="unknown"
if [[ -L "/opt/inpartner-lms/current" ]]; then
  RELEASE_TARGET="$(readlink "/opt/inpartner-lms/current" || echo "unknown")"
fi

cat > "${WORK_DIR}/metadata.txt" <<EOF
timestamp_utc=${TS}
hostname=$(hostname)
mode=${MODE}
has_storage=${HAS_STORAGE}
offsite_tool=${OFFSITE_BACKEND}
release=${RELEASE_TARGET}
EOF

BACKUP_STAGE="checksum"
(
  cd "${WORK_DIR}"
  if [[ "${HAS_STORAGE}" == "true" ]]; then
    hash_files db.dump storage.tar.gz metadata.txt > SHA256SUMS
  else
    hash_files db.dump metadata.txt > SHA256SUMS
  fi
)

ARCHIVE_NAME="inpartner-lms-${TS}.tar.enc"
ARCHIVE_PATH="${OUT_DIR%/}/${ARCHIVE_NAME}"

BACKUP_STAGE="archive"
echo "[backup] Creating encrypted archive: ${ARCHIVE_PATH}"
tar -C "${WORK_DIR}" -cf - . | \
  openssl enc -aes-256-cbc -pbkdf2 -iter 200000 -salt \
    -pass "file:${BACKUP_ENCRYPTION_PASSPHRASE_FILE}" \
    -out "${ARCHIVE_PATH}"

(
  cd "${OUT_DIR}"
  hash_files "${ARCHIVE_NAME}" > "${ARCHIVE_NAME}.sha256"
)

chmod 600 "${ARCHIVE_PATH}" "${ARCHIVE_PATH}.sha256"

if [[ "${OFFSITE_BACKEND}" != "none" ]]; then
  BACKUP_STAGE="offsite"
  case "${OFFSITE_BACKEND}" in
    rclone)
      echo "[backup] Uploading archive to offsite rclone remote: ${OFFSITE_REMOTE}"
      rclone copy "${ARCHIVE_PATH}" "${OFFSITE_REMOTE}"
      rclone copy "${ARCHIVE_PATH}.sha256" "${OFFSITE_REMOTE}"
      ;;
    aws)
      echo "[backup] Uploading archive to offsite S3 target: ${OFFSITE_REMOTE}"
      if [[ -n "${AWS_ENDPOINT_URL:-}" ]]; then
        aws --endpoint-url "${AWS_ENDPOINT_URL}" s3 cp "${ARCHIVE_PATH}" "${OFFSITE_REMOTE%/}/${ARCHIVE_NAME}"
        aws --endpoint-url "${AWS_ENDPOINT_URL}" s3 cp "${ARCHIVE_PATH}.sha256" "${OFFSITE_REMOTE%/}/${ARCHIVE_NAME}.sha256"
      else
        aws s3 cp "${ARCHIVE_PATH}" "${OFFSITE_REMOTE%/}/${ARCHIVE_NAME}"
        aws s3 cp "${ARCHIVE_PATH}.sha256" "${OFFSITE_REMOTE%/}/${ARCHIVE_NAME}.sha256"
      fi
      ;;
  esac
fi

BACKUP_STAGE="retention"
if [[ "${RETENTION_DAYS}" =~ ^[0-9]+$ && "${RETENTION_DAYS}" -gt 0 ]]; then
  find "${OUT_DIR}" -maxdepth 1 -type f \( -name 'inpartner-lms-*.tar.enc' -o -name 'inpartner-lms-*.tar.enc.sha256' \) \
    -mtime "+${RETENTION_DAYS}" -delete
fi

# Success clears any stale failure marker.
rm -f "$(failure_marker_path)" 2>/dev/null || true

echo "BACKUP_FILE=${ARCHIVE_PATH}"
