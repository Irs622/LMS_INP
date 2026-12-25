#!/usr/bin/env bash
set -euo pipefail

# INPARTNER LMS — Encrypted Backup Verification & Restore Script
# Usage:
#   restore.sh --archive <file.tar.enc> --passphrase-file <key> \
#     --database-url <dsn> \
#     --confirm-target <host:port/dbname> [--confirm-storage <abs path>] \
#     [--storage-dir <dir>] [--db-only] [--migrate-bin <path>] \
#     [--service-name <unit>] [--pre-restore-backup-dir <dir>] [--dry-run]
#
# Safety guards:
# - Confirmation binds the ACTUAL target: host, port, database AND (when
#   storage is restored) the absolute storage path. Query parameters that
#   could retarget the DSN are refused, never silently dropped. The legacy
#   bare --confirm is accepted ONLY for scratch *_drill_* / *_test DBs.
# - The application service must be stopped before a non-scratch restore:
#   the script stops it (when permitted) and verifies it is inactive;
#   if it is still active, the restore aborts before touching anything.
# - The archive is fully verified BEFORE the target is touched: mandatory
#   outer .sha256 sidecar, AEAD authentication (legacy CBC archives warn
#   loudly), inner SHA256SUMS covering every file, metadata consistency,
#   pg_restore --list, and safe tar extraction (allowlist, no links, no
#   path escape) via the release `ops` binary.
# - Storage is extracted to a staging directory next to the target and its
#   manifest hash is checked against the archive metadata before the DB is
#   touched; the swap is two renames on the same filesystem after the DB
#   restore succeeds, so DB/storage never end up half-swapped by a tar error.
# - pg_restore runs --single-transaction --exit-on-error: a failed restore
#   rolls the database back instead of leaving it half-restored.
# - An automatic ENCRYPTED pre-restore backup of the current target
#   (same AEAD format + sidecar) is taken first; if it fails, restore aborts.
# - Secrets never in argv: PG* env for pg tools, passphrase via file.
# - --dry-run validates archive, target, confirmation and plan; changes nothing.

umask 077

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
if [[ ! -r "${SCRIPT_DIR}/env-lib.sh" ]]; then
  echo "ERROR: env-lib.sh not found next to restore.sh (${SCRIPT_DIR})" >&2
  exit 1
fi
# shellcheck disable=SC1091
source "${SCRIPT_DIR}/env-lib.sh"

ARCHIVE=""
PASSPHRASE_FILE=""
TARGET_DB_URL=""
TARGET_STORAGE_DIR=""
MIGRATE_BIN=""
DB_ONLY=false
CONFIRMED=false
CONFIRM_TARGET=""
CONFIRM_STORAGE=""
PRE_RESTORE_BACKUP_BASE=""
DRY_RUN=false
SERVICE_NAME="${INPARTNER_SERVICE_NAME:-inpartner-lms.service}"
APP_ROOT="${INPARTNER_APP_ROOT:-/opt/inpartner-lms}"
RESTORE_ENV_FILE=""
MIGRATE_ENV_FILE="${INPARTNER_MIGRATE_ENV:-}"
ALLOW_NO_SYSTEMD=false

usage() {
  echo "Usage: $0 --archive <file.tar.enc> --passphrase-file <key> --env-file /etc/inpartner-lms/env [--migrate-env-file /etc/inpartner-lms/migrate.env] --confirm-target <host:port/dbname> [--confirm-storage <abs path>] [--storage-dir <dir>] [--db-only] [--migrate-bin <path>] [--service-name <unit>] [--pre-restore-backup-dir <dir>] [--dry-run]"
  echo "       DSN source, safest first: --migrate-env-file (inpartner_migrate), --env-file (DATABASE_URL/STORAGE_DIR), INPARTNER_RESTORE_DATABASE_URL env, --database-url (WARN: visible in ps/history)."
  echo "       Legacy --confirm alone is accepted only for *_drill_* / *_test databases."
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --archive) ARCHIVE="${2:-}"; shift 2 ;;
    --passphrase-file) PASSPHRASE_FILE="${2:-}"; shift 2 ;;
    --database-url)
      TARGET_DB_URL="${2:-}"; shift 2
      echo "WARN: --database-url puts the database password in process argv and shell history. Prefer --env-file /etc/inpartner-lms/env." >&2
      ;;
    --storage-dir) TARGET_STORAGE_DIR="${2:-}"; shift 2 ;;
    --migrate-bin) MIGRATE_BIN="${2:-}"; shift 2 ;;
    --confirm-target) CONFIRM_TARGET="${2:-}"; shift 2 ;;
    --confirm-storage) CONFIRM_STORAGE="${2:-}"; shift 2 ;;
    --pre-restore-backup-dir) PRE_RESTORE_BACKUP_BASE="${2:-}"; shift 2 ;;
    --service-name) SERVICE_NAME="${2:-}"; shift 2 ;;
    --env-file) RESTORE_ENV_FILE="${2:-}"; shift 2 ;;
    --migrate-env-file) MIGRATE_ENV_FILE="${2:-}"; shift 2 ;;
    --allow-no-systemd) ALLOW_NO_SYSTEMD=true; shift ;;
    --db-only) DB_ONLY=true; shift ;;
    --confirm) CONFIRMED=true; shift ;;
    --dry-run) DRY_RUN=true; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "ERROR: unknown argument: $1" >&2; usage >&2; exit 1 ;;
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
if [[ -n "${MIGRATE_ENV_FILE}" ]]; then
  if [[ ! -r "${MIGRATE_ENV_FILE}" ]]; then
    echo "ERROR: --migrate-env-file not readable: ${MIGRATE_ENV_FILE}" >&2
    exit 1
  fi
  TARGET_DB_URL="$(ops_env_file_get "${MIGRATE_ENV_FILE}" DATABASE_URL)"
  if [[ -z "${TARGET_DB_URL}" ]]; then
    echo "ERROR: DATABASE_URL missing in --migrate-env-file: ${MIGRATE_ENV_FILE}" >&2
    exit 1
  fi
  if [[ -n "${RESTORE_ENV_FILE}" ]]; then
    if [[ ! -r "${RESTORE_ENV_FILE}" ]]; then
      echo "ERROR: --env-file not readable: ${RESTORE_ENV_FILE}" >&2
      exit 1
    fi
    if [[ -z "${TARGET_STORAGE_DIR}" ]]; then
      TARGET_STORAGE_DIR="$(ops_env_file_get "${RESTORE_ENV_FILE}" STORAGE_DIR)"
    fi
  fi
elif [[ -n "${RESTORE_ENV_FILE}" ]]; then
  if [[ ! -r "${RESTORE_ENV_FILE}" ]]; then
    echo "ERROR: --env-file not readable: ${RESTORE_ENV_FILE}" >&2
    exit 1
  fi
  load_env_file "${RESTORE_ENV_FILE}" DATABASE_URL STORAGE_DIR
  TARGET_DB_URL="${DATABASE_URL:-}"
  unset DATABASE_URL
  if [[ -z "${TARGET_STORAGE_DIR}" && -n "${STORAGE_DIR:-}" ]]; then
    TARGET_STORAGE_DIR="${STORAGE_DIR}"
  fi
  unset STORAGE_DIR
elif [[ -z "${TARGET_DB_URL}" && -n "${INPARTNER_RESTORE_DATABASE_URL:-}" ]]; then
  TARGET_DB_URL="${INPARTNER_RESTORE_DATABASE_URL}"
fi
unset INPARTNER_RESTORE_DATABASE_URL
if [[ -z "${TARGET_DB_URL}" ]]; then
  echo "ERROR: database target required: pass --env-file <app env> (preferred), set INPARTNER_RESTORE_DATABASE_URL, or --database-url <dsn>" >&2
  exit 1
fi

# Parse + bind the actual target (credentials to PG* env, never argv).
ops_parse_database_url "${TARGET_DB_URL}" || exit 1
# Kept only in this process's memory to hand to the migrate binary via its
# environment (never argv); pg tools use the PG* variables instead.
RESTORE_DSN="${TARGET_DB_URL}"
unset TARGET_DB_URL
TARGET_ID="$(ops_target_id)"

# Canonicalize storage target for confirmation binding.
STORAGE_ABS=""
if [[ -n "${TARGET_STORAGE_DIR}" ]]; then
  case "${TARGET_STORAGE_DIR}" in
    /*) STORAGE_ABS="${TARGET_STORAGE_DIR%/}" ;;
    *) STORAGE_ABS="$(pwd)/${TARGET_STORAGE_DIR%/}" ;;
  esac
fi

if [[ -z "${PRE_RESTORE_BACKUP_BASE}" ]]; then
  PRE_RESTORE_BACKUP_BASE="$(dirname "${ARCHIVE}")/pre-restore"
fi

echo "[restore] Target summary (nothing has been changed yet):"
echo "[restore]   archive:         ${ARCHIVE}"
echo "[restore]   target:          ${TARGET_ID}"
echo "[restore]   target user:     ${OPS_DB_USER:-<default>}"
echo "[restore]   storage dir:     ${STORAGE_ABS:-<none>}"
echo "[restore]   service:         ${SERVICE_NAME}"
echo "[restore]   db-only:         ${DB_ONLY}"
echo "[restore]   dry-run:         ${DRY_RUN}"
echo "[restore]   pre-restore backup base: ${PRE_RESTORE_BACKUP_BASE}"

is_scratch_db=false
case "${OPS_DB_NAME}" in
  *_drill_*|*_test) is_scratch_db=true ;;
esac

if [[ -n "${CONFIRM_TARGET}" ]]; then
  if [[ "${CONFIRM_TARGET}" != "${TARGET_ID}" && "${CONFIRM_TARGET}" != "${OPS_DB_NAME}" ]]; then
    echo "ERROR: --confirm-target '${CONFIRM_TARGET}' does not match target '${TARGET_ID}'. Refusing to restore." >&2
    exit 1
  fi
  if [[ "${CONFIRM_TARGET}" == "${OPS_DB_NAME}" && "${is_scratch_db}" != "true" ]]; then
    echo "ERROR: --confirm-target must bind host and port for non-scratch databases." >&2
    echo "       Re-run with --confirm-target ${TARGET_ID} after verifying the summary above." >&2
    exit 1
  fi
elif [[ "${CONFIRMED}" == "true" && "${is_scratch_db}" == "true" ]]; then
  echo "[restore] Legacy --confirm accepted for scratch/test database '${OPS_DB_NAME}'."
elif [[ "${CONFIRMED}" == "true" ]]; then
  echo "ERROR: bare --confirm is not enough for target '${TARGET_ID}'." >&2
  echo "       Re-run with --confirm-target ${TARGET_ID} --confirm-storage ${STORAGE_ABS:-<storage-dir>} after verifying the summary above." >&2
  exit 1
else
  echo "ERROR: destructive restore requires --confirm-target ${TARGET_ID}" >&2
  echo "       (or bare --confirm for *_drill_* / *_test scratch databases only)." >&2
  exit 1
fi

# Storage confirmation binds the absolute path whenever storage will be
# replaced on a non-scratch target.
if [[ "${DB_ONLY}" != "true" && -n "${STORAGE_ABS}" && "${is_scratch_db}" != "true" ]]; then
  if [[ "${CONFIRM_STORAGE}" != "${STORAGE_ABS}" ]]; then
    echo "ERROR: storage restore requires --confirm-storage ${STORAGE_ABS} (exact absolute path that will be replaced)." >&2
    exit 1
  fi
fi

if [[ -n "${STORAGE_ABS}" && -L "${STORAGE_ABS}" ]]; then
  echo "ERROR: storage target ${STORAGE_ABS} is a symlink to $(readlink "${STORAGE_ABS}"); refusing to swap through a link. Pass the real directory." >&2
  exit 1
fi
# A scratch-DB restore must not silently replace production storage.
if [[ "${is_scratch_db}" == "true" && "${DB_ONLY}" != "true" && -n "${STORAGE_ABS}" ]]; then
  case "${STORAGE_ABS}" in
    /var/lib/inpartner-lms|/var/lib/inpartner-lms/*)
      if [[ "${CONFIRM_STORAGE}" != "${STORAGE_ABS}" ]]; then
        echo "ERROR: scratch restore into production-like storage ${STORAGE_ABS} requires --confirm-storage ${STORAGE_ABS}." >&2
        exit 1
      fi
      ;;
  esac
fi

require_cmd() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "ERROR: required command not found: $1" >&2
    exit 1
  fi
}
require_cmd tar
require_cmd pg_restore
require_cmd pg_dump
require_cmd psql
require_cmd flock
OPS_BIN="$(ops_require_binary ops "${SCRIPT_DIR}")" || exit 1

# --- Verify the archive completely BEFORE touching the target. ---
echo "[restore] Verifying mandatory outer archive checksum..."
ops_verify_sidecar "${ARCHIVE}" || exit 1

WORK_DIR="$(mktemp -d)"
STAGING_STORAGE=""
cleanup() {
  rm -rf "${WORK_DIR}"
  if [[ -n "${STAGING_STORAGE}" && -d "${STAGING_STORAGE}" ]]; then
    rm -rf "${STAGING_STORAGE}"
  fi
}
trap cleanup EXIT

echo "[restore] Decrypting (AEAD) and safely extracting backup into staging..."
extract_out="$("${OPS_BIN}" extract-archive \
  --passphrase-file "${PASSPHRASE_FILE}" \
  --in "${ARCHIVE}" --dest "${WORK_DIR}/archive")"
printf '%s\n' "${extract_out}" | sed 's/^/[restore]   /'
ARCHIVE_DIR="${WORK_DIR}/archive"
meta_get() { printf '%s\n' "${extract_out}" | sed -n "s/^METADATA_$1=//p" | tail -n 1; }
META_MODE="$(meta_get MODE)"
META_HAS_STORAGE="$(meta_get HAS_STORAGE)"
META_MANIFEST="$(meta_get STORAGE_MANIFEST_SHA256)"
META_SCHEMA="$(meta_get SCHEMA_VERSION)"

if [[ ! -f "${ARCHIVE_DIR}/db.dump" ]]; then
  echo "ERROR: backup archive missing db.dump" >&2
  exit 1
fi
echo "[restore] Validating db.dump with pg_restore --list..."
if ! pg_restore --list "${ARCHIVE_DIR}/db.dump" >/dev/null; then
  echo "ERROR: pg_restore --list failed: db.dump in archive is not a valid custom-format dump. Target untouched." >&2
  exit 1
fi

ARCHIVE_HAS_STORAGE=false
[[ -f "${ARCHIVE_DIR}/storage.tar.gz" ]] && ARCHIVE_HAS_STORAGE=true
if [[ -n "${META_HAS_STORAGE}" && "${META_HAS_STORAGE}" != "${ARCHIVE_HAS_STORAGE}" ]]; then
  echo "ERROR: archive metadata has_storage=${META_HAS_STORAGE} contradicts archive contents (storage.tar.gz present=${ARCHIVE_HAS_STORAGE}). Target untouched." >&2
  exit 1
fi
if [[ "${META_MODE}" == "full" && "${ARCHIVE_HAS_STORAGE}" != "true" ]]; then
  echo "ERROR: archive metadata says mode=full but no storage.tar.gz is present. Target untouched." >&2
  exit 1
fi

if [[ "${DB_ONLY}" != "true" ]]; then
  if [[ "${ARCHIVE_HAS_STORAGE}" == "true" && -z "${STORAGE_ABS}" ]]; then
    echo "ERROR: archive contains storage files but no --storage-dir was given." >&2
    echo "       Pass --storage-dir <dir> --confirm-storage <dir>, or --db-only to deliberately skip storage. Target untouched." >&2
    exit 1
  fi
  if [[ "${ARCHIVE_HAS_STORAGE}" != "true" && -n "${STORAGE_ABS}" ]]; then
    echo "ERROR: --storage-dir was given but the archive contains no storage files." >&2
    echo "       Refusing to wipe/replace ${STORAGE_ABS} from an archive without storage; pass --db-only if this is intended. Target untouched." >&2
    exit 1
  fi
fi

# Extract storage to staging (same filesystem as target) and verify its
# manifest BEFORE the database is touched.
if [[ "${DB_ONLY}" != "true" && "${ARCHIVE_HAS_STORAGE}" == "true" ]]; then
  storage_parent="$(dirname "${STORAGE_ABS}")"
  if [[ ! -d "${storage_parent}" || ! -w "${storage_parent}" ]]; then
    echo "ERROR: storage parent ${storage_parent} is not a writable directory; cannot stage the swap. Target untouched." >&2
    exit 1
  fi
  STAGING_STORAGE="$(mktemp -d "${STORAGE_ABS}.restore-staging.XXXXXX")"
  chmod 750 "${STAGING_STORAGE}" || true
  echo "[restore] Extracting storage to staging ${STAGING_STORAGE} (safe extraction, no links)..."
  "${OPS_BIN}" extract-storage --in "${ARCHIVE_DIR}/storage.tar.gz" --dest "${STAGING_STORAGE}"
  if [[ -n "${META_MANIFEST}" && "${META_MANIFEST}" != "none" ]]; then
    staging_manifest="$("${OPS_BIN}" manifest --dir "${STAGING_STORAGE}" | sed -n 's/^MANIFEST_SHA256=//p')"
    if [[ "${staging_manifest}" != "${META_MANIFEST}" ]]; then
      echo "ERROR: staged storage manifest ${staging_manifest} != archive metadata ${META_MANIFEST}. Target untouched." >&2
      exit 1
    fi
    echo "[restore] Staged storage manifest verified."
  fi
fi

echo "[restore] Plan:"
echo "[restore]   1. Stop ${SERVICE_NAME} and verify inactive (non-scratch targets)"
echo "[restore]   2. Encrypted pre-restore backup of '${TARGET_ID}' under ${PRE_RESTORE_BACKUP_BASE}/"
echo "[restore]   3. pg_restore --single-transaction --clean into ${TARGET_ID}"
if [[ "${DB_ONLY}" == "true" ]]; then
  echo "[restore]   4. Storage: skipped (--db-only)"
elif [[ "${ARCHIVE_HAS_STORAGE}" == "true" ]]; then
  echo "[restore]   4. Swap staged storage into ${STORAGE_ABS} (old dir moved aside)"
else
  echo "[restore]   4. Storage: archive has none, nothing to restore"
fi
echo "[restore]   5. Sanity check roles count (+ migrate status if --migrate-bin given)"
echo "[restore]   Archive schema_version=${META_SCHEMA:-unknown} mode=${META_MODE:-unknown}"

# Binary<->schema compatibility preflight: an archive newer than the
# installed binary can never be served by it; an older archive must be
# migrated up after restore before the app starts.
EXPECTED_SCHEMA=""
if [[ -n "${MIGRATE_BIN}" ]]; then
  if [[ ! -x "${MIGRATE_BIN}" ]]; then
    echo "ERROR: --migrate-bin not executable: ${MIGRATE_BIN}. Target untouched." >&2
    exit 1
  fi
  EXPECTED_SCHEMA="$(ops_expected_schema "${MIGRATE_BIN}")"
  if [[ -n "${EXPECTED_SCHEMA}" && "${META_SCHEMA:-}" =~ ^[0-9]+$ ]]; then
    if [[ "${META_SCHEMA}" -gt "${EXPECTED_SCHEMA}" ]]; then
      echo "ERROR: archive schema_version=${META_SCHEMA} is NEWER than this binary expects (${EXPECTED_SCHEMA}). Deploy a newer release first; restoring now would leave an unservable database. Target untouched." >&2
      exit 1
    fi
    if [[ "${META_SCHEMA}" -lt "${EXPECTED_SCHEMA}" ]]; then
      echo "[restore] Archive schema ${META_SCHEMA} < binary expected ${EXPECTED_SCHEMA}: migrate up will run after restore, before the app may start."
    fi
  fi
elif [[ "${is_scratch_db}" != "true" ]]; then
  echo "[restore] WARN: no --migrate-bin given: schema compatibility with the installed binary is NOT verified. /healthz will report degraded until schema and binary match." >&2
fi

if [[ "${DRY_RUN}" == "true" ]]; then
  echo "[restore] DRY-RUN OK: archive, target, confirmation and plan validated; nothing was changed."
  exit 0
fi

# Serialize with deploy/rollback/backup.
if [[ -d "${APP_ROOT}" ]]; then
  ops_acquire_lock "${APP_ROOT}/.ops.lock" "${INPARTNER_OPS_LOCK_WAIT:-30}" || exit 1
fi

# --- Force the application to stop (non-scratch targets). ---
SERVICE_WAS_ACTIVE=false
if [[ "${is_scratch_db}" != "true" && "${ALLOW_NO_SYSTEMD}" != "true" ]]; then
  # Fail closed: without systemd we cannot prove the app is stopped, and
  # restoring under a live app corrupts the pairing of DB and storage.
  if ! command -v systemctl >/dev/null 2>&1; then
    echo "ERROR: systemctl not available; cannot prove ${SERVICE_NAME} is stopped. Restore ABORTED. Pass --allow-no-systemd only if the app is provably stopped by other means." >&2
    exit 1
  fi
  load_state="$(systemctl show "${SERVICE_NAME}" -p LoadState --value 2>/dev/null || echo "")"
  if [[ "${load_state}" == "not-found" || "${load_state}" == "error" ]]; then
    echo "ERROR: systemd unit ${SERVICE_NAME} is ${load_state}; refusing to guess whether the app is running. Fix --service-name or pass --allow-no-systemd if the app is provably stopped." >&2
    exit 1
  fi
fi
if [[ "${is_scratch_db}" != "true" ]] && command -v systemctl >/dev/null 2>&1; then
  if systemctl is-active --quiet "${SERVICE_NAME}" 2>/dev/null; then
    SERVICE_WAS_ACTIVE=true
    echo "[restore] Stopping ${SERVICE_NAME} before restore..."
    systemctl stop "${SERVICE_NAME}" 2>/dev/null || true
    for _ in 1 2 3 4 5; do
      systemctl is-active --quiet "${SERVICE_NAME}" 2>/dev/null || break
      sleep 1
    done
    if systemctl is-active --quiet "${SERVICE_NAME}" 2>/dev/null; then
      echo "ERROR: ${SERVICE_NAME} is still active and could not be stopped. Restore ABORTED before touching the target." >&2
      echo "       Stop it as root (sudo systemctl stop ${SERVICE_NAME}) and re-run." >&2
      exit 1
    fi
  fi
  echo "[restore] ${SERVICE_NAME} is inactive."
fi

restart_service_note() {
  if [[ "${SERVICE_WAS_ACTIVE}" == "true" ]]; then
    echo "       Start the application again when ready: sudo systemctl start ${SERVICE_NAME}" >&2
  fi
}

# --- Automatic ENCRYPTED pre-restore safety backup. Failure aborts. ---
TS="$(date -u +%Y%m%dT%H%M%SZ)"
mkdir -p "${PRE_RESTORE_BACKUP_BASE}"
PRE_NAME="pre-restore-${OPS_DB_NAME}-${TS}.tar.enc"
PRE_ARCHIVE="${PRE_RESTORE_BACKUP_BASE%/}/${PRE_NAME}"
echo "[restore] Taking encrypted pre-restore backup into ${PRE_ARCHIVE} ..."
PRE_WORK="${WORK_DIR}/pre-restore"
mkdir -p "${PRE_WORK}"

pre_restore_fail() {
  echo "ERROR: pre-restore safety backup FAILED ($1); restore ABORTED before pg_restore. Target '${TARGET_ID}' was not restored over." >&2
  echo "       The target database must exist (empty is fine) so it can be dumped first; fix the cause and re-run." >&2
  restart_service_note
  exit 1
}

pg_dump --format=custom --compress=6 --no-owner --no-privileges \
  --file="${PRE_WORK}/db.dump" || pre_restore_fail "pg_dump of target database"

PRE_HAS_STORAGE=false
PRE_MANIFEST="none"
PRE_FILES=0
if [[ -n "${STORAGE_ABS}" && -d "${STORAGE_ABS}" ]]; then
  tar -C "${STORAGE_ABS}" -czf "${PRE_WORK}/storage.tar.gz" . \
    || pre_restore_fail "tar of target storage dir"
  PRE_HAS_STORAGE=true
  pre_manifest_out="$("${OPS_BIN}" manifest-tar --in "${PRE_WORK}/storage.tar.gz")" 
  PRE_MANIFEST="$(printf '%s\n' "${pre_manifest_out}" | sed -n 's/^MANIFEST_SHA256=//p')"
  PRE_FILES="$(printf '%s\n' "${pre_manifest_out}" | sed -n 's/^FILES=//p')"
elif [[ -n "${STORAGE_ABS}" ]]; then
  echo "[restore] Target storage dir ${STORAGE_ABS} does not exist yet; no storage to safety-backup."
fi

cat > "${PRE_WORK}/metadata.txt" <<EOF
timestamp_utc=${TS}
mode=pre-restore
has_storage=${PRE_HAS_STORAGE}
storage_files=${PRE_FILES}
storage_manifest_sha256=${PRE_MANIFEST}
target=${TARGET_ID}
target_storage_dir=${STORAGE_ABS}
source_archive=$(basename "${ARCHIVE}")
encryption=aes-256-gcm-pbkdf2-sha256
EOF
(
  cd "${PRE_WORK}"
  if [[ "${PRE_HAS_STORAGE}" == "true" ]]; then
    sha256sum db.dump storage.tar.gz metadata.txt > SHA256SUMS 2>/dev/null \
      || shasum -a 256 db.dump storage.tar.gz metadata.txt > SHA256SUMS
  else
    sha256sum db.dump metadata.txt > SHA256SUMS 2>/dev/null \
      || shasum -a 256 db.dump metadata.txt > SHA256SUMS
  fi
) || pre_restore_fail "checksum of safety backup"

tar -C "${PRE_WORK}" -cf - . | "${OPS_BIN}" encrypt \
  --passphrase-file "${PASSPHRASE_FILE}" \
  --in /dev/stdin --out "${PRE_ARCHIVE}.tmp.$$" \
  || pre_restore_fail "encrypt safety backup"
mv "${PRE_ARCHIVE}.tmp.$$" "${PRE_ARCHIVE}"
printf '%s  %s\n' "$(ops_sha256_file "${PRE_ARCHIVE}")" "${PRE_NAME}" > "${PRE_ARCHIVE}.sha256.tmp.$$"
chmod 600 "${PRE_ARCHIVE}" "${PRE_ARCHIVE}.sha256.tmp.$$"
mv "${PRE_ARCHIVE}.sha256.tmp.$$" "${PRE_ARCHIVE}.sha256"
ops_fsync_dir "${PRE_RESTORE_BACKUP_BASE}"
ops_chown_app "${PRE_ARCHIVE}" "${PRE_ARCHIVE}.sha256" || true
"${OPS_BIN}" verify-archive --passphrase-file "${PASSPHRASE_FILE}" --in "${PRE_ARCHIVE}" >/dev/null \
  || pre_restore_fail "verify safety backup"
echo "[restore] Encrypted pre-restore safety backup ready: ${PRE_ARCHIVE}"
echo "PRE_RESTORE_BACKUP_FILE=${PRE_ARCHIVE}"

fail_after_backup() {
  echo "ERROR: $1" >&2
  echo "       Encrypted pre-restore safety backup is preserved at: ${PRE_ARCHIVE}" >&2
  echo "       To undo, restore that archive with this script (same passphrase file)." >&2
  restart_service_note
  exit 1
}

echo "[restore] Restoring PostgreSQL database (single transaction)..."
if ! pg_restore \
    --single-transaction \
    --clean \
    --if-exists \
    --no-owner \
    --no-privileges \
    --exit-on-error \
    --dbname="${OPS_DB_NAME}" \
    "${ARCHIVE_DIR}/db.dump"; then
  fail_after_backup "pg_restore into '${TARGET_ID}' failed (transaction rolled back)."
fi

# Storage swap: renames only, staging already verified.
if [[ "${DB_ONLY}" != "true" && "${ARCHIVE_HAS_STORAGE}" == "true" ]]; then
  echo "[restore] Swapping staged storage into ${STORAGE_ABS}..."
  mkdir -p "$(dirname "${STORAGE_ABS}")"
  OLD_STORAGE=""
  if [[ -d "${STORAGE_ABS}" ]]; then
    OLD_STORAGE="${STORAGE_ABS}.pre-restore.${TS}"
    if ! mv "${STORAGE_ABS}" "${OLD_STORAGE}"; then
      fail_after_backup "could not move existing storage dir ${STORAGE_ABS} aside (database already restored; staged storage kept at ${STAGING_STORAGE})."
    fi
    echo "[restore] Previous storage dir kept at ${OLD_STORAGE}"
  fi
  if ! mv "${STAGING_STORAGE}" "${STORAGE_ABS}"; then
    # Try to put the old storage back so DB/storage stay paired with the
    # pre-restore state as far as possible, and say exactly what happened.
    if [[ -n "${OLD_STORAGE}" && -d "${OLD_STORAGE}" ]]; then
      mv "${OLD_STORAGE}" "${STORAGE_ABS}" || true
    fi
    fail_after_backup "could not move staged storage into ${STORAGE_ABS} (database already restored; staged storage at ${STAGING_STORAGE})."
  fi
  STAGING_STORAGE=""
  chmod 750 "${STORAGE_ABS}" || true
  # Ownership: restore usually runs as root, the app as inpartner-lms. Hand the
  # whole tree over and prove writability as the app user; a root-owned
  # storage tree is a failed restore even if every byte is correct.
  if ! ops_chown_app -r "${STORAGE_ABS}"; then
    fail_after_backup "could not chown restored storage ${STORAGE_ABS} to ${INPARTNER_APP_USER:-inpartner-lms}; fix ownership before starting the app (sudo chown -R ${INPARTNER_APP_USER:-inpartner-lms}:${INPARTNER_APP_GROUP:-inpartner-lms} ${STORAGE_ABS})."
  fi
  if [[ "$(id -u)" == "0" ]] && id "${INPARTNER_APP_USER:-inpartner-lms}" >/dev/null 2>&1; then
    probe_ok=false
    if command -v runuser >/dev/null 2>&1; then
      runuser -u "${INPARTNER_APP_USER:-inpartner-lms}" -- sh -c 'f=$(mktemp "$1/.restore-probe.XXXXXX") && rm -f "$f"' _ "${STORAGE_ABS}" 2>/dev/null && probe_ok=true
    elif command -v sudo >/dev/null 2>&1; then
      sudo -u "${INPARTNER_APP_USER:-inpartner-lms}" sh -c 'f=$(mktemp "$1/.restore-probe.XXXXXX") && rm -f "$f"' _ "${STORAGE_ABS}" 2>/dev/null && probe_ok=true
    else
      probe_ok=true
      echo "[restore] WARN: no runuser/sudo to probe storage writability as ${INPARTNER_APP_USER:-inpartner-lms}; ownership was set, /healthz will verify." >&2
    fi
    if [[ "${probe_ok}" != "true" ]]; then
      fail_after_backup "restored storage ${STORAGE_ABS} is not writable by ${INPARTNER_APP_USER:-inpartner-lms}; do not start the app until ownership/permissions are fixed."
    fi
    echo "[restore] Storage ownership verified writable by ${INPARTNER_APP_USER:-inpartner-lms}."
  fi
fi

echo "[restore] Verifying restored database schema..."
if ! role_count="$(psql -v ON_ERROR_STOP=1 -tAc "SELECT COUNT(*) FROM roles;" | tr -d '[:space:]')"; then
  fail_after_backup "sanity check query (roles count) failed."
fi
if [[ -z "${role_count}" || ! "${role_count}" =~ ^[0-9]+$ || "${role_count}" -lt 1 ]]; then
  fail_after_backup "restored database failed sanity check (roles count=${role_count})."
fi

if [[ -n "${MIGRATE_BIN}" ]]; then
  # Hand the DSN to the migrate binary via its environment, never argv.
  # Bring an older archive up to this binary's schema, then prove exact
  # compatibility: the app must never start against a mismatched schema.
  echo "[restore] Running migrate up to this binary's schema (expected ${EXPECTED_SCHEMA:-unknown})..."
  if ! DATABASE_URL="${RESTORE_DSN}" "${MIGRATE_BIN}" up; then
    fail_after_backup "migrate up after restore failed; do not start the app. Check schema state with ${MIGRATE_BIN} version."
  fi
  if [[ -n "${EXPECTED_SCHEMA}" ]]; then
    if ! DATABASE_URL="${RESTORE_DSN}" "${MIGRATE_BIN}" compat; then
      fail_after_backup "restored schema is not compatible with this binary (expected ${EXPECTED_SCHEMA}); do not start the app."
    fi
    echo "[restore] Schema compatibility verified (schema=${EXPECTED_SCHEMA})."
  fi
fi

# Re-apply least-privilege audit_logs grants when inpartner_app exists and
# verify append-only audit integrity before declaring restore successful.
echo "[restore] Verifying append-only audit_logs privileges..."
if ! audit_check="$(psql -v ON_ERROR_STOP=1 -tAc "DO \$\$ BEGIN IF EXISTS (SELECT FROM pg_roles WHERE rolname='inpartner_app') AND to_regclass('public.audit_logs') IS NOT NULL THEN REVOKE UPDATE, DELETE, TRUNCATE ON public.audit_logs FROM inpartner_app; GRANT SELECT, INSERT ON public.audit_logs TO inpartner_app; END IF; END \$\$; SELECT CASE WHEN EXISTS (SELECT FROM pg_roles WHERE rolname='inpartner_app') AND to_regclass('public.audit_logs') IS NOT NULL THEN (has_table_privilege('inpartner_app','public.audit_logs','UPDATE') OR has_table_privilege('inpartner_app','public.audit_logs','DELETE') OR has_table_privilege('inpartner_app','public.audit_logs','TRUNCATE') OR COALESCE((SELECT pg_get_userbyid(relowner)='inpartner_app' FROM pg_class WHERE oid=to_regclass('public.audit_logs')), false))::text ELSE 'skip' END;" | tail -n 1 | tr -d '[:space:]')"; then
  fail_after_backup "append-only audit_logs verification query failed; do not start the app until roles.sql is re-applied and verified."
fi
if [[ "${audit_check}" == "t" || "${audit_check}" == "true" ]]; then
  fail_after_backup "inpartner_app can still tamper with audit_logs after restore; re-run deploy/sql/roles.sql as superuser before starting the app."
fi
ALLOW_SKIP_AUDIT_CHECK=false
if [[ "${INPARTNER_RESTORE_ALLOW_SKIP_AUDIT:-false}" == "true" ]]; then
  ALLOW_SKIP_AUDIT_CHECK=true
fi
if [[ "${audit_check}" == "f" || "${audit_check}" == "false" || "${audit_check}" == "ok" ]]; then
  echo "[restore] Append-only audit_logs privileges verified (inpartner_app cannot UPDATE/DELETE/TRUNCATE)."
elif [[ "${audit_check}" == "skip" ]]; then
  if [[ "${ALLOW_SKIP_AUDIT_CHECK}" == "true" ]]; then
    echo "[restore] WARN: append-only audit_logs check skipped (role inpartner_app or table audit_logs not present)." >&2
  else
    fail_after_backup "append-only audit_logs check returned 'skip' (role inpartner_app or table audit_logs missing); apply deploy/sql/roles.sql or set INPARTNER_RESTORE_ALLOW_SKIP_AUDIT=true for non-production drills."
  fi
else
  fail_after_backup "unexpected append-only audit_logs verification result: '${audit_check}'."
fi

echo "[restore] Restore completed successfully (roles=${role_count})."
echo "[restore] Encrypted pre-restore safety backup kept at: ${PRE_ARCHIVE} (delete manually after verification)."
restart_service_note
