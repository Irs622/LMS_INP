#!/usr/bin/env bash
set -euo pipefail

# INPARTNER LMS — Encrypted Backup Verification & Restore Script
# Usage:
#   restore.sh --archive <file.tar.enc> --passphrase-file <key> \
#     --database-url <dsn> --confirm-target <database_name> \
#     [--storage-dir <dir>] [--db-only] [--migrate-bin <path>] \
#     [--pre-restore-backup-dir <dir>] [--dry-run]
#
# Safety guards:
# - The parsed target host/port/database (never the password), storage dir
#   and archive are printed before anything destructive happens.
# - Confirmation must name the target database exactly:
#   --confirm-target <database_name>. The legacy bare --confirm is accepted
#   ONLY for scratch drill databases (*_drill_*) and *_test databases, so
#   restore-drill.sh / CI keep working unchanged.
# - The archive is fully verified (outer + inner checksums,
#   pg_restore --list, tar -tzf) and archive/storage consistency is checked
#   BEFORE the target database is touched.
# - An automatic pre-restore backup of the current target (pg_dump +
#   storage tar, with checksums) is taken before pg_restore; if that safety
#   backup fails, the restore is aborted. Its location is printed and is
#   named in every later error message.
# - --dry-run validates archive, target, confirmation and plan, and changes
#   nothing (decryption happens only into a temp staging dir).

umask 077

ARCHIVE=""
PASSPHRASE_FILE=""
TARGET_DB_URL=""
TARGET_STORAGE_DIR=""
MIGRATE_BIN=""
DB_ONLY=false
CONFIRMED=false
CONFIRM_TARGET=""
PRE_RESTORE_BACKUP_BASE=""
DRY_RUN=false

usage() {
  echo "Usage: $0 --archive <file.tar.enc> --passphrase-file <key> --database-url <dsn> --confirm-target <database_name> [--storage-dir <dir>] [--db-only] [--migrate-bin <path>] [--pre-restore-backup-dir <dir>] [--dry-run]"
  echo "       Legacy --confirm alone is accepted only for *_drill_* / *_test databases."
}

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
    --confirm-target)
      CONFIRM_TARGET="${2:-}"
      shift 2
      ;;
    --pre-restore-backup-dir)
      PRE_RESTORE_BACKUP_BASE="${2:-}"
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
    --dry-run)
      DRY_RUN=true
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "ERROR: unknown argument: $1" >&2
      usage >&2
      exit 1
      ;;
  esac
done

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

# --- Parse target DSN (postgres:// URL form) without leaking the password. ---
url_decode() {
  local s="$1" out="" i=0 ch hex
  while [[ ${i} -lt ${#s} ]]; do
    ch="${s:${i}:1}"
    if [[ "${ch}" == "%" && "${s:$((i + 1)):2}" =~ ^[0-9A-Fa-f]{2}$ ]]; then
      hex="${s:$((i + 1)):2}"
      # shellcheck disable=SC2059
      out+="$(printf "\\x${hex}")"
      i=$((i + 3))
    else
      out+="${ch}"
      i=$((i + 1))
    fi
  done
  printf '%s' "${out}"
}

parse_target() {
  local dsn="$1"
  local no_query="${dsn%%\?*}"
  if [[ "${no_query}" != *"://"* ]]; then
    echo "ERROR: --database-url must be a postgres:// URL so the target database can be confirmed exactly; keyword DSNs are refused." >&2
    exit 1
  fi
  local rest="${no_query#*://}"
  if [[ "${rest}" != */* ]]; then
    echo "ERROR: --database-url has no database name in its path: refusing to guess the target." >&2
    exit 1
  fi
  local authority="${rest%%/*}"
  local db_path="${rest#*/}"
  TARGET_DB_NAME="$(url_decode "${db_path}")"
  if [[ -z "${TARGET_DB_NAME}" || "${TARGET_DB_NAME}" == */* ]]; then
    echo "ERROR: could not parse a single database name from --database-url path." >&2
    exit 1
  fi
  local hostport="${authority##*@}"
  TARGET_DB_HOST="(local socket)"
  TARGET_DB_PORT="5432"
  if [[ -n "${hostport}" ]]; then
    if [[ "${hostport}" == \[*\]* ]]; then
      TARGET_DB_HOST="${hostport%%]*}]"
      local after_bracket="${hostport#*]}"
      if [[ "${after_bracket}" == :* ]]; then
        TARGET_DB_PORT="${after_bracket#:}"
      fi
    elif [[ "${hostport}" == *:* ]]; then
      TARGET_DB_HOST="${hostport%%:*}"
      TARGET_DB_PORT="${hostport##*:}"
    else
      TARGET_DB_HOST="${hostport}"
    fi
  fi
  TARGET_DB_HOST="$(url_decode "${TARGET_DB_HOST}")"
}

TARGET_DB_NAME=""
TARGET_DB_HOST=""
TARGET_DB_PORT=""
parse_target "${TARGET_DB_URL}"

if [[ -z "${PRE_RESTORE_BACKUP_BASE}" ]]; then
  PRE_RESTORE_BACKUP_BASE="$(dirname "${ARCHIVE}")/pre-restore"
fi

echo "[restore] Target summary (nothing has been changed yet):"
echo "[restore]   archive:        ${ARCHIVE}"
echo "[restore]   target host:    ${TARGET_DB_HOST}"
echo "[restore]   target port:    ${TARGET_DB_PORT}"
echo "[restore]   target database: ${TARGET_DB_NAME}"
echo "[restore]   storage dir:    ${TARGET_STORAGE_DIR:-<none>}"
echo "[restore]   db-only:        ${DB_ONLY}"
echo "[restore]   dry-run:        ${DRY_RUN}"
echo "[restore]   pre-restore backup base: ${PRE_RESTORE_BACKUP_BASE}"

# --- Confirmation: exact target name, except scratch drill/test DBs. ---
is_scratch_db=false
case "${TARGET_DB_NAME}" in
  *_drill_*|*_test) is_scratch_db=true ;;
esac

if [[ -n "${CONFIRM_TARGET}" ]]; then
  if [[ "${CONFIRM_TARGET}" != "${TARGET_DB_NAME}" ]]; then
    echo "ERROR: --confirm-target '${CONFIRM_TARGET}' does not match target database '${TARGET_DB_NAME}'. Refusing to restore." >&2
    exit 1
  fi
elif [[ "${CONFIRMED}" == "true" && "${is_scratch_db}" == "true" ]]; then
  echo "[restore] Legacy --confirm accepted for scratch/test database '${TARGET_DB_NAME}'."
elif [[ "${CONFIRMED}" == "true" ]]; then
  echo "ERROR: bare --confirm is not enough for database '${TARGET_DB_NAME}'." >&2
  echo "       Re-run with --confirm-target ${TARGET_DB_NAME} after verifying host ${TARGET_DB_HOST}:${TARGET_DB_PORT} above." >&2
  echo "       (Bare --confirm is accepted only for *_drill_* / *_test scratch databases.)" >&2
  exit 1
else
  echo "ERROR: destructive restore requires --confirm-target ${TARGET_DB_NAME}" >&2
  echo "       (or bare --confirm for *_drill_* / *_test scratch databases only)." >&2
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

require_cmd openssl
require_cmd tar
require_cmd pg_restore
require_cmd pg_dump
require_cmd psql

# --- Verify the archive completely BEFORE touching the target. ---
if [[ -f "${ARCHIVE}.sha256" ]]; then
  echo "[restore] Verifying outer archive checksum..."
  verify_checksum_file "$(dirname "${ARCHIVE}")" "$(basename "${ARCHIVE}.sha256")"
else
  echo "[restore] WARN: no outer checksum file ${ARCHIVE}.sha256; relying on inner SHA256SUMS only." >&2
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

echo "[restore] Validating db.dump with pg_restore --list..."
if ! pg_restore --list "${WORK_DIR}/db.dump" >/dev/null; then
  echo "ERROR: pg_restore --list failed: db.dump in archive is not a valid custom-format dump. Target untouched." >&2
  exit 1
fi

ARCHIVE_HAS_STORAGE=false
if [[ -f "${WORK_DIR}/storage.tar.gz" ]]; then
  ARCHIVE_HAS_STORAGE=true
  echo "[restore] Validating storage.tar.gz with tar -tzf..."
  if ! tar -tzf "${WORK_DIR}/storage.tar.gz" >/dev/null; then
    echo "ERROR: storage.tar.gz in archive is not a valid gzip tar. Target untouched." >&2
    exit 1
  fi
fi

if [[ "${DB_ONLY}" != "true" ]]; then
  if [[ "${ARCHIVE_HAS_STORAGE}" == "true" && -z "${TARGET_STORAGE_DIR}" ]]; then
    echo "ERROR: archive contains storage files but no --storage-dir was given." >&2
    echo "       Pass --storage-dir <dir> to restore them, or --db-only to deliberately skip storage. Target untouched." >&2
    exit 1
  fi
  if [[ "${ARCHIVE_HAS_STORAGE}" != "true" && -n "${TARGET_STORAGE_DIR}" ]]; then
    echo "ERROR: --storage-dir was given but the archive contains no storage files." >&2
    echo "       Refusing to wipe/replace ${TARGET_STORAGE_DIR} from an archive without storage; pass --db-only if this is intended. Target untouched." >&2
    exit 1
  fi
fi

echo "[restore] Plan:"
echo "[restore]   1. Automatic pre-restore backup of '${TARGET_DB_NAME}' (+ storage if present) under ${PRE_RESTORE_BACKUP_BASE}/"
echo "[restore]   2. pg_restore --clean into ${TARGET_DB_HOST}:${TARGET_DB_PORT}/${TARGET_DB_NAME}"
if [[ "${DB_ONLY}" == "true" ]]; then
  echo "[restore]   3. Storage: skipped (--db-only)"
elif [[ "${ARCHIVE_HAS_STORAGE}" == "true" ]]; then
  echo "[restore]   3. Replace storage dir ${TARGET_STORAGE_DIR} from archive (old dir moved aside)"
else
  echo "[restore]   3. Storage: archive has none, nothing to restore"
fi
echo "[restore]   4. Sanity check roles count (+ migrate status if --migrate-bin given)"

if [[ "${DRY_RUN}" == "true" ]]; then
  echo "[restore] DRY-RUN OK: archive, target, confirmation and plan validated; nothing was changed."
  exit 0
fi

# --- Automatic pre-restore safety backup. Failure aborts the restore. ---
TS="$(date -u +%Y%m%dT%H%M%SZ)"
PRE_RESTORE_DIR="${PRE_RESTORE_BACKUP_BASE%/}/${TARGET_DB_NAME}-${TS}-$$"
echo "[restore] Taking automatic pre-restore backup into ${PRE_RESTORE_DIR} ..."
if ! mkdir -p "${PRE_RESTORE_DIR}"; then
  echo "ERROR: cannot create pre-restore backup dir ${PRE_RESTORE_DIR}; restore ABORTED, target untouched." >&2
  exit 1
fi
chmod 700 "${PRE_RESTORE_DIR}" || true

pre_restore_fail() {
  echo "ERROR: pre-restore safety backup FAILED ($1); restore ABORTED before pg_restore. Target database '${TARGET_DB_NAME}' was not restored over." >&2
  echo "       Partial safety backup (if any) is in: ${PRE_RESTORE_DIR}" >&2
  echo "       The target database must exist (empty is fine) so it can be dumped first; fix the cause and re-run." >&2
  exit 1
}

if ! pg_dump \
    --format=custom \
    --compress=6 \
    --no-owner \
    --no-privileges \
    --file="${PRE_RESTORE_DIR}/db.dump" \
    "${TARGET_DB_URL}"; then
  pre_restore_fail "pg_dump of target database"
fi

PRE_HAS_STORAGE=false
if [[ -n "${TARGET_STORAGE_DIR}" && -d "${TARGET_STORAGE_DIR}" ]]; then
  if ! tar -C "${TARGET_STORAGE_DIR}" -czf "${PRE_RESTORE_DIR}/storage.tar.gz" .; then
    pre_restore_fail "tar of target storage dir"
  fi
  PRE_HAS_STORAGE=true
elif [[ -n "${TARGET_STORAGE_DIR}" ]]; then
  echo "[restore] Target storage dir ${TARGET_STORAGE_DIR} does not exist yet; no storage to safety-backup."
fi

cat > "${PRE_RESTORE_DIR}/metadata.txt" <<EOF
timestamp_utc=${TS}
target_host=${TARGET_DB_HOST}
target_port=${TARGET_DB_PORT}
target_database=${TARGET_DB_NAME}
target_storage_dir=${TARGET_STORAGE_DIR}
has_storage=${PRE_HAS_STORAGE}
source_archive=${ARCHIVE}
EOF

if ! (
  cd "${PRE_RESTORE_DIR}"
  if [[ "${PRE_HAS_STORAGE}" == "true" ]]; then
    hash_files db.dump storage.tar.gz metadata.txt > SHA256SUMS
  else
    hash_files db.dump metadata.txt > SHA256SUMS
  fi
); then
  pre_restore_fail "checksum of safety backup"
fi
chmod 600 "${PRE_RESTORE_DIR}/db.dump" "${PRE_RESTORE_DIR}/metadata.txt" "${PRE_RESTORE_DIR}/SHA256SUMS" || true
if [[ "${PRE_HAS_STORAGE}" == "true" ]]; then
  chmod 600 "${PRE_RESTORE_DIR}/storage.tar.gz" || true
fi

echo "[restore] Pre-restore safety backup ready: ${PRE_RESTORE_DIR}"
echo "PRE_RESTORE_BACKUP_DIR=${PRE_RESTORE_DIR}"

fail_after_backup() {
  echo "ERROR: $1" >&2
  echo "       Pre-restore safety backup is preserved at: ${PRE_RESTORE_DIR}" >&2
  echo "       To undo: pg_restore --clean --if-exists --no-owner --no-privileges --dbname=<target-dsn> ${PRE_RESTORE_DIR}/db.dump" >&2
  if [[ "${PRE_HAS_STORAGE}" == "true" ]]; then
    echo "       and extract ${PRE_RESTORE_DIR}/storage.tar.gz back into the storage dir." >&2
  fi
  exit 1
}

echo "[restore] Restoring PostgreSQL database..."
if ! pg_restore \
    --clean \
    --if-exists \
    --no-owner \
    --no-privileges \
    --exit-on-error \
    --dbname="${TARGET_DB_URL}" \
    "${WORK_DIR}/db.dump"; then
  fail_after_backup "pg_restore into '${TARGET_DB_NAME}' failed."
fi

if [[ "${DB_ONLY}" != "true" && -n "${TARGET_STORAGE_DIR}" && -f "${WORK_DIR}/storage.tar.gz" ]]; then
  echo "[restore] Restoring storage files to ${TARGET_STORAGE_DIR}..."
  if [[ -d "${TARGET_STORAGE_DIR}" ]]; then
    if ! mv "${TARGET_STORAGE_DIR}" "${TARGET_STORAGE_DIR}.pre-restore.${TS}"; then
      fail_after_backup "could not move existing storage dir ${TARGET_STORAGE_DIR} aside."
    fi
    echo "[restore] Previous storage dir kept at ${TARGET_STORAGE_DIR}.pre-restore.${TS}"
  fi
  if ! mkdir -p "${TARGET_STORAGE_DIR}"; then
    fail_after_backup "could not create storage dir ${TARGET_STORAGE_DIR}."
  fi
  chmod 750 "${TARGET_STORAGE_DIR}" || true
  if ! tar -C "${TARGET_STORAGE_DIR}" -xzf "${WORK_DIR}/storage.tar.gz"; then
    fail_after_backup "extracting storage.tar.gz into ${TARGET_STORAGE_DIR} failed."
  fi
fi

echo "[restore] Verifying restored database schema..."
if ! role_count="$(psql "${TARGET_DB_URL}" -v ON_ERROR_STOP=1 -tAc "SELECT COUNT(*) FROM roles;" | tr -d '[:space:]')"; then
  fail_after_backup "sanity check query (roles count) failed."
fi
if [[ -z "${role_count}" || ! "${role_count}" =~ ^[0-9]+$ || "${role_count}" -lt 1 ]]; then
  fail_after_backup "restored database failed sanity check (roles count=${role_count})."
fi

if [[ -n "${MIGRATE_BIN}" ]]; then
  echo "[restore] Checking Goose migration status..."
  if ! DATABASE_URL="${TARGET_DB_URL}" "${MIGRATE_BIN}" status; then
    fail_after_backup "migrate status check failed."
  fi
fi

echo "[restore] Restore completed successfully (roles=${role_count})."
echo "[restore] Pre-restore safety backup kept at: ${PRE_RESTORE_DIR} (delete manually after verification)."
