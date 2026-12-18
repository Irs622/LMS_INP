#!/usr/bin/env bash
set -euo pipefail

# INPARTNER LMS — Encrypted Backup Verification & Restore Script
# Usage:
#   restore.sh --archive <file.tar.enc> --passphrase-file <key> --database-url <dsn> --confirm [--storage-dir <dir>] [--db-only] [--migrate-bin <path>]

umask 077

ARCHIVE=""
PASSPHRASE_FILE=""
TARGET_DB_URL=""
TARGET_STORAGE_DIR=""
MIGRATE_BIN=""
DB_ONLY=false
CONFIRMED=false

while [[ $# -gt 0 ]]; do
  case "$1" in
    --archive)
      ARCHIVE="${2:-}"
      shift 2
      ;;
    --passphrase-file)
      PASSPHRASE_FILE="${2:-}"
      shift 2
      ;;
    --database-url)
      TARGET_DB_URL="${2:-}"
      shift 2
      ;;
    --storage-dir)
      TARGET_STORAGE_DIR="${2:-}"
      shift 2
      ;;
    --migrate-bin)
      MIGRATE_BIN="${2:-}"
      shift 2
      ;;
    --db-only)
      DB_ONLY=true
      shift
      ;;
    --confirm)
      CONFIRMED=true
      shift
      ;;
    -h|--help)
      echo "Usage: $0 --archive <file.tar.enc> --passphrase-file <key> --database-url <dsn> --confirm [--storage-dir <dir>] [--db-only] [--migrate-bin <path>]"
      exit 0
      ;;
    *)
      echo "ERROR: unknown argument: $1" >&2
      exit 1
      ;;
  esac
done

if [[ "${CONFIRMED}" != "true" ]]; then
  echo "ERROR: destructive restore requires --confirm flag" >&2
  exit 1
fi
if [[ -z "${ARCHIVE}" || ! -r "${ARCHIVE}" ]]; then
  echo "ERROR: --archive file is missing or unreadable: ${ARCHIVE}" >&2
  exit 1
fi
if [[ -z "${PASSPHRASE_FILE}" || ! -r "${PASSPHRASE_FILE}" ]]; then
  echo "ERROR: --passphrase-file is missing or unreadable" >&2
  exit 1
fi
if [[ -z "${TARGET_DB_URL}" ]]; then
  echo "ERROR: --database-url is required" >&2
  exit 1
fi

require_cmd() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "ERROR: required command not found: $1" >&2
    exit 1
  fi
}

verify_checksum_file() {
  local dir="$1"
  local file="$2"
  if command -v sha256sum >/dev/null 2>&1; then
    (cd "${dir}" && sha256sum -c "${file}")
  elif command -v shasum >/dev/null 2>&1; then
    (cd "${dir}" && shasum -a 256 -c "${file}")
  else
    echo "ERROR: neither sha256sum nor shasum is installed" >&2
    exit 1
  fi
}

require_cmd openssl
require_cmd tar
require_cmd pg_restore
require_cmd psql

if [[ -f "${ARCHIVE}.sha256" ]]; then
  echo "[restore] Verifying outer archive checksum..."
  verify_checksum_file "$(dirname "${ARCHIVE}")" "$(basename "${ARCHIVE}.sha256")"
fi

WORK_DIR="$(mktemp -d)"
cleanup() {
  rm -rf "${WORK_DIR}"
}
trap cleanup EXIT

echo "[restore] Decrypting and extracting backup into staging directory..."
openssl enc -d -aes-256-cbc -pbkdf2 -iter 200000 -salt \
  -pass "file:${PASSPHRASE_FILE}" \
  -in "${ARCHIVE}" | tar -C "${WORK_DIR}" -xf -

if [[ ! -f "${WORK_DIR}/SHA256SUMS" ]]; then
  echo "ERROR: backup archive missing SHA256SUMS manifest" >&2
  exit 1
fi

echo "[restore] Verifying inner artifact checksums..."
verify_checksum_file "${WORK_DIR}" "SHA256SUMS"

if [[ ! -f "${WORK_DIR}/db.dump" ]]; then
  echo "ERROR: backup archive missing db.dump" >&2
  exit 1
fi

echo "[restore] Restoring PostgreSQL database..."
pg_restore \
  --clean \
  --if-exists \
  --no-owner \
  --no-privileges \
  --exit-on-error \
  --dbname="${TARGET_DB_URL}" \
  "${WORK_DIR}/db.dump"

if [[ "${DB_ONLY}" != "true" && -n "${TARGET_STORAGE_DIR}" && -f "${WORK_DIR}/storage.tar.gz" ]]; then
  echo "[restore] Restoring storage files to ${TARGET_STORAGE_DIR}..."
  ts="$(date -u +%Y%m%dT%H%M%SZ)"
  if [[ -d "${TARGET_STORAGE_DIR}" ]]; then
    mv "${TARGET_STORAGE_DIR}" "${TARGET_STORAGE_DIR}.pre-restore.${ts}"
  fi
  mkdir -p "${TARGET_STORAGE_DIR}"
  chmod 750 "${TARGET_STORAGE_DIR}" || true
  tar -C "${TARGET_STORAGE_DIR}" -xzf "${WORK_DIR}/storage.tar.gz"
fi

echo "[restore] Verifying restored database schema..."
role_count="$(psql "${TARGET_DB_URL}" -v ON_ERROR_STOP=1 -tAc "SELECT COUNT(*) FROM roles;" | tr -d '[:space:]')"
if [[ -z "${role_count}" || "${role_count}" -lt 1 ]]; then
  echo "ERROR: restored database failed sanity check (roles count=${role_count})" >&2
  exit 1
fi

if [[ -n "${MIGRATE_BIN}" ]]; then
  echo "[restore] Checking Goose migration status..."
  DATABASE_URL="${TARGET_DB_URL}" "${MIGRATE_BIN}" status
fi

echo "[restore] Restore completed successfully (roles=${role_count})."
