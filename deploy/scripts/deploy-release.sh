#!/usr/bin/env bash
set -euo pipefail

# INPARTNER LMS — Atomic Release Deployment Script
# Usage:
#   deploy-release.sh <version> <artifact_dir> [--skip-backup]
#
# Flow: full pre-deploy snapshot (DB + storage, NOT --db-only) -> install
# release -> migrate up -> switch symlink -> restart -> health check.
# A failed health check does NOT auto-rollback anything, and in particular
# never auto-rolls-back the schema; the error message names the previous
# version and the manual rollback command.
#
# Path overrides (tests / non-standard layouts):
#   INPARTNER_APP_ROOT, INPARTNER_ENV_FILE, INPARTNER_BACKUP_ENV,
#   INPARTNER_SERVICE_NAME, INPARTNER_HEALTH_URL,
#   INPARTNER_HEALTH_ATTEMPTS, INPARTNER_HEALTH_INTERVAL,
#   INPARTNER_PRE_DEPLOY_BACKUP_DIR

if [[ $# -lt 2 ]]; then
  echo "Usage: $0 <version> <artifact_dir> [--skip-backup]" >&2
  exit 1
fi

VERSION="$1"
ARTIFACT_DIR="$2"
SKIP_BACKUP=false
if [[ "${3:-}" == "--skip-backup" ]]; then
  SKIP_BACKUP=true
elif [[ -n "${3:-}" ]]; then
  echo "ERROR: unknown argument: $3" >&2
  exit 1
fi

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
ENV_FILE="${INPARTNER_ENV_FILE:-/etc/inpartner-lms/env}"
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

if [[ -z "${VERSION}" || "${VERSION}" == *"/"* || "${VERSION}" == *".."* ]]; then
  echo "ERROR: invalid version string: ${VERSION}" >&2
  exit 1
fi
for bin in server migrate seed; do
  if [[ ! -f "${ARTIFACT_DIR}/${bin}" ]]; then
    echo "ERROR: missing artifact binary: ${ARTIFACT_DIR}/${bin}" >&2
    exit 1
  fi
done
if [[ ! -r "${ENV_FILE}" ]]; then
  echo "ERROR: missing production env file: ${ENV_FILE}" >&2
  exit 1
fi
if [[ -e "${RELEASE_DIR}" ]]; then
  echo "ERROR: release directory already exists: ${RELEASE_DIR}" >&2
  exit 1
fi

PREV_VERSION="none"
if [[ -L "${CURRENT_LINK}" ]]; then
  PREV_VERSION="$(basename "$(readlink "${CURRENT_LINK}")")"
fi
echo "[deploy] Deploying ${VERSION} (previous version: ${PREV_VERSION})."

# Full snapshot first: if the backup (including its offsite policy) fails,
# nothing about the release has changed yet.
if [[ "${SKIP_BACKUP}" != "true" ]]; then
  if [[ -r "${BACKUP_ENV}" && -x "${BACKUP_SCRIPT}" ]]; then
    echo "[deploy] Taking FULL pre-deploy snapshot (database + storage)..."
    "${BACKUP_SCRIPT}" --output-dir "${PRE_DEPLOY_BACKUP_DIR}" --env-file "${BACKUP_ENV}"
  else
    echo "ERROR: pre-deploy backup config missing (${BACKUP_ENV} / ${BACKUP_SCRIPT}); pass --skip-backup only if a full backup was taken manually." >&2
    exit 1
  fi
else
  echo "[deploy] WARN: --skip-backup given; no pre-deploy snapshot taken." >&2
fi

echo "[deploy] Installing binaries to ${RELEASE_DIR}..."
mkdir -p "${RELEASE_DIR}"
install -m 0750 "${ARTIFACT_DIR}/server" "${RELEASE_DIR}/server"
install -m 0750 "${ARTIFACT_DIR}/migrate" "${RELEASE_DIR}/migrate"
install -m 0750 "${ARTIFACT_DIR}/seed" "${RELEASE_DIR}/seed"
chown -R inpartner:inpartner "${RELEASE_DIR}" 2>/dev/null || true

echo "[deploy] Running Goose migrations (migrate up)..."
# Safe env parsing with an allowlist: seed passwords etc. are not exported
# into the migrate process.
load_env_file "${ENV_FILE}" \
  APP_ADDR APP_BASE_URL APP_ENV APP_TIMEZONE DATABASE_URL LOG_LEVEL \
  SESSION_COOKIE_NAME SESSION_TTL_HOURS STORAGE_DIR TRUSTED_PROXIES
if ! "${RELEASE_DIR}/migrate" up; then
  echo "ERROR: migrate up failed for ${VERSION}." >&2
  echo "       The current symlink still points at ${PREV_VERSION}; the new release was NOT activated." >&2
  echo "       Check migration status before retrying; schema is never auto-rolled-back by this script." >&2
  exit 1
fi

if [[ "${PREV_VERSION}" != "none" ]]; then
  printf '%s\n' "${PREV_VERSION}" > "${PREV_FILE}"
fi

echo "[deploy] Switching current symlink -> ${RELEASE_DIR}"
ln -sfn "${RELEASE_DIR}" "${CURRENT_LINK}"

echo "[deploy] Restarting ${SERVICE_NAME}..."
systemctl restart "${SERVICE_NAME}"

echo "[deploy] Waiting for health check at ${HEALTH_URL}..."
attempt=1
while [[ "${attempt}" -le "${HEALTH_ATTEMPTS}" ]]; do
  if body="$(curl -fsS --max-time 3 "${HEALTH_URL}" 2>/dev/null)" && [[ "${body}" == *'"status":"ok"'* ]]; then
    echo "[deploy] Release ${VERSION} is healthy and live."
    exit 0
  fi
  attempt=$((attempt + 1))
  if [[ "${attempt}" -le "${HEALTH_ATTEMPTS}" ]]; then
    sleep "${HEALTH_INTERVAL}"
  fi
done

echo "ERROR: health check failed after deploying ${VERSION} and restarting ${SERVICE_NAME}." >&2
journalctl -u "${SERVICE_NAME}" -n 30 --no-pager >&2 || true
echo "       Previous version: ${PREV_VERSION}" >&2
echo "       The schema was migrated up and is NOT automatically rolled back." >&2
echo "       Roll back the application manually with:" >&2
echo "         ${APP_ROOT}/scripts/rollback.sh ${PREV_VERSION}" >&2
echo "       Only add --migrate-down (with --confirm-schema-rollback ${PREV_VERSION}" >&2
echo "       and --backup-file <verified pre-deploy snapshot in ${PRE_DEPLOY_BACKUP_DIR}>)" >&2
echo "       if the schema itself must go back one step; down migrations can be destructive." >&2
exit 1
