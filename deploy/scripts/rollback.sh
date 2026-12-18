#!/usr/bin/env bash
set -euo pipefail

# INPARTNER LMS — Release Rollback Script
# Usage:
#   rollback.sh [target_version] [--migrate-down]

APP_ROOT="/opt/inpartner-lms"
RELEASES_DIR="${APP_ROOT}/releases"
CURRENT_LINK="${APP_ROOT}/current"
PREV_FILE="${APP_ROOT}/.previous_release"
ENV_FILE="/etc/inpartner-lms/env"
SERVICE_NAME="inpartner-lms.service"
HEALTH_URL="http://127.0.0.1:8080/healthz"

TARGET_VERSION=""
MIGRATE_DOWN=false

while [[ $# -gt 0 ]]; do
  case "$1" in
    --migrate-down)
      MIGRATE_DOWN=true
      shift
      ;;
    -h|--help)
      echo "Usage: $0 [target_version] [--migrate-down]"
      exit 0
      ;;
    *)
      if [[ -z "${TARGET_VERSION}" ]]; then
        TARGET_VERSION="$1"
        shift
      else
        echo "ERROR: unexpected argument: $1" >&2
        exit 1
      fi
      ;;
  esac
done

if [[ -z "${TARGET_VERSION}" ]]; then
  if [[ -r "${PREV_FILE}" ]]; then
    TARGET_VERSION="$(tr -d '[:space:]' < "${PREV_FILE}")"
  fi
fi

if [[ -z "${TARGET_VERSION}" ]]; then
  echo "ERROR: target_version not specified and ${PREV_FILE} not found" >&2
  exit 1
fi

TARGET_DIR="${RELEASES_DIR}/${TARGET_VERSION}"
if [[ ! -x "${TARGET_DIR}/server" ]]; then
  echo "ERROR: target release binary not found: ${TARGET_DIR}/server" >&2
  exit 1
fi

if [[ "${MIGRATE_DOWN}" == "true" ]]; then
  if [[ ! -r "${ENV_FILE}" || ! -x "${CURRENT_LINK}/migrate" ]]; then
    echo "ERROR: cannot run --migrate-down without ${ENV_FILE} and ${CURRENT_LINK}/migrate" >&2
    exit 1
  fi
  echo "[rollback] Running one-step Goose down migration from current release..."
  set -a
  # shellcheck disable=SC1090
  source "${ENV_FILE}"
  set +a
  "${CURRENT_LINK}/migrate" down
fi

echo "[rollback] Switching ${CURRENT_LINK} -> ${TARGET_DIR}"
ln -sfn "${TARGET_DIR}" "${CURRENT_LINK}"

echo "[rollback] Restarting ${SERVICE_NAME}..."
systemctl restart "${SERVICE_NAME}"

echo "[rollback] Verifying health check at ${HEALTH_URL}..."
for _ in $(seq 1 15); do
  if body="$(curl -fsS --max-time 3 "${HEALTH_URL}" 2>/dev/null)" && [[ "${body}" == *'"status":"ok"'* ]]; then
    echo "[rollback] Rolled back cleanly to ${TARGET_VERSION}."
    exit 0
  fi
  sleep 1
done

echo "ERROR: health check failed after rollback to ${TARGET_VERSION}." >&2
journalctl -u "${SERVICE_NAME}" -n 30 --no-pager >&2 || true
exit 1
