#!/usr/bin/env bash
set -euo pipefail

# INPARTNER LMS — Encrypted PostgreSQL + Storage Backup Script
# Usage:
#   backup.sh [--db-only] [--output-dir <dir>] [--env-file <path>]
#
# Guarantees:
# - Full backup FAILS HARD when STORAGE_DIR is unset/missing/not a directory
#   (never silently degrades to DB-only). --db-only is the explicit opt-out
#   and is recorded as mode=db-only in the archive metadata.
# - Archive is AES-256-GCM AEAD (chunked, authenticated) via the release
#   `ops` binary; openssl enc cannot do AEAD. Written to a temp name,
#   decrypt-verified (inner checksums + metadata), fsynced, then atomically
#   renamed; the .sha256 sidecar is mandatory and written the same way.
# - Concurrent backups/deploys are serialized with flock.
# - Secrets never appear in argv: DB credentials via PG* env, webhook URL
#   via curl stdin config, passphrase via file, offsite credentials via env.
# - Offsite (rclone/aws) credentials are validated BEFORE dumping, the
#   upload is verified back from the remote (size, plus SHA-256 checksum
#   for aws), and offsite retention prunes old archives.
#
# Offsite policy (fail fast, before any dump):
#   OFFSITE_TOOL must be chosen explicitly: none | rclone | aws.
#   OFFSITE_TOOL=none is refused when BACKUP_REQUIRE_OFFSITE=1/true or
#   APP_ENV=production. rclone/aws require OFFSITE_REMOTE + credentials.
# On any failure a marker file is written and, if ALERT_WEBHOOK_URL is set,
# a generic JSON alert (no secrets) is POSTed; alert failures never mask
# the original backup error. Success writes .last-backup-success (used by
# monitor.sh for staleness alerts) and clears the failure marker.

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
TMP_ARCHIVE=""
TMP_SIDECAR=""

record_failure() {
  local rc="$1"
  local marker="${BACKUP_FAILURE_MARKER:-${OUT_DIR:-${OUTPUT_DIR_OVERRIDE:-${BACKUP_LOCAL_DIR:-/var/backups/inpartner-lms}}}/.last-backup-failed}"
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
  ops_send_webhook "backup_failed" "${BACKUP_STAGE}" "${rc}" || true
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
  # Never leave a partial archive under a temp or final name.
  [[ -n "${TMP_ARCHIVE}" ]] && rm -f "${TMP_ARCHIVE}" || true
  [[ -n "${TMP_SIDECAR}" ]] && rm -f "${TMP_SIDECAR}" || true
}
trap cleanup EXIT
trap on_error ERR

while [[ $# -gt 0 ]]; do
  case "$1" in
    --db-only) DB_ONLY=true; shift ;;
    --output-dir) OUTPUT_DIR_OVERRIDE="${2:-}"; shift 2 ;;
    --env-file) ENV_FILE="${2:-}"; shift 2 ;;
    -h|--help)
      echo "Usage: $0 [--db-only] [--output-dir <dir>] [--env-file <path>]"
      exit 0
      ;;
    *) fail "unknown argument: $1" ;;
  esac
done

BACKUP_STAGE="env"
BACKUP_ENV_VARS=(
  DATABASE_URL STORAGE_DIR BACKUP_LOCAL_DIR BACKUP_RETENTION_DAYS
  BACKUP_ENCRYPTION_PASSPHRASE_FILE BACKUP_REQUIRE_OFFSITE
  BACKUP_FAILURE_MARKER BACKUP_MAX_AGE_HOURS
  OFFSITE_TOOL OFFSITE_REMOTE OFFSITE_RETENTION_DAYS
  AWS_ENDPOINT_URL AWS_REGION AWS_DEFAULT_REGION AWS_PROFILE
  AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN
  AWS_SHARED_CREDENTIALS_FILE AWS_CONFIG_FILE
  RCLONE_CONFIG RCLONE_CACHE_DIR
  ALERT_WEBHOOK_URL APP_ENV APP_TIMEZONE APP_VERSION
)
if [[ -n "${ENV_FILE}" ]]; then
  if [[ ! -r "${ENV_FILE}" ]]; then
    fail "env file not readable: ${ENV_FILE}"
  fi
  load_env_file "${ENV_FILE}" "${BACKUP_ENV_VARS[@]}"
elif [[ -z "${DATABASE_URL:-}" && -r "/etc/inpartner-lms/backup.env" ]]; then
  load_env_file "/etc/inpartner-lms/backup.env" "${BACKUP_ENV_VARS[@]}"
fi

# --- Offsite policy + credentials: validate before touching the database. ---
BACKUP_STAGE="validate-offsite"
OFFSITE_BACKEND="${OFFSITE_TOOL:-}"
if [[ -z "${OFFSITE_BACKEND}" ]]; then
  fail "OFFSITE_TOOL is not set: choose explicitly one of none, rclone, or aws (see deploy/env/backup.env.example). Refusing to guess whether this backup leaves the host."
fi
case "${OFFSITE_BACKEND}" in
  none|rclone|aws) ;;
  *) fail "unsupported OFFSITE_TOOL: ${OFFSITE_BACKEND} (expected none, rclone, or aws)" ;;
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
require_cmd pg_dump
require_cmd tar
require_cmd flock
if [[ "${OFFSITE_BACKEND}" != "none" ]]; then
  require_cmd "${OFFSITE_BACKEND}"
fi
OPS_BIN="$(ops_require_binary ops "${SCRIPT_DIR}")" || fail "ops binary required for AEAD backup encryption"

if [[ -z "${DATABASE_URL:-}" ]]; then
  fail "DATABASE_URL is required"
fi
# Parse once: credentials move to PG* env, never argv; unknown/retargeting
# query parameters are refused instead of silently dropped.
ops_parse_database_url "${DATABASE_URL}" || fail "invalid DATABASE_URL (see above)"
unset DATABASE_URL

if [[ -z "${BACKUP_ENCRYPTION_PASSPHRASE_FILE:-}" || ! -r "${BACKUP_ENCRYPTION_PASSPHRASE_FILE}" ]]; then
  fail "BACKUP_ENCRYPTION_PASSPHRASE_FILE is missing or unreadable"
fi
key_mode="$(stat -c '%a' "${BACKUP_ENCRYPTION_PASSPHRASE_FILE}" 2>/dev/null || stat -f '%Lp' "${BACKUP_ENCRYPTION_PASSPHRASE_FILE}" 2>/dev/null || echo "")"
if [[ -n "${key_mode}" && "${key_mode}" != "600" && "${key_mode}" != "400" ]]; then
  echo "WARN: encryption key file permissions (${key_mode}) should be 600 or 400: ${BACKUP_ENCRYPTION_PASSPHRASE_FILE}" >&2
fi

OUT_DIR="${OUTPUT_DIR_OVERRIDE:-${BACKUP_LOCAL_DIR:-/var/backups/inpartner-lms}}"
RETENTION_DAYS="${BACKUP_RETENTION_DAYS:-14}"
OFFSITE_RETENTION_DAYS="${OFFSITE_RETENTION_DAYS:-${RETENTION_DAYS}}"
STORAGE_PATH="${STORAGE_DIR:-}"

# Full backup must include storage: missing storage is a hard failure,
# decided before any dump so no misleading archive is produced.
if [[ "${DB_ONLY}" != "true" ]]; then
  if [[ -z "${STORAGE_PATH}" ]]; then
    fail "full backup requires STORAGE_DIR to be set (use --db-only only for a deliberate database-only archive)"
  fi
  if [[ ! -d "${STORAGE_PATH}" ]]; then
    fail "full backup requires STORAGE_DIR to exist as a directory: ${STORAGE_PATH} does not. Refusing to silently produce a DB-only archive."
  fi
fi

# Offsite credentials preflight (before dump): prove the tool can see its
# config/credentials and the remote, so a broken offsite setup fails in
# seconds instead of after a long dump.
if [[ "${OFFSITE_BACKEND}" == "rclone" ]]; then
  BACKUP_STAGE="validate-offsite-credentials"
  RCLONE_CONFIG="${RCLONE_CONFIG:-/opt/inpartner-lms/.config/rclone/rclone.conf}"
  export RCLONE_CONFIG
  if [[ ! -r "${RCLONE_CONFIG}" ]]; then
    fail "rclone config not readable: ${RCLONE_CONFIG} (set RCLONE_CONFIG in backup.env to the config owned by the backup user; see docs/deployment.md)"
  fi
  remote_name="${OFFSITE_REMOTE%%:*}"
  if [[ "${OFFSITE_REMOTE}" != *:* || -z "${remote_name}" ]]; then
    fail "OFFSITE_REMOTE for rclone must look like <remote>:<path>, got: ${OFFSITE_REMOTE}"
  fi
  if ! rclone listremotes 2>/dev/null | grep -Fxq "${remote_name}:"; then
    fail "rclone remote '${remote_name}:' not found in ${RCLONE_CONFIG} (check RCLONE_CONFIG and the remote name)"
  fi
  export RCLONE_CACHE_DIR="${RCLONE_CACHE_DIR:-/opt/inpartner-lms/.cache/rclone}"
elif [[ "${OFFSITE_BACKEND}" == "aws" ]]; then
  BACKUP_STAGE="validate-offsite-credentials"
  case "${OFFSITE_REMOTE}" in
    s3://*) ;;
    *) fail "OFFSITE_REMOTE for aws must look like s3://<bucket>/<prefix>, got: ${OFFSITE_REMOTE}" ;;
  esac
  # Credentials via environment only (never argv): either explicit keys in
  # backup.env, or a profile/shared-credentials file the backup user can read.
  export AWS_SHARED_CREDENTIALS_FILE="${AWS_SHARED_CREDENTIALS_FILE:-/opt/inpartner-lms/.aws/credentials}"
  export AWS_CONFIG_FILE="${AWS_CONFIG_FILE:-/opt/inpartner-lms/.aws/config}"
  if [[ -n "${AWS_ACCESS_KEY_ID:-}" || -n "${AWS_SECRET_ACCESS_KEY:-}" ]]; then
    if [[ -z "${AWS_ACCESS_KEY_ID:-}" || -z "${AWS_SECRET_ACCESS_KEY:-}" ]]; then
      fail "AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY must be set together in backup.env"
    fi
    export AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY
    [[ -n "${AWS_SESSION_TOKEN:-}" ]] && export AWS_SESSION_TOKEN || true
  elif [[ -r "${AWS_SHARED_CREDENTIALS_FILE}" ]]; then
    : # profile/file credentials; AWS_PROFILE selects within the file
  else
    fail "no AWS credentials available: set AWS_ACCESS_KEY_ID+AWS_SECRET_ACCESS_KEY in backup.env, or install a readable credentials file at ${AWS_SHARED_CREDENTIALS_FILE} (AWS_SHARED_CREDENTIALS_FILE)"
  fi
  [[ -n "${AWS_PROFILE:-}" ]] && export AWS_PROFILE || true
  [[ -n "${AWS_REGION:-}" ]] && export AWS_REGION || true
  [[ -n "${AWS_DEFAULT_REGION:-}" ]] && export AWS_DEFAULT_REGION || true
  if [[ -z "${AWS_REGION:-}" && -z "${AWS_DEFAULT_REGION:-}" && -z "${AWS_ENDPOINT_URL:-}" ]]; then
    fail "AWS_REGION (or AWS_DEFAULT_REGION) is required for OFFSITE_TOOL=aws without a custom endpoint"
  fi
fi

mkdir -p "${OUT_DIR}"
chmod 750 "${OUT_DIR}" || true

# Serialize against other backups and deploy/rollback/restore operations.
BACKUP_STAGE="lock"
ops_acquire_lock "${OUT_DIR}/.backup.lock" 120 || fail "could not acquire backup lock"
APP_ROOT="${INPARTNER_APP_ROOT:-/opt/inpartner-lms}"
# deploy-release.sh already holds the ops lock and sets this when invoking
# the pre-deploy snapshot; flock is per open-file-description, so re-taking
# it here would deadlock against our own parent.
if [[ -d "${APP_ROOT}" && "${INPARTNER_OPS_LOCK_HELD:-}" != "1" ]]; then
  # Shared ops lock (deploy/rollback/restore hold the same file). A second
  # fd in the same process is fine; flock is per open-file-description.
  exec 8>"${APP_ROOT}/.ops.lock" || true
  chmod 0666 "${APP_ROOT}/.ops.lock" 2>/dev/null || true
  if ! flock -w 120 8; then
    fail "another ops process (deploy/rollback/restore) is running; refusing concurrent backup"
  fi
fi

WORK_DIR="$(mktemp -d)"
TS="$(date -u +%Y%m%dT%H%M%SZ)"
MODE="full"
[[ "${DB_ONLY}" == "true" ]] && MODE="db-only"

# Schema + release identity for metadata (best effort but recorded honestly;
# deploy verifies mode/has_storage from this metadata).
SCHEMA_VERSION="unknown"
if command -v psql >/dev/null 2>&1; then
  SCHEMA_VERSION="$(psql -v ON_ERROR_STOP=1 -tAc "SELECT COALESCE(MAX(version_id),0) FROM goose_db_version WHERE is_applied" 2>/dev/null | tr -d '[:space:]' || echo unknown)"
  [[ "${SCHEMA_VERSION}" =~ ^[0-9]+$ ]] || SCHEMA_VERSION="unknown"
fi
RELEASE_VERSION="${APP_VERSION:-unknown}"
if [[ -r "${APP_ROOT}/current/VERSION" ]]; then
  RELEASE_VERSION="$(tr -d '[:space:]' < "${APP_ROOT}/current/VERSION")"
fi

BACKUP_STAGE="dump"
echo "[backup] Dumping PostgreSQL database ${OPS_DB_NAME} on ${OPS_DB_HOST:-socket}:${OPS_DB_PORT}..."
pg_dump \
  --format=custom \
  --compress=6 \
  --no-owner \
  --no-privileges \
  --file="${WORK_DIR}/db.dump"

HAS_STORAGE=false
STORAGE_FILES=0
STORAGE_MANIFEST="none"
if [[ "${DB_ONLY}" != "true" ]]; then
  BACKUP_STAGE="storage"
  echo "[backup] Archiving storage directory: ${STORAGE_PATH}"
  # Storage is archived after the dump: rows in the dump reference files
  # that existed at dump time; a file deleted mid-backup can still race
  # (documented in docs/deployment.md). The manifest below lets restore
  # and the drill prove exactly which files the archive holds.
  tar -C "${STORAGE_PATH}" -czf "${WORK_DIR}/storage.tar.gz" .
  HAS_STORAGE=true
  manifest_out="$("${OPS_BIN}" manifest --dir "${STORAGE_PATH}")"
  STORAGE_MANIFEST="$(printf '%s\n' "${manifest_out}" | sed -n 's/^MANIFEST_SHA256=//p')"
  STORAGE_FILES="$(printf '%s\n' "${manifest_out}" | sed -n 's/^FILES=//p')"
fi

cat > "${WORK_DIR}/metadata.txt" <<EOF
timestamp_utc=${TS}
hostname=$(hostname)
mode=${MODE}
has_storage=${HAS_STORAGE}
storage_files=${STORAGE_FILES}
storage_manifest_sha256=${STORAGE_MANIFEST}
schema_version=${SCHEMA_VERSION}
release=${RELEASE_VERSION}
database=${OPS_DB_NAME}
offsite_tool=${OFFSITE_BACKEND}
encryption=aes-256-gcm-pbkdf2-sha256
EOF

BACKUP_STAGE="checksum"
(
  cd "${WORK_DIR}"
  if [[ "${HAS_STORAGE}" == "true" ]]; then
    sha256sum db.dump storage.tar.gz metadata.txt > SHA256SUMS 2>/dev/null \
      || shasum -a 256 db.dump storage.tar.gz metadata.txt > SHA256SUMS
  else
    sha256sum db.dump metadata.txt > SHA256SUMS 2>/dev/null \
      || shasum -a 256 db.dump metadata.txt > SHA256SUMS
  fi
)

ARCHIVE_NAME="inpartner-lms-${TS}.tar.enc"
ARCHIVE_PATH="${OUT_DIR%/}/${ARCHIVE_NAME}"
if [[ -e "${ARCHIVE_PATH}" ]]; then
  fail "archive already exists (same-second rerun?): ${ARCHIVE_PATH}"
fi
TMP_ARCHIVE="${OUT_DIR%/}/.tmp-${ARCHIVE_NAME}.$$"
TMP_SIDECAR="${ARCHIVE_PATH}.sha256.tmp.$$"

BACKUP_STAGE="archive"
echo "[backup] Creating AEAD-encrypted archive: ${ARCHIVE_PATH}"
tar -C "${WORK_DIR}" -cf - . | "${OPS_BIN}" encrypt \
  --passphrase-file "${BACKUP_ENCRYPTION_PASSPHRASE_FILE}" \
  --in /dev/stdin --out "${TMP_ARCHIVE}"

# Verify before publishing: decrypt + inner checksums + metadata, and the
# metadata must match what this run intended (mode/has_storage).
BACKUP_STAGE="verify"
verify_out="$("${OPS_BIN}" verify-archive \
  --passphrase-file "${BACKUP_ENCRYPTION_PASSPHRASE_FILE}" --in "${TMP_ARCHIVE}")"
for expect in "METADATA_MODE=${MODE}" "METADATA_HAS_STORAGE=${HAS_STORAGE}"; do
  if ! printf '%s\n' "${verify_out}" | grep -Fxq "${expect}"; then
    fail "archive verification metadata mismatch: expected ${expect}"
  fi
done
if printf '%s\n' "${verify_out}" | grep -Fxq "LEGACY_CBC=1"; then
  fail "internal error: new archive is legacy CBC, expected AEAD"
fi

# Publish atomically: sidecar first (temp), then archive rename, then
# sidecar rename, so a visible archive always has its checksum beside it.
archive_sha="$(ops_sha256_file "${TMP_ARCHIVE}")"
printf '%s  %s\n' "${archive_sha}" "${ARCHIVE_NAME}" > "${TMP_SIDECAR}"
chmod 600 "${TMP_ARCHIVE}" "${TMP_SIDECAR}"
mv "${TMP_ARCHIVE}" "${ARCHIVE_PATH}"
TMP_ARCHIVE=""
mv "${TMP_SIDECAR}" "${ARCHIVE_PATH}.sha256"
TMP_SIDECAR=""
ops_verify_sidecar "${ARCHIVE_PATH}" || fail "published archive sidecar verification failed"

if [[ "${OFFSITE_BACKEND}" != "none" ]]; then
  BACKUP_STAGE="offsite"
  archive_size="$(stat -c '%s' "${ARCHIVE_PATH}" 2>/dev/null || stat -f '%z' "${ARCHIVE_PATH}")"
  case "${OFFSITE_BACKEND}" in
    rclone)
      echo "[backup] Uploading archive to offsite rclone remote: ${OFFSITE_REMOTE}"
      rclone copy "${ARCHIVE_PATH}" "${OFFSITE_REMOTE}"
      rclone copy "${ARCHIVE_PATH}.sha256" "${OFFSITE_REMOTE}"
      # Verify back from the remote: size must match exactly.
      remote_size="$(rclone lsjson "${OFFSITE_REMOTE%/}/${ARCHIVE_NAME}" 2>/dev/null \
        | sed -n 's/.*"Size":\([0-9]*\).*/\1/p' | head -n 1)"
      if [[ "${remote_size}" != "${archive_size}" ]]; then
        fail "offsite verification failed: remote size '${remote_size}' != local size '${archive_size}' for ${ARCHIVE_NAME}"
      fi
      echo "[backup] Offsite copy verified (size ${archive_size})."
      ;;
    aws)
      echo "[backup] Uploading archive to offsite S3 target: ${OFFSITE_REMOTE}"
      aws_args=()
      [[ -n "${AWS_ENDPOINT_URL:-}" ]] && aws_args+=(--endpoint-url "${AWS_ENDPOINT_URL}")
      aws "${aws_args[@]}" s3 cp "${ARCHIVE_PATH}" "${OFFSITE_REMOTE%/}/${ARCHIVE_NAME}" \
        --checksum-algorithm SHA256
      aws "${aws_args[@]}" s3 cp "${ARCHIVE_PATH}.sha256" "${OFFSITE_REMOTE%/}/${ARCHIVE_NAME}.sha256"
      # Verify back from the remote: size + SHA-256 checksum.
      remote_key="${OFFSITE_REMOTE#s3://}"
      remote_bucket="${remote_key%%/*}"
      remote_object="${remote_key#*/}/${ARCHIVE_NAME}"
      head_out="$(aws "${aws_args[@]}" s3api head-object \
        --bucket "${remote_bucket}" --key "${remote_object}" \
        --checksum-mode ENABLED --output json)"
      remote_size="$(printf '%s' "${head_out}" | sed -n 's/.*"ContentLength": *\([0-9]*\).*/\1/p' | head -n 1)"
      if [[ "${remote_size}" != "${archive_size}" ]]; then
        fail "offsite verification failed: remote size '${remote_size}' != local size '${archive_size}' for ${ARCHIVE_NAME}"
      fi
      remote_sha_b64="$(printf '%s' "${head_out}" | sed -n 's/.*"ChecksumSHA256": *"\([^"]*\)".*/\1/p' | head -n 1)"
      if [[ -n "${remote_sha_b64}" ]]; then
        local_sha_b64="$(printf '%s' "${archive_sha}" | xxd -r -p 2>/dev/null | base64 | tr -d '\n' || true)"
        if [[ -n "${local_sha_b64}" && "${remote_sha_b64}" != "${local_sha_b64}" ]]; then
          fail "offsite verification failed: remote SHA-256 checksum does not match local archive"
        fi
      fi
      echo "[backup] Offsite copy verified (size ${archive_size})."
      ;;
  esac

  # Offsite retention: prune archives older than OFFSITE_RETENTION_DAYS.
  BACKUP_STAGE="offsite-retention"
  if [[ "${OFFSITE_RETENTION_DAYS}" =~ ^[0-9]+$ && "${OFFSITE_RETENTION_DAYS}" -gt 0 ]]; then
    case "${OFFSITE_BACKEND}" in
      rclone)
        rclone delete "${OFFSITE_REMOTE}" \
          --min-age "${OFFSITE_RETENTION_DAYS}d" \
          --include 'inpartner-lms-*.tar.enc' \
          --include 'inpartner-lms-*.tar.enc.sha256'
        ;;
      aws)
        cutoff="$(date -u -d "-${OFFSITE_RETENTION_DAYS} days" +%Y-%m-%dT%H:%M:%SZ 2>/dev/null \
          || date -u -v-"${OFFSITE_RETENTION_DAYS}"d +%Y-%m-%dT%H:%M:%SZ)"
        remote_key="${OFFSITE_REMOTE#s3://}"
        remote_bucket="${remote_key%%/*}"
        remote_prefix="${remote_key#*/}"
        old_keys="$(aws "${aws_args[@]}" s3api list-objects-v2 \
          --bucket "${remote_bucket}" --prefix "${remote_prefix}/inpartner-lms-" \
          --query "Contents[?LastModified<='${cutoff}'].Key" --output text || true)"
        for key in ${old_keys}; do
          case "${key}" in
            *.tar.enc|*.tar.enc.sha256)
              echo "[backup] Pruning old offsite archive: s3://${remote_bucket}/${key}"
              aws "${aws_args[@]}" s3 rm "s3://${remote_bucket}/${key}"
              ;;
          esac
        done
        ;;
    esac
  fi
fi

BACKUP_STAGE="retention"
if [[ "${RETENTION_DAYS}" =~ ^[0-9]+$ && "${RETENTION_DAYS}" -gt 0 ]]; then
  # Prune by age but always keep the newest 3 archives, so a long backup
  # outage cannot delete the last surviving copies.
  mapfile -t archives < <(ls -1t "${OUT_DIR}"/inpartner-lms-*.tar.enc 2>/dev/null || true)
  idx=0
  for old in "${archives[@]}"; do
    idx=$((idx + 1))
    [[ ${idx} -le 3 ]] && continue
    if [[ -n "$(find "${old}" -maxdepth 0 -mtime "+${RETENTION_DAYS}" -print 2>/dev/null)" ]]; then
      rm -f "${old}" "${old}.sha256"
    fi
  done
fi

# Success: clear failure marker, record freshness for monitor.sh.
rm -f "${BACKUP_FAILURE_MARKER:-${OUT_DIR}/.last-backup-failed}" 2>/dev/null || true
{
  echo "timestamp_utc=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  echo "archive=${ARCHIVE_NAME}"
  echo "sha256=${archive_sha}"
  echo "mode=${MODE}"
  echo "has_storage=${HAS_STORAGE}"
  echo "offsite_tool=${OFFSITE_BACKEND}"
} > "${OUT_DIR}/.last-backup-success"
chmod 600 "${OUT_DIR}/.last-backup-success" || true

echo "BACKUP_FILE=${ARCHIVE_PATH}"
echo "BACKUP_SHA256=${archive_sha}"
echo "BACKUP_MODE=${MODE}"
echo "BACKUP_HAS_STORAGE=${HAS_STORAGE}"
