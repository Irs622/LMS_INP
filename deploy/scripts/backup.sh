#!/usr/bin/env bash
set -euo pipefail

# INPARTNER LMS — Encrypted PostgreSQL + Storage Backup Script
# Usage:
#   backup.sh [--db-only] [--output-dir <dir>] [--env-file <path>]

umask 077

DB_ONLY=false
OUTPUT_DIR_OVERRIDE=""
ENV_FILE=""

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
      echo "ERROR: unknown argument: $1" >&2
      exit 1
      ;;
  esac
done

if [[ -n "${ENV_FILE}" ]]; then
  if [[ ! -r "${ENV_FILE}" ]]; then
    echo "ERROR: env file not readable: ${ENV_FILE}" >&2
    exit 1
  fi
  set -a
  # shellcheck disable=SC1090
  source "${ENV_FILE}"
  set +a
elif [[ -z "${DATABASE_URL:-}" && -r "/etc/inpartner-lms/backup.env" ]]; then
  set -a
  # shellcheck disable=SC1091
  source "/etc/inpartner-lms/backup.env"
  set +a
fi

require_cmd() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "ERROR: required command not found: $1" >&2
    exit 1
  fi
}

hash_files() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$@"
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$@"
  else
    echo "ERROR: neither sha256sum nor shasum is installed" >&2
    exit 1
  fi
}

require_cmd pg_dump
require_cmd openssl
require_cmd tar

if [[ -z "${DATABASE_URL:-}" ]]; then
  echo "ERROR: DATABASE_URL is required" >&2
  exit 1
fi
if [[ -z "${BACKUP_ENCRYPTION_PASSPHRASE_FILE:-}" || ! -r "${BACKUP_ENCRYPTION_PASSPHRASE_FILE}" ]]; then
  echo "ERROR: BACKUP_ENCRYPTION_PASSPHRASE_FILE is missing or unreadable" >&2
  exit 1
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
cleanup() {
  rm -rf "${WORK_DIR}"
}
trap cleanup EXIT

TS="$(date -u +%Y%m%dT%H%M%SZ)"
MODE="full"
if [[ "${DB_ONLY}" == "true" ]]; then
  MODE="db-only"
fi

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
  if [[ -d "${STORAGE_PATH}" ]]; then
    echo "[backup] Archiving storage directory: ${STORAGE_PATH}"
    tar -C "${STORAGE_PATH}" -czf "${WORK_DIR}/storage.tar.gz" .
    HAS_STORAGE=true
  else
    echo "[backup] WARN: STORAGE_DIR does not exist (${STORAGE_PATH}); skipping storage archive." >&2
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
release=${RELEASE_TARGET}
EOF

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

OFFSITE_BACKEND="${OFFSITE_TOOL:-none}"
if [[ "${OFFSITE_BACKEND}" != "none" && -n "${OFFSITE_REMOTE:-}" ]]; then
  case "${OFFSITE_BACKEND}" in
    rclone)
      require_cmd rclone
      echo "[backup] Uploading archive to offsite rclone remote: ${OFFSITE_REMOTE}"
      rclone copy "${ARCHIVE_PATH}" "${OFFSITE_REMOTE}"
      rclone copy "${ARCHIVE_PATH}.sha256" "${OFFSITE_REMOTE}"
      ;;
    aws)
      require_cmd aws
      echo "[backup] Uploading archive to offsite S3 target: ${OFFSITE_REMOTE}"
      aws_args=()
      if [[ -n "${AWS_ENDPOINT_URL:-}" ]]; then
        aws_args+=(--endpoint-url "${AWS_ENDPOINT_URL}")
      fi
      aws "${aws_args[@]}" s3 cp "${ARCHIVE_PATH}" "${OFFSITE_REMOTE%/}/${ARCHIVE_NAME}"
      aws "${aws_args[@]}" s3 cp "${ARCHIVE_PATH}.sha256" "${OFFSITE_REMOTE%/}/${ARCHIVE_NAME}.sha256"
      ;;
    *)
      echo "ERROR: unsupported OFFSITE_TOOL: ${OFFSITE_BACKEND} (expected none, rclone, or aws)" >&2
      exit 1
      ;;
  esac
fi

if [[ "${RETENTION_DAYS}" =~ ^[0-9]+$ && "${RETENTION_DAYS}" -gt 0 ]]; then
  find "${OUT_DIR}" -maxdepth 1 -type f \( -name 'inpartner-lms-*.tar.enc' -o -name 'inpartner-lms-*.tar.enc.sha256' \) \
    -mtime "+${RETENTION_DAYS}" -delete
fi

echo "BACKUP_FILE=${ARCHIVE_PATH}"
