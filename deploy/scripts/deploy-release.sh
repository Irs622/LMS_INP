#!/usr/bin/env bash
set -euo pipefail

# INPARTNER LMS — Atomic Release Deployment Script
# Usage:
#   deploy-release.sh <version> <artifact_dir> [--skip-backup]
#
# Flow (serialized by the shared ops flock):
#   full pre-deploy snapshot (DB + storage, NOT --db-only) -> verify its
#   metadata (mode=full, has_storage=true, sidecar) -> install release
#   (server, migrate, seed, ops + VERSION file) -> STOP app -> migrate up
#   -> switch symlink -> start app -> health check that must report the
#   NEW version identity, not just any "ok".
# Migrations never run while the old binary serves traffic. If migrate
# fails, the old release is restarted untouched. A failed health check
# does NOT auto-rollback anything, and in particular never auto-rolls-back
# the schema; the error names the previous version, schema versions, and
# the exact manual rollback command.
#
# Path overrides (tests / non-standard layouts):
#   INPARTNER_APP_ROOT, INPARTNER_ENV_FILE, INPARTNER_MIGRATE_ENV,
#   INPARTNER_BACKUP_ENV, INPARTNER_SERVICE_NAME, INPARTNER_HEALTH_URL,
#   INPARTNER_HEALTH_ATTEMPTS, INPARTNER_HEALTH_INTERVAL,
#   INPARTNER_PRE_DEPLOY_BACKUP_DIR, INPARTNER_OPS_BIN

if [[ $# -lt 2 ]]; then
  echo "Usage: $0 <version> <artifact_dir> [--skip-backup]" >&2
  exit 1
fi

VERSION="$1"
ARTIFACT_DIR="$2"
SKIP_BACKUP=false
RETRY=false
ALLOW_UNSTAMPED=false
shift 2
while [[ $# -gt 0 ]]; do
  case "$1" in
    --skip-backup) SKIP_BACKUP=true; shift ;;
    --retry) RETRY=true; shift ;;
    --allow-unstamped) ALLOW_UNSTAMPED=true; shift ;;
    *) echo "ERROR: unknown argument: $1" >&2; exit 1 ;;
  esac
done

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
if [[ ! -r "${SCRIPT_DIR}/env-lib.sh" ]]; then
  echo "ERROR: env-lib.sh not found next to deploy-release.sh (${SCRIPT_DIR})" >&2
  exit 1
fi
# shellcheck disable=SC1091
source "${SCRIPT_DIR}/env-lib.sh"

APP_ROOT="${INPARTNER_APP_ROOT:-/opt/inpartner-lms}"
RELEASES_DIR="${APP_ROOT}/releases"
RELEASE_DIR="${RELEASES_DIR}/${VERSION}"
CURRENT_LINK="${APP_ROOT}/current"
PREV_FILE="${APP_ROOT}/.previous_release"
PREV_SCHEMA_FILE="${APP_ROOT}/.previous_schema"
ENV_FILE="${INPARTNER_ENV_FILE:-/etc/inpartner-lms/env}"
MIGRATE_ENV_FILE="${INPARTNER_MIGRATE_ENV:-/etc/inpartner-lms/migrate.env}"
BACKUP_ENV="${INPARTNER_BACKUP_ENV:-/etc/inpartner-lms/backup.env}"
SERVICE_NAME="${INPARTNER_SERVICE_NAME:-inpartner-lms.service}"
HEALTH_URL="${INPARTNER_HEALTH_URL:-http://127.0.0.1:8080/healthz}"
HEALTH_ATTEMPTS="${INPARTNER_HEALTH_ATTEMPTS:-15}"
HEALTH_INTERVAL="${INPARTNER_HEALTH_INTERVAL:-1}"
PRE_DEPLOY_BACKUP_DIR="${INPARTNER_PRE_DEPLOY_BACKUP_DIR:-/var/backups/inpartner-lms/pre-deploy}"
BACKUP_SCRIPT="${APP_ROOT}/scripts/backup.sh"
if [[ ! -x "${BACKUP_SCRIPT}" && -x "${SCRIPT_DIR}/backup.sh" ]]; then
  BACKUP_SCRIPT="${SCRIPT_DIR}/backup.sh"
fi

if [[ -z "${VERSION}" || "${VERSION}" == *"/"* || "${VERSION}" == *".."* || "${VERSION}" == *" "* ]]; then
  echo "ERROR: invalid version string: ${VERSION}" >&2
  exit 1
fi
for bin in server migrate seed ops; do
  if [[ ! -f "${ARTIFACT_DIR}/${bin}" ]]; then
    echo "ERROR: missing artifact binary: ${ARTIFACT_DIR}/${bin} (build the full release: make build-linux)" >&2
    exit 1
  fi
done
if [[ ! -r "${ENV_FILE}" ]]; then
  echo "ERROR: missing production env file: ${ENV_FILE}" >&2
  exit 1
fi

mkdir -p "${APP_ROOT}" "${RELEASES_DIR}"
ops_acquire_lock "${APP_ROOT}/.ops.lock" "${INPARTNER_OPS_LOCK_WAIT:-30}" || exit 1

PREV_VERSION="none"
if [[ -L "${CURRENT_LINK}" ]]; then
  PREV_VERSION="$(basename "$(readlink "${CURRENT_LINK}")")"
fi
if [[ "${PREV_VERSION}" == "${VERSION}" && "${RETRY}" != "true" ]]; then
  echo "ERROR: ${VERSION} is already the current release; refusing to redeploy over itself. Pass --retry to re-run migrate+restart+health for this exact release (e.g. after a failed health check)." >&2
  exit 1
fi
if [[ "${RETRY}" == "true" && "${PREV_VERSION}" != "${VERSION}" && ! -d "${RELEASE_DIR}" ]]; then
  echo "[deploy] --retry given but ${VERSION} is neither current nor installed; proceeding as a fresh deploy."
fi
echo "[deploy] Deploying ${VERSION} (previous version: ${PREV_VERSION}, retry: ${RETRY})."

# Artifact identity from the binaries themselves: a stamped artifact whose
# stamp disagrees with the requested version is a mislabeled release.
for bin in server ops; do
  stamp="$(ops_binary_version "${ARTIFACT_DIR}/${bin}")"
  if [[ -n "${stamp}" && "${stamp}" != "dev" && "${stamp}" != "${VERSION}" ]]; then
    echo "ERROR: artifact ${bin} stamp is '${stamp}', not '${VERSION}'. Rebuild with: make build-linux VERSION=${VERSION}. Nothing changed." >&2
    exit 1
  fi
  if [[ -z "${stamp}" || "${stamp}" == "dev" ]]; then
    if [[ "${ALLOW_UNSTAMPED}" == "true" ]]; then
      echo "[deploy] WARN: artifact ${bin} is unstamped (dev); allowed via --allow-unstamped." >&2
    else
      echo "ERROR: artifact ${bin} is unstamped (dev). Rebuild with: make build-linux VERSION=${VERSION} (or pass --allow-unstamped for non-production drills)." >&2
      exit 1
    fi
  fi
done
if [[ -r "${ARTIFACT_DIR}/SHA256SUMS" ]]; then
  if command -v sha256sum >/dev/null 2>&1; then
    (cd "${ARTIFACT_DIR}" && sha256sum -c --ignore-missing SHA256SUMS) || {
      echo "ERROR: artifact checksum verification failed against ${ARTIFACT_DIR}/SHA256SUMS. Nothing changed." >&2
      exit 1
    }
  elif command -v shasum >/dev/null 2>&1; then
    (cd "${ARTIFACT_DIR}" && shasum -a 256 -c SHA256SUMS) || {
      echo "ERROR: artifact checksum verification failed against ${ARTIFACT_DIR}/SHA256SUMS. Nothing changed." >&2
      exit 1
    }
  fi
  echo "[deploy] Artifact checksums verified against SHA256SUMS."
fi
ARTIFACT_EXPECTED_SCHEMA="$(ops_expected_schema "${ARTIFACT_DIR}/migrate")"

APP_ENV_VARS=(
  APP_ADDR APP_BASE_URL APP_ENV APP_TIMEZONE APP_VERSION DATABASE_URL LOG_LEVEL
  SESSION_COOKIE_NAME SESSION_TTL_HOURS SESSION_IDLE_TIMEOUT_MINUTES
  API_DOCS_ENABLED STORAGE_DIR TRUSTED_PROXIES
)

schema_version_of() {
  # $1 = migrate binary; prints version or "unknown". Uses MIGRATE_DATABASE_URL.
  local out=""
  out="$(DATABASE_URL="${MIGRATE_DATABASE_URL}" "$1" version 2>/dev/null | sed -n 's/^SCHEMA_VERSION=//p' | tail -n 1)" || true
  if [[ "${out}" =~ ^[0-9]+$ ]]; then
    printf '%s' "${out}"
  else
    printf 'unknown'
  fi
}

# Full snapshot first: if the backup (including its offsite policy) fails,
# nothing about the release has changed yet. Its metadata is then verified:
# a snapshot that is not mode=full with storage does not authorize deploy.
PRE_DEPLOY_BACKUP_FILE=""
if [[ "${SKIP_BACKUP}" != "true" ]]; then
  if [[ -r "${BACKUP_ENV}" && -x "${BACKUP_SCRIPT}" ]]; then
    echo "[deploy] Taking FULL pre-deploy snapshot (database + storage)..."
    backup_out="$(INPARTNER_OPS_LOCK_HELD=1 "${BACKUP_SCRIPT}" --output-dir "${PRE_DEPLOY_BACKUP_DIR}" --env-file "${BACKUP_ENV}")"
    printf '%s\n' "${backup_out}"
    PRE_DEPLOY_BACKUP_FILE="$(printf '%s\n' "${backup_out}" | sed -n 's/^BACKUP_FILE=//p' | tail -n 1)"
    if [[ -z "${PRE_DEPLOY_BACKUP_FILE}" || ! -f "${PRE_DEPLOY_BACKUP_FILE}" ]]; then
      echo "ERROR: pre-deploy backup did not report a usable BACKUP_FILE; deploy aborted, nothing changed." >&2
      exit 1
    fi
    ops_verify_sidecar "${PRE_DEPLOY_BACKUP_FILE}" || {
      echo "ERROR: pre-deploy backup checksum verification failed; deploy aborted, nothing changed." >&2
      exit 1
    }
    # Verify metadata inside the encrypted archive with the backup passphrase.
    load_env_file "${BACKUP_ENV}" BACKUP_ENCRYPTION_PASSPHRASE_FILE
    OPS_BIN="$(ops_require_binary ops "${SCRIPT_DIR}")" || exit 1
    if [[ -z "${BACKUP_ENCRYPTION_PASSPHRASE_FILE:-}" || ! -r "${BACKUP_ENCRYPTION_PASSPHRASE_FILE}" ]]; then
      echo "ERROR: cannot verify pre-deploy backup metadata: BACKUP_ENCRYPTION_PASSPHRASE_FILE unreadable; deploy aborted." >&2
      exit 1
    fi
    verify_out="$("${OPS_BIN}" verify-archive \
      --passphrase-file "${BACKUP_ENCRYPTION_PASSPHRASE_FILE}" \
      --in "${PRE_DEPLOY_BACKUP_FILE}")"
    for expect in "METADATA_MODE=full" "METADATA_HAS_STORAGE=true"; do
      if ! printf '%s\n' "${verify_out}" | grep -Fxq "${expect}"; then
        echo "ERROR: pre-deploy backup metadata check failed (expected ${expect}); deploy aborted, nothing changed." >&2
        printf '%s\n' "${verify_out}" >&2
        exit 1
      fi
    done
    echo "[deploy] Pre-deploy snapshot verified: ${PRE_DEPLOY_BACKUP_FILE} (mode=full, has_storage=true)."
  else
    echo "ERROR: pre-deploy backup config missing (${BACKUP_ENV} / ${BACKUP_SCRIPT}); pass --skip-backup only if a full backup was taken manually." >&2
    exit 1
  fi
else
  echo "[deploy] WARN: --skip-backup given; no pre-deploy snapshot taken." >&2
fi

if [[ -d "${RELEASE_DIR}" ]]; then
  # Retry/resume: an existing release dir is reused only when every binary
  # is byte-identical to the artifact. Releases are immutable; a differing
  # artifact under the same version is refused, never overwritten in place.
  identical=true
  for bin in server migrate seed ops; do
    if [[ ! -f "${RELEASE_DIR}/${bin}" ]] \
        || [[ "$(ops_sha256_file "${RELEASE_DIR}/${bin}")" != "$(ops_sha256_file "${ARTIFACT_DIR}/${bin}")" ]]; then
      identical=false
    fi
  done
  if [[ "${identical}" != "true" ]]; then
    echo "ERROR: release directory ${RELEASE_DIR} already exists with DIFFERENT binaries. Releases are immutable: deploy under a new version. Nothing changed." >&2
    exit 1
  fi
  echo "[deploy] Release ${VERSION} already installed with identical binaries; reusing (retry/resume)."
else
  echo "[deploy] Installing binaries to ${RELEASE_DIR}..."
  tmp_release="${RELEASES_DIR}/.tmp-${VERSION}.$$"
  rm -rf "${tmp_release}"
  mkdir -p "${tmp_release}"
  for bin in server migrate seed ops; do
    install -m 0750 "${ARTIFACT_DIR}/${bin}" "${tmp_release}/${bin}"
  done
  printf '%s\n' "${VERSION}" > "${tmp_release}/VERSION"
  chmod 0640 "${tmp_release}/VERSION"
  if ! ops_chown_app -r "${tmp_release}"; then
    rm -rf "${tmp_release}"
    echo "ERROR: could not chown release to ${INPARTNER_APP_USER:-inpartner-lms}; aborting before activation." >&2
    exit 1
  fi
  mv "${tmp_release}" "${RELEASE_DIR}"
  ops_fsync_dir "${RELEASES_DIR}"
fi

load_env_file "${ENV_FILE}" "${APP_ENV_VARS[@]}"
MIGRATE_DATABASE_URL=""
if [[ -r "${MIGRATE_ENV_FILE}" ]]; then
  mig_mode="$(stat -c '%a' "${MIGRATE_ENV_FILE}" 2>/dev/null || stat -f '%Lp' "${MIGRATE_ENV_FILE}" 2>/dev/null || echo "")"
  if [[ -n "${mig_mode}" && "${mig_mode}" != "600" && "${mig_mode}" != "400" ]]; then
    if [[ "${APP_ENV:-}" == "production" ]]; then
      echo "ERROR: migrate env file ${MIGRATE_ENV_FILE} has unsafe permissions (${mig_mode}); require 0600 or 0400 root:root in production. Nothing changed." >&2
      exit 1
    fi
    echo "[deploy] WARN: migrate env file permissions (${mig_mode}) should be 600 or 400: ${MIGRATE_ENV_FILE}" >&2
  fi
  MIGRATE_DATABASE_URL="$(ops_env_file_get "${MIGRATE_ENV_FILE}" DATABASE_URL)"
  if [[ -z "${MIGRATE_DATABASE_URL}" ]]; then
    echo "ERROR: DATABASE_URL is missing in migrate env file ${MIGRATE_ENV_FILE}. Nothing changed." >&2
    exit 1
  fi
elif [[ "${APP_ENV:-}" == "production" ]]; then
  echo "ERROR: missing migrate env file: ${MIGRATE_ENV_FILE} (required in production so the app env stays least-privilege inpartner_app). Create ${MIGRATE_ENV_FILE} (0600 root:root) from deploy/env/migrate.env.example. Nothing changed." >&2
  exit 1
else
  echo "[deploy] WARN: ${MIGRATE_ENV_FILE} not found; falling back to DATABASE_URL from ${ENV_FILE} (non-production only)." >&2
  MIGRATE_DATABASE_URL="${DATABASE_URL:-}"
fi
SCHEMA_BEFORE="unknown"
if [[ "${PREV_VERSION}" != "none" && -x "${CURRENT_LINK}/migrate" ]]; then
  SCHEMA_BEFORE="$(schema_version_of "${CURRENT_LINK}/migrate")"
fi
echo "[deploy] Schema version before deploy: ${SCHEMA_BEFORE}"

# Stop the app before migrating: the old binary must not serve traffic
# against a half-migrated schema.
SERVICE_WAS_ACTIVE=false
if command -v systemctl >/dev/null 2>&1 && systemctl is-active --quiet "${SERVICE_NAME}" 2>/dev/null; then
  SERVICE_WAS_ACTIVE=true
  echo "[deploy] Stopping ${SERVICE_NAME} for migration..."
  systemctl stop "${SERVICE_NAME}" || true
  for _ in 1 2 3 4 5; do
    systemctl is-active --quiet "${SERVICE_NAME}" 2>/dev/null || break
    sleep 1
  done
  if systemctl is-active --quiet "${SERVICE_NAME}" 2>/dev/null; then
    echo "ERROR: ${SERVICE_NAME} is still active; refusing to migrate under a live app. Nothing was migrated or switched." >&2
    exit 1
  fi
fi

echo "[deploy] Running Goose migrations (migrate up) with the app stopped..."
if ! DATABASE_URL="${MIGRATE_DATABASE_URL}" "${RELEASE_DIR}/migrate" up; then
  SCHEMA_NOW="$(schema_version_of "${RELEASE_DIR}/migrate" || true)"
  echo "ERROR: migrate up failed for ${VERSION}." >&2
  echo "       The current symlink still points at ${PREV_VERSION}; the new release was NOT activated." >&2
  echo "       Schema before deploy: ${SCHEMA_BEFORE}; live schema now: ${SCHEMA_NOW:-unknown}." >&2
  if [[ "${SERVICE_WAS_ACTIVE}" == "true" ]]; then
    if [[ -n "${SCHEMA_NOW}" && "${SCHEMA_NOW}" == "${SCHEMA_BEFORE}" ]]; then
      echo "[deploy] Live schema still matches ${PREV_VERSION} (${SCHEMA_BEFORE}); restarting previous release..." >&2
      systemctl start "${SERVICE_NAME}" || true
    else
      echo "CRITICAL: partial migration detected (live schema=${SCHEMA_NOW:-unknown}, expected=${SCHEMA_BEFORE})." >&2
      echo "          Keeping ${SERVICE_NAME} STOPPED so the old binary does not serve traffic on an incompatible schema." >&2
      echo "          Recover by fixing and rolling forward to ${VERSION}, or restoring the pre-deploy backup." >&2
      if [[ -x "${SCRIPT_DIR}/alert.sh" ]]; then
        "${SCRIPT_DIR}/alert.sh" --env-file "${BACKUP_ENV}" --event partial_migration --unit "${SERVICE_NAME}" || true
      fi
    fi
  fi
  exit 1
fi
SCHEMA_AFTER="$(schema_version_of "${RELEASE_DIR}/migrate")"
echo "[deploy] Schema version after migrate up: ${SCHEMA_AFTER}"
if [[ -n "${ARTIFACT_EXPECTED_SCHEMA}" && "${SCHEMA_AFTER}" != "${ARTIFACT_EXPECTED_SCHEMA}" ]]; then
  echo "ERROR: schema after migrate (${SCHEMA_AFTER}) != artifact expected schema (${ARTIFACT_EXPECTED_SCHEMA}). Refusing to activate an incompatible release." >&2
  if [[ "${SERVICE_WAS_ACTIVE}" == "true" ]]; then
    if [[ "${SCHEMA_AFTER}" == "${SCHEMA_BEFORE}" ]]; then
      echo "[deploy] Live schema still matches ${PREV_VERSION} (${SCHEMA_BEFORE}); restarting previous release..." >&2
      systemctl start "${SERVICE_NAME}" || true
    else
      echo "CRITICAL: live schema (${SCHEMA_AFTER}) matches neither ${PREV_VERSION} (${SCHEMA_BEFORE}) nor ${VERSION} (${ARTIFACT_EXPECTED_SCHEMA})." >&2
      echo "          Keeping ${SERVICE_NAME} STOPPED. Recover by rolling forward or restoring the pre-deploy backup." >&2
      if [[ -x "${SCRIPT_DIR}/alert.sh" ]]; then
        "${SCRIPT_DIR}/alert.sh" --env-file "${BACKUP_ENV}" --event partial_migration --unit "${SERVICE_NAME}" || true
      fi
    fi
  fi
  exit 1
fi

if [[ "${PREV_VERSION}" != "none" && "${PREV_VERSION}" != "${VERSION}" ]]; then
  printf '%s\n' "${PREV_VERSION}" | ops_atomic_write "${PREV_FILE}" 640
  printf '%s\n' "${SCHEMA_BEFORE}" | ops_atomic_write "${PREV_SCHEMA_FILE}" 640
fi

echo "[deploy] Switching current symlink -> ${RELEASE_DIR}"
ln -sfn "${RELEASE_DIR}" "${CURRENT_LINK}"

echo "[deploy] Starting ${SERVICE_NAME}..."
systemctl restart "${SERVICE_NAME}"

echo "[deploy] Waiting for health check at ${HEALTH_URL} (must report version ${VERSION})..."
if body="$(ops_health_check "${HEALTH_URL}" "${VERSION}" "${HEALTH_ATTEMPTS}" "${HEALTH_INTERVAL}")"; then
  echo "[deploy] Release ${VERSION} is healthy and live: ${body}"
  echo "[deploy] Schema ${SCHEMA_BEFORE} -> ${SCHEMA_AFTER}; previous release ${PREV_VERSION} recorded."
  exit 0
fi

echo "ERROR: health check failed after deploying ${VERSION} and restarting ${SERVICE_NAME}." >&2
echo "       (Health requires status ok AND version=${VERSION}; an old binary still answering also fails this check.)" >&2
journalctl -u "${SERVICE_NAME}" -n 30 --no-pager >&2 || true
echo "       Previous version: ${PREV_VERSION} (schema before: ${SCHEMA_BEFORE}, after: ${SCHEMA_AFTER})" >&2
echo "       The schema was migrated up and is NOT automatically rolled back." >&2
if [[ "${SCHEMA_BEFORE}" != "unknown" && "${SCHEMA_AFTER}" != "unknown" && "${SCHEMA_BEFORE}" != "${SCHEMA_AFTER}" ]]; then
  # rollback.sh wants a full backup of the CURRENT schema; the pre-deploy
  # snapshot holds the old one, so it would be refused.
  echo "       ${PREV_VERSION} cannot run on schema ${SCHEMA_AFTER}, so rolling back also moves the schema down." >&2
  echo "       Prefer fixing the cause and running this deploy again with --retry. To roll back:" >&2
  echo "       1. Take a NEW full backup (the pre-deploy snapshot has schema ${SCHEMA_BEFORE} and is refused):" >&2
  echo "         ${BACKUP_SCRIPT} --output-dir ${PRE_DEPLOY_BACKUP_DIR} --env-file ${BACKUP_ENV}" >&2
  echo "       2. Run this with the BACKUP_FILE and BACKUP_SHA256 it prints, keeping the quotes:" >&2
  echo "         ${APP_ROOT}/scripts/rollback.sh ${PREV_VERSION} --migrate-down \\" >&2
  echo "         --schema-from ${SCHEMA_AFTER} --schema-to ${SCHEMA_BEFORE} --backup-file '<BACKUP_FILE>' \\" >&2
  echo "         --confirm-schema-rollback '${PREV_VERSION}:${SCHEMA_AFTER}->${SCHEMA_BEFORE}:<first 12 characters of BACKUP_SHA256>'" >&2
else
  echo "       Roll back the application manually with:" >&2
  echo "         ${APP_ROOT}/scripts/rollback.sh ${PREV_VERSION}" >&2
fi
exit 1
