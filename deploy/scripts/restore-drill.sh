#!/usr/bin/env bash
set -euo pipefail

# INPARTNER LMS — End-to-End Backup & Restore Verification Drill
# Usage:
#   restore-drill.sh [--env-file <path>] [--offsite] [--archive <file>]
#                    [--server-bin <path>] [--allow-ephemeral-key]
#
# Modes:
# - Default (local): creates a fresh encrypted backup of the configured DB
#   + storage, restores it into a scratch DB, and verifies it.
# - --offsite: downloads the NEWEST archive (+ sidecar) from the configured
#   offsite remote (rclone/aws credentials from backup.env) and restores
#   THAT. This is the production gate: it proves the offsite archive, the
#   real passphrase, and the credentials all work together.
# - --archive <file>: restores a specific existing archive.
#
# Passphrase rules: a configured BACKUP_ENCRYPTION_PASSPHRASE_FILE must be
# readable or the drill FAILS (no silent ephemeral substitute). An
# ephemeral key is used only with explicit --allow-ephemeral-key outside
# production (CI/local), and never for --offsite/--archive.
#
# Verification (all must pass):
# - outer sidecar + AEAD + inner checksums + metadata (via restore.sh/ops)
# - row counts of core tables source vs scratch (local mode) 
# - storage manifest hash: source vs restored (local) / archive metadata
#   vs restored (offsite/archive)
# - schema version in scratch == archive metadata schema_version (when known)
# - a material file and a certificate PDF from the DB exist in restored
#   storage (PDF starts with %PDF) when such rows exist
# - application boots against the scratch DB + restored storage and
#   /healthz answers ok (when a server binary is available)
# - login smoke test when DRILL_LOGIN_EMAIL/DRILL_LOGIN_PASSWORD are set
#   (real CSRF form flow); otherwise reported as SKIPPED, never as passed.
#
# The DB user needs CREATEDB for the scratch database (see runbook):
#   ALTER USER inpartner CREATEDB;  -- or use a dedicated drill user

umask 077

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/../.." && pwd)"
ENV_FILE=""
OFFSITE_MODE=false
ARCHIVE_ARG=""
SERVER_BIN_ARG=""
ALLOW_EPHEMERAL=false
STRICT=false

while [[ $# -gt 0 ]]; do
  case "$1" in
    --env-file) ENV_FILE="${2:-}"; shift 2 ;;
    --offsite) OFFSITE_MODE=true; shift ;;
    --archive) ARCHIVE_ARG="${2:-}"; shift 2 ;;
    --server-bin) SERVER_BIN_ARG="${2:-}"; shift 2 ;;
    --allow-ephemeral-key) ALLOW_EPHEMERAL=true; shift ;;
    --strict) STRICT=true; shift ;;
    -h|--help) echo "Usage: $0 [--env-file <path>] [--offsite] [--archive <file>] [--server-bin <path>] [--allow-ephemeral-key]"; exit 0 ;;
    *) echo "ERROR: unknown argument: $1" >&2; exit 1 ;;
  esac
done

# shellcheck disable=SC1091
source "${SCRIPT_DIR}/env-lib.sh"

DRILL_ENV_VARS=(
  DATABASE_URL STORAGE_DIR BACKUP_LOCAL_DIR BACKUP_ENCRYPTION_PASSPHRASE_FILE APP_ENV APP_TIMEZONE
  OFFSITE_TOOL OFFSITE_REMOTE OFFSITE_RETENTION_DAYS
  AWS_ENDPOINT_URL AWS_REGION AWS_DEFAULT_REGION AWS_PROFILE
  AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN
  AWS_SHARED_CREDENTIALS_FILE AWS_CONFIG_FILE RCLONE_CONFIG RCLONE_CACHE_DIR
  DRILL_LOGIN_EMAIL DRILL_LOGIN_PASSWORD DRILL_MAX_AGE_HOURS
)
if [[ -n "${ENV_FILE}" ]]; then
  if [[ ! -r "${ENV_FILE}" ]]; then
    echo "ERROR: env file not readable: ${ENV_FILE}" >&2
    exit 1
  fi
  load_env_file "${ENV_FILE}" "${DRILL_ENV_VARS[@]}"
elif [[ -z "${DATABASE_URL:-}" ]]; then
  if [[ -r "/etc/inpartner-lms/backup.env" ]]; then
    load_env_file "/etc/inpartner-lms/backup.env" "${DRILL_ENV_VARS[@]}"
  elif [[ -r "${ROOT_DIR}/.env" ]]; then
    load_env_file "${ROOT_DIR}/.env" "${DRILL_ENV_VARS[@]}"
  fi
fi

if [[ -z "${DATABASE_URL:-}" ]]; then
  echo "ERROR: DATABASE_URL is required (set in env or pass --env-file)" >&2
  exit 1
fi
for cmd in pg_dump pg_restore psql tar curl; do
  if ! command -v "${cmd}" >/dev/null 2>&1; then
    echo "ERROR: required command not found: ${cmd}" >&2
    exit 1
  fi
done
OPS_BIN="$(ops_require_binary ops "${SCRIPT_DIR}")" || exit 1

# Source DSN parsed once; credentials via PG* env for the source DB.
SOURCE_DSN="${DATABASE_URL}"
ops_parse_database_url "${SOURCE_DSN}" || exit 1
SOURCE_DB="${OPS_DB_NAME}"
SOURCE_HOST="${OPS_DB_HOST}"
SOURCE_PORT="${OPS_DB_PORT}"
SOURCE_USER="${OPS_DB_USER}"
# Preserve source PG* for later comparisons.
SRC_PGHOST="${PGHOST:-}"; SRC_PGPORT="${PGPORT:-}"; SRC_PGUSER="${PGUSER:-}"
SRC_PGPASSWORD="${PGPASSWORD:-}"; SRC_PGSSLMODE="${PGSSLMODE:-}"

DRILL_DIR="$(mktemp -d)"
TS="$(date -u +%Y%m%d%H%M%S)"
SCRATCH_DB="inpartner_lms_drill_${TS}"
SERVER_PID=""
cleanup() {
  if [[ -n "${SERVER_PID}" ]]; then
    kill "${SERVER_PID}" 2>/dev/null || true
    wait "${SERVER_PID}" 2>/dev/null || true
  fi
  # Drop scratch via the postgres maintenance DB (PG* env, no DSN argv).
  PGDATABASE=postgres psql -v ON_ERROR_STOP=0 \
    -c "DROP DATABASE IF EXISTS ${SCRATCH_DB} WITH (FORCE);" >/dev/null 2>&1 || true
  rm -rf "${DRILL_DIR}"
}
trap cleanup EXIT

# Strict mode (implied by --offsite, the production gate): PASS requires
# archive freshness, boot, login, material and certificate PDF all proven.
# Anything SKIPPED is a failure, never a pass with an asterisk.
if [[ "${OFFSITE_MODE}" == "true" ]]; then
  STRICT=true
fi
strict_fail() {
  echo "ERROR: strict drill FAILED: $1" >&2
  exit 1
}

# --- Passphrase: real one required except explicit ephemeral CI mode. ---
KEY_FILE="${BACKUP_ENCRYPTION_PASSPHRASE_FILE:-}"
if [[ -n "${KEY_FILE}" && ! -r "${KEY_FILE}" ]]; then
  echo "ERROR: BACKUP_ENCRYPTION_PASSPHRASE_FILE is configured but unreadable: ${KEY_FILE}" >&2
  echo "       The drill must prove the REAL passphrase; refusing an ephemeral substitute." >&2
  exit 1
fi
if [[ -z "${KEY_FILE}" ]]; then
  if [[ "${OFFSITE_MODE}" == "true" || -n "${ARCHIVE_ARG}" ]]; then
    echo "ERROR: --offsite/--archive drill requires the real BACKUP_ENCRYPTION_PASSPHRASE_FILE." >&2
    exit 1
  fi
  if [[ "${APP_ENV:-}" == "production" ]]; then
    echo "ERROR: production drill requires the real BACKUP_ENCRYPTION_PASSPHRASE_FILE (no ephemeral key)." >&2
    exit 1
  fi
  if [[ "${ALLOW_EPHEMERAL}" != "true" && "${APP_ENV:-}" != "test" ]]; then
    echo "ERROR: no BACKUP_ENCRYPTION_PASSPHRASE_FILE configured. Set the real passphrase file, or pass --allow-ephemeral-key for a local/CI-only drill that does NOT prove the production key." >&2
    exit 1
  fi
  KEY_FILE="${DRILL_DIR}/ephemeral.key"
  if command -v openssl >/dev/null 2>&1; then
    openssl rand -base64 32 > "${KEY_FILE}"
  else
    head -c 32 /dev/urandom | base64 > "${KEY_FILE}"
  fi
  chmod 600 "${KEY_FILE}"
  echo "[drill] WARN: ephemeral passphrase (CI/local only): this run does NOT prove the production key." >&2
fi

# --- Obtain the archive to restore. ---
ARCHIVE_PATH=""
if [[ -n "${ARCHIVE_ARG}" ]]; then
  ARCHIVE_PATH="${ARCHIVE_ARG}"
  echo "[drill] 1/6 Using existing archive ${ARCHIVE_PATH}"
elif [[ "${OFFSITE_MODE}" == "true" ]]; then
  echo "[drill] 1/6 Downloading newest offsite archive (tool=${OFFSITE_TOOL:-unset})..."
  mkdir -p "${DRILL_DIR}/offsite"
  case "${OFFSITE_TOOL:-}" in
    rclone)
      export RCLONE_CONFIG="${RCLONE_CONFIG:-/opt/inpartner-lms/.config/rclone/rclone.conf}"
      export RCLONE_CACHE_DIR="${RCLONE_CACHE_DIR:-/opt/inpartner-lms/.cache/rclone}"
      ops_validate_rclone_remote "${OFFSITE_REMOTE}" || exit 1
      newest="$(rclone lsf "${OFFSITE_REMOTE}" --include 'inpartner-lms-*.tar.enc' 2>/dev/null | grep -E '^inpartner-lms-[0-9]{8}T[0-9]{6}Z\.tar\.enc$' | sort | tail -n 1)"
      if [[ -z "${newest}" ]]; then
        echo "ERROR: no inpartner-lms-*.tar.enc archive found at offsite remote ${OFFSITE_REMOTE}" >&2
        exit 1
      fi
      rclone copy "${OFFSITE_REMOTE%/}/${newest}" "${DRILL_DIR}/offsite"
      rclone copy "${OFFSITE_REMOTE%/}/${newest}.sha256" "${DRILL_DIR}/offsite"
      ARCHIVE_PATH="${DRILL_DIR}/offsite/${newest}"
      ;;
    aws)
      export AWS_SHARED_CREDENTIALS_FILE="${AWS_SHARED_CREDENTIALS_FILE:-/opt/inpartner-lms/.aws/credentials}"
      export AWS_CONFIG_FILE="${AWS_CONFIG_FILE:-/opt/inpartner-lms/.aws/config}"
      [[ -n "${AWS_ACCESS_KEY_ID:-}" ]] && export AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY || true
      [[ -n "${AWS_SESSION_TOKEN:-}" ]] && export AWS_SESSION_TOKEN || true
      [[ -n "${AWS_PROFILE:-}" ]] && export AWS_PROFILE || true
      [[ -n "${AWS_REGION:-}" ]] && export AWS_REGION || true
      [[ -n "${AWS_DEFAULT_REGION:-}" ]] && export AWS_DEFAULT_REGION || true
      aws_args=()
      [[ -n "${AWS_ENDPOINT_URL:-}" ]] && aws_args+=(--endpoint-url "${AWS_ENDPOINT_URL}")
      ops_parse_s3_remote "${OFFSITE_REMOTE}" || exit 1
      remote_bucket="${OPS_S3_BUCKET}"
      # Paginate the listing: newest-by-LastModified over only the first
      # 1000 keys can pick a stale archive once the bucket grows.
      newest_key=""
      newest_ts=""
      continuation=""
      page=0
      while [[ ${page} -lt 100 ]]; do
        page=$((page + 1))
        list_args=(s3api list-objects-v2 --bucket "${remote_bucket}" \
          --prefix "$(ops_s3_key "inpartner-lms-")")
        if [[ -n "${continuation}" ]]; then
          list_args+=(--continuation-token "${continuation}")
        fi
        page_rows="$(aws "${aws_args[@]}" "${list_args[@]}" \
          --query "Contents[?ends_with(Key, '.tar.enc')].[LastModified,Key]" \
          --output text)"
        while IFS=$'\t' read -r ts key; do
          [[ -n "${key}" ]] || continue
          if [[ -z "${newest_ts}" || "${ts}" > "${newest_ts}" ]]; then
            newest_ts="${ts}"
            newest_key="${key}"
          fi
        done <<< "${page_rows}"
        continuation="$(aws "${aws_args[@]}" "${list_args[@]}" \
          --query "NextContinuationToken" --output text 2>/dev/null || true)"
        if [[ -z "${continuation}" || "${continuation}" == "None" ]]; then
          break
        fi
      done
      if [[ -z "${newest_key}" || "${newest_key}" == "None" ]]; then
        echo "ERROR: no archive found at ${OFFSITE_REMOTE}" >&2
        exit 1
      fi
      aws "${aws_args[@]}" s3 cp "s3://${remote_bucket}/${newest_key}" "${DRILL_DIR}/offsite/"
      aws "${aws_args[@]}" s3 cp "s3://${remote_bucket}/${newest_key}.sha256" "${DRILL_DIR}/offsite/"
      ARCHIVE_PATH="${DRILL_DIR}/offsite/$(basename "${newest_key}")"
      ;;
    *)
      echo "ERROR: --offsite requires OFFSITE_TOOL=rclone|aws in backup.env (got '${OFFSITE_TOOL:-}')." >&2
      exit 1
      ;;
  esac
  echo "[drill] Offsite archive: ${ARCHIVE_PATH}"
else
  echo "[drill] 1/6 Creating encrypted backup into ${DRILL_DIR}/backups..."
  backup_out="$(
    APP_ENV="drill" \
    INPARTNER_DRILL_BACKUP="1" \
    OFFSITE_TOOL="none" \
    OFFSITE_REMOTE="" \
    BACKUP_REQUIRE_OFFSITE="0" \
    ALERT_WEBHOOK_URL="" \
    INPARTNER_OPS_BIN="${OPS_BIN}" \
    BACKUP_FAILURE_MARKER="${DRILL_DIR}/backup-failure.marker" \
    BACKUP_ENCRYPTION_PASSPHRASE_FILE="${KEY_FILE}" \
    DATABASE_URL="${SOURCE_DSN}" \
    STORAGE_DIR="${STORAGE_DIR:-}" \
    "${SCRIPT_DIR}/backup.sh" --output-dir "${DRILL_DIR}/backups"
  )"
  printf '%s\n' "${backup_out}"
  ARCHIVE_PATH="$(printf '%s\n' "${backup_out}" | sed -n 's/^BACKUP_FILE=//p' | tail -n 1)"
  if [[ -z "${ARCHIVE_PATH}" || ! -f "${ARCHIVE_PATH}" ]]; then
    echo "ERROR: backup.sh did not produce expected archive" >&2
    exit 1
  fi
fi

# Archive metadata (also proves passphrase + AEAD + checksums up front).
verify_out="$("${OPS_BIN}" verify-archive --passphrase-file "${KEY_FILE}" --in "${ARCHIVE_PATH}")"
printf '%s\n' "${verify_out}" | sed 's/^/[drill]   /'
meta_get() { printf '%s\n' "${verify_out}" | sed -n "s/^METADATA_$1=//p" | tail -n 1; }
META_SCHEMA="$(meta_get SCHEMA_VERSION)"
META_MANIFEST="$(meta_get STORAGE_MANIFEST_SHA256)"
META_HAS_STORAGE="$(meta_get HAS_STORAGE)"
if [[ "${META_HAS_STORAGE}" != "true" ]]; then
  echo "ERROR: drill archive has_storage=${META_HAS_STORAGE:-unknown}; a full archive with storage is required to prove restore." >&2
  exit 1
fi
META_TS="$(meta_get TIMESTAMP_UTC)"
if [[ "${STRICT}" == "true" && "${OFFSITE_MODE}" == "true" ]]; then
  meta_epoch="$(ops_backup_ts_epoch "${META_TS}")"
  max_age="${DRILL_MAX_AGE_HOURS:-48}"
  if [[ ! "${meta_epoch}" =~ ^[0-9]+$ ]]; then
    strict_fail "archive timestamp_utc='${META_TS}' unparseable; freshness unproven"
  fi
  age_hours=$(( ($(date -u +%s) - meta_epoch) / 3600 ))
  echo "[drill] Archive age: ${age_hours}h (strict max ${max_age}h)"
  if [[ "${age_hours}" -gt "${max_age}" ]]; then
    strict_fail "newest offsite archive is ${age_hours}h old (max ${max_age}h): backup pipeline is stale, restore proof would be meaningless"
  fi
fi

# --- Scratch database (CREATEDB preflight with an actionable message). ---
echo "[drill] 2/6 Creating isolated scratch database ${SCRATCH_DB}..."
can_create="$(PGDATABASE=postgres psql -v ON_ERROR_STOP=1 -tAc \
  "SELECT rolcreatedb OR rolsuper FROM pg_roles WHERE rolname = current_user;" | tr -d '[:space:]')"
if [[ "${can_create}" != "t" ]]; then
  echo "ERROR: database user '${SOURCE_USER:-current}' lacks CREATEDB, needed for the scratch drill database." >&2
  echo "       Grant it (or use a dedicated drill user):  ALTER USER ${SOURCE_USER:-inpartner} CREATEDB;" >&2
  exit 1
fi
PGDATABASE=postgres psql -v ON_ERROR_STOP=1 -c "CREATE DATABASE ${SCRATCH_DB};" >/dev/null

# Scratch DSN for restore.sh (confirmation binds host:port/db). Password is
# carried inside the DSN variable only; restore.sh moves it to PG* env.
scratch_dsn() {
  # Reuse the source DSN authority by swapping the db name in the path.
  local base="${SOURCE_DSN%%\?*}" query=""
  [[ "${SOURCE_DSN}" == *\?* ]] && query="?${SOURCE_DSN#*\?}"
  printf '%s/%s%s' "${base%/*}" "${SCRATCH_DB}" "${query}"
}
SCRATCH_DSN="$(scratch_dsn)"
SCRATCH_TARGET="${SOURCE_HOST:-127.0.0.1}:${SOURCE_PORT}/${SCRATCH_DB}"

echo "[drill] 3/6 Restoring archive into scratch database and staging storage..."
RESTORED_STORAGE="${DRILL_DIR}/restored_storage"
DRILL_ALLOW_SKIP_AUDIT=true
if [[ "${APP_ENV:-}" == "production" ]]; then
  DRILL_ALLOW_SKIP_AUDIT=false
fi
INPARTNER_RESTORE_ALLOW_SKIP_AUDIT="${DRILL_ALLOW_SKIP_AUDIT}" \
  INPARTNER_RESTORE_DATABASE_URL="${SCRATCH_DSN}" "${SCRIPT_DIR}/restore.sh" \
  --archive "${ARCHIVE_PATH}" \
  --passphrase-file "${KEY_FILE}" \
  --confirm-target "${SCRATCH_TARGET}" \
  --storage-dir "${RESTORED_STORAGE}" \
  --pre-restore-backup-dir "${DRILL_DIR}/pre-restore"

# Point PG* at the scratch DB for verification queries.
export PGDATABASE="${SCRATCH_DB}"
[[ -n "${SRC_PGHOST}" ]] && export PGHOST="${SRC_PGHOST}" || true
[[ -n "${SRC_PGPORT}" ]] && export PGPORT="${SRC_PGPORT}" || true
[[ -n "${SRC_PGUSER}" ]] && export PGUSER="${SRC_PGUSER}" || true
[[ -n "${SRC_PGPASSWORD}" ]] && export PGPASSWORD="${SRC_PGPASSWORD}" || true
[[ -n "${SRC_PGSSLMODE}" ]] && export PGSSLMODE="${SRC_PGSSLMODE}" || true

echo "[drill] 4/6 Verifying row counts, schema version, storage manifest, material & PDF..."
if [[ "${OFFSITE_MODE}" != "true" && -z "${ARCHIVE_ARG}" ]]; then
  tables=(roles system_settings users courses enrollments assessments certificates audit_logs)
  for tbl in "${tables[@]}"; do
    src_cnt="$(PGDATABASE="${SOURCE_DB}" psql -v ON_ERROR_STOP=1 -tAc "SELECT COUNT(*) FROM ${tbl};" | tr -d '[:space:]')"
    dst_cnt="$(psql -v ON_ERROR_STOP=1 -tAc "SELECT COUNT(*) FROM ${tbl};" | tr -d '[:space:]')"
    if [[ "${src_cnt}" != "${dst_cnt}" ]]; then
      echo "ERROR: row count mismatch on table ${tbl}: source=${src_cnt} restored=${dst_cnt}" >&2
      exit 1
    fi
    echo "  - ${tbl}: ${dst_cnt} rows (match)"
  done
else
  echo "  - row counts: source comparison skipped for offsite/archive mode (archive is a point-in-time snapshot)"
fi

scratch_schema="$(psql -v ON_ERROR_STOP=1 -tAc "SELECT COALESCE(MAX(version_id),0) FROM goose_db_version WHERE is_applied;" | tr -d '[:space:]')"
echo "  - schema version: scratch=${scratch_schema} archive_metadata=${META_SCHEMA:-unknown}"
if [[ -n "${META_SCHEMA}" && "${META_SCHEMA}" != "unknown" && "${scratch_schema}" != "${META_SCHEMA}" ]]; then
  echo "ERROR: schema version mismatch: scratch=${scratch_schema} archive metadata=${META_SCHEMA}" >&2
  exit 1
fi

restored_manifest_out="$("${OPS_BIN}" manifest --dir "${RESTORED_STORAGE}")"
restored_manifest="$(printf '%s\n' "${restored_manifest_out}" | sed -n 's/^MANIFEST_SHA256=//p')"
restored_files="$(printf '%s\n' "${restored_manifest_out}" | sed -n 's/^FILES=//p')"
echo "  - storage: ${restored_files} files, manifest ${restored_manifest}"
if [[ -n "${META_MANIFEST}" && "${META_MANIFEST}" != "none" && "${restored_manifest}" != "${META_MANIFEST}" ]]; then
  echo "ERROR: restored storage manifest != archive metadata manifest" >&2
  exit 1
fi
if [[ "${OFFSITE_MODE}" != "true" && -z "${ARCHIVE_ARG}" && -n "${STORAGE_DIR:-}" && -d "${STORAGE_DIR}" ]]; then
  source_manifest="$("${OPS_BIN}" manifest --dir "${STORAGE_DIR}" | sed -n 's/^MANIFEST_SHA256=//p')"
  if [[ "${source_manifest}" != "${restored_manifest}" ]]; then
    echo "ERROR: restored storage manifest != source storage manifest" >&2
    exit 1
  fi
  echo "  - storage manifest matches source exactly"
fi

# Material + certificate PDF existence from restored DB rows.
material_key="$(psql -v ON_ERROR_STOP=1 -tAc "SELECT storage_key FROM lesson_materials ORDER BY id LIMIT 1;" | tr -d '[:space:]')"
case "${material_key}" in
  *..*|/*) echo "ERROR: material storage_key escapes storage: ${material_key}" >&2; exit 1 ;;
esac
if [[ -n "${material_key}" ]]; then
  if [[ ! -f "${RESTORED_STORAGE}/${material_key}" ]]; then
    echo "ERROR: material file missing in restored storage: ${material_key}" >&2
    exit 1
  fi
  echo "  - material file present: ${material_key}"
elif [[ "${STRICT}" == "true" ]]; then
  strict_fail "no lesson_materials rows: material restore unproven (seed a material or run non-strict locally)"
else
  echo "  - material file: no lesson_materials rows (skipped)"
fi
pdf_key="$(psql -v ON_ERROR_STOP=1 -tAc "SELECT pdf_storage_key FROM certificates WHERE pdf_storage_key <> '' ORDER BY id LIMIT 1;" 2>/dev/null | tr -d '[:space:]' || true)"
if [[ -n "${pdf_key}" ]]; then
  if [[ ! -f "${RESTORED_STORAGE}/${pdf_key}" ]]; then
    echo "ERROR: certificate PDF missing in restored storage: ${pdf_key}" >&2
    exit 1
  fi
  if [[ "$(head -c 4 "${RESTORED_STORAGE}/${pdf_key}")" != "%PDF" ]]; then
    echo "ERROR: certificate file is not a PDF: ${pdf_key}" >&2
    exit 1
  fi
  echo "  - certificate PDF present and valid: ${pdf_key}"
elif [[ "${STRICT}" == "true" ]]; then
  strict_fail "no rendered certificate PDFs in archive: PDF restore unproven"
else
  echo "  - certificate PDF: no rendered PDFs in archive (skipped)"
fi

# --- Boot the application against scratch + login smoke. ---
echo "[drill] 5/6 Booting application against scratch database..."
SERVER_BIN="${SERVER_BIN_ARG}"
if [[ -z "${SERVER_BIN}" ]]; then
  SERVER_BIN="$(ops_find_binary server "${SCRIPT_DIR}" || true)"
fi
BOOT_RESULT="SKIPPED (no server binary found; pass --server-bin)"
LOGIN_RESULT="SKIPPED (boot skipped)"
# Bring the scratch schema up to the server binary's expectation before
# boot, exactly like a real restore of an older archive; deep /healthz
# refuses a mismatched schema.
MIGRATE_BIN="$(ops_find_binary migrate "${SCRIPT_DIR}" || true)"
if [[ -n "${MIGRATE_BIN}" && -x "${MIGRATE_BIN}" ]]; then
  echo "[drill] Migrating scratch schema up with ${MIGRATE_BIN}..."
  DATABASE_URL="${SCRATCH_DSN}" APP_ENV="test" "${MIGRATE_BIN}" up >/dev/null
  DATABASE_URL="${SCRATCH_DSN}" APP_ENV="test" "${MIGRATE_BIN}" compat
elif [[ "${STRICT}" == "true" ]]; then
  strict_fail "no migrate binary found; schema compatibility unproven (install the full release)"
fi
if [[ "${STRICT}" == "true" && ( -z "${SERVER_BIN}" || ! -x "${SERVER_BIN}" ) ]]; then
  strict_fail "no server binary; boot unproven (pass --server-bin)"
fi
if [[ "${STRICT}" == "true" && ( -z "${DRILL_LOGIN_EMAIL:-}" || -z "${DRILL_LOGIN_PASSWORD:-}" ) ]]; then
  strict_fail "DRILL_LOGIN_EMAIL/DRILL_LOGIN_PASSWORD not set; login unproven"
fi
if [[ -n "${SERVER_BIN}" && -x "${SERVER_BIN}" ]]; then
  DRILL_PORT="${INPARTNER_DRILL_PORT:-18099}"
  APP_ENV="test" \
  APP_ADDR="127.0.0.1:${DRILL_PORT}" \
  APP_BASE_URL="http://127.0.0.1:${DRILL_PORT}" \
  APP_TIMEZONE="${APP_TIMEZONE:-Asia/Jakarta}" \
  APP_VERSION="drill" \
  DATABASE_URL="${SCRATCH_DSN}" \
  STORAGE_DIR="${RESTORED_STORAGE}" \
  SESSION_COOKIE_NAME="inpartner_session" \
  API_DOCS_ENABLED="false" \
    "${SERVER_BIN}" > "${DRILL_DIR}/server.log" 2>&1 &
  SERVER_PID=$!
  if body="$(ops_health_check "http://127.0.0.1:${DRILL_PORT}/healthz" "drill" 30 1)"; then
    BOOT_RESULT="PASS (${body})"
    echo "  - boot + healthz: ${BOOT_RESULT}"
    if [[ -n "${DRILL_LOGIN_EMAIL:-}" && -n "${DRILL_LOGIN_PASSWORD:-}" ]]; then
      echo "[drill] 6/6 Login smoke test..."
      cookie_jar="${DRILL_DIR}/cookies.txt"
      login_page="$(curl -fsS -c "${cookie_jar}" "http://127.0.0.1:${DRILL_PORT}/login")"
      csrf="$(printf '%s' "${login_page}" | sed -n 's/.*name="csrf_token" value="\([^"]*\)".*/\1/p' | head -n 1)"
      if [[ -z "${csrf}" ]]; then
        echo "ERROR: could not extract CSRF token from login page" >&2
        exit 1
      fi
      # Credentials via stdin config? curl form fields would land in argv;
      # use --data-urlencode with @file for the password field value.
      printf '%s' "${DRILL_LOGIN_PASSWORD}" > "${DRILL_DIR}/login-password"
      chmod 600 "${DRILL_DIR}/login-password"
      http_code="$(curl -sS -o /dev/null -w '%{http_code}' -b "${cookie_jar}" -c "${cookie_jar}" \
        --data-urlencode "csrf_token=${csrf}" \
        --data-urlencode "email=${DRILL_LOGIN_EMAIL}" \
        --data-urlencode "password@${DRILL_DIR}/login-password" \
        "http://127.0.0.1:${DRILL_PORT}/login")"
      rm -f "${DRILL_DIR}/login-password"
      if [[ "${http_code}" == "303" || "${http_code}" == "302" ]]; then
        LOGIN_RESULT="PASS (HTTP ${http_code} redirect after login)"
        echo "  - login: ${LOGIN_RESULT}"
      else
        echo "ERROR: login smoke failed with HTTP ${http_code} (check DRILL_LOGIN_* credentials)" >&2
        exit 1
      fi
    else
      LOGIN_RESULT="SKIPPED (DRILL_LOGIN_EMAIL/DRILL_LOGIN_PASSWORD not set)"
      echo "[drill] 6/6 Login smoke: ${LOGIN_RESULT}"
    fi
  else
    echo "ERROR: application failed to boot/health-check against scratch DB. Server log:" >&2
    tail -n 30 "${DRILL_DIR}/server.log" >&2 || true
    exit 1
  fi
else
  echo "  - boot: ${BOOT_RESULT}"
  echo "[drill] 6/6 Login smoke: ${LOGIN_RESULT}"
fi

echo "[PASS] Restore drill verified: archive AEAD+checksums, DB restore, storage manifest, schema ${scratch_schema}."
echo "[PASS] boot: ${BOOT_RESULT}"
echo "[PASS] login: ${LOGIN_RESULT}"
if [[ "${STRICT}" == "true" ]]; then
  echo "[PASS] strict mode: freshness/boot/login/material/PDF all proven."
else
  echo "[drill] NOTE: non-strict drill; SKIPPED items above are unproven. Production gate is --offsite (strict)."
fi
if [[ "${OFFSITE_MODE}" == "true" ]]; then
  echo "[PASS] offsite archive + real passphrase + credentials proven."
  if [[ -n "${BACKUP_LOCAL_DIR:-}" && -d "${BACKUP_LOCAL_DIR}" ]]; then
    printf 'timestamp_utc=%s\nmode=offsite\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
      | ops_atomic_write "${BACKUP_LOCAL_DIR}/.last-offsite-drill-success" 644 2>/dev/null || true
  fi
fi
