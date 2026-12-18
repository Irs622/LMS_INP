#!/usr/bin/env bash
set -euo pipefail

# INPARTNER LMS — Atomic Release Deployment Script
# Usage:
#   deploy-release.sh <version> <artifact_dir> [--skip-backup]

if [[ $# -lt 2 ]]; then
  echo "Usage: $0 <version> <artifact_dir> [--skip-backup]" >&2
  exit 1
fi

VERSION="$1"
ARTIFACT_DIR="$2"
SKIP_BACKUP=false
if [[ "${3:-}" == "--skip-backup" ]]; then
  SKIP_BACKUP=true
fi

APP_ROOT="/opt/inpartner-lms"
RELEASES_DIR="${APP_ROOT}/releases"
RELEASE_DIR="${RELEASES_DIR}/${VERSION}"
CURRENT_LINK="${APP_ROOT}/current"
PREV_FILE="${APP_ROOT}/.previous_release"
ENV_FILE="/etc/inpartner-lms/env"
BACKUP_ENV="/etc/inpartner-lms/backup.env"
SERVICE_NAME="inpartner-lms.service"
HEALTH_URL="http://127.0.0.1:8080/healthz"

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

echo "[deploy] Installing binaries to ${RELEASE_DIR}..."
mkdir -p "${RELEASE_DIR}"
install -m 0750 "${ARTIFACT_DIR}/server" "${RELEASE_DIR}/server"
install -m 0750 "${ARTIFACT_DIR}/migrate" "${RELEASE_DIR}/migrate"
install -m 0750 "${ARTIFACT_DIR}/seed" "${RELEASE_DIR}/seed"
chown -R inpartner:inpartner "${RELEASE_DIR}" || true

if [[ "${SKIP_BACKUP}" != "true" ]]; then
  if [[ -r "${BACKUP_ENV}" && -x "${APP_ROOT}/scripts/backup.sh" ]]; then
    echo "[deploy] Taking pre-deploy database snapshot..."
    "${APP_ROOT}/scripts/backup.sh" --db-only --output-dir "/var/backups/inpartner-lms/pre-deploy" --env-file "${BACKUP_ENV}"
  else
    echo "ERROR: pre-deploy backup config missing (${BACKUP_ENV}); pass --skip-backup only if backup was taken manually." >&2
    exit 1
  fi
fi

echo "[deploy] Running Goose migrations..."
set -a
# shellcheck disable=SC1090
source "${ENV_FILE}"
set +a
"${RELEASE_DIR}/migrate" up

if [[ -L "${CURRENT_LINK}" ]]; then
  prev_target="$(readlink "${CURRENT_LINK}")"
  basename "${prev_target}" > "${PREV_FILE}"
fi

echo "[deploy] Switching current symlink -> ${RELEASE_DIR}"
ln -sfn "${RELEASE_DIR}" "${CURRENT_LINK}"

echo "[deploy] Restarting ${SERVICE_NAME}..."
systemctl restart "${SERVICE_NAME}"

echo "[deploy] Waiting for health check at ${HEALTH_URL}..."
for _ in $(seq 1 15); do
  if body="$(curl -fsS --max-time 3 "${HEALTH_URL}" 2>/dev/null)" && [[ "${body}" == *'"status":"ok"'* ]]; then
    echo "[deploy] Release ${VERSION} is healthy and live."
    exit 0
  fi
  sleep 1
done

echo "ERROR: health check failed after restarting ${SERVICE_NAME}." >&2
journalctl -u "${SERVICE_NAME}" -n 30 --no-pager >&2 || true
echo "Run rollback with: ${APP_ROOT}/scripts/rollback.sh" >&2
exit 1
