#!/usr/bin/env bash
set -euo pipefail

# INPARTNER LMS — Pull-based auto deploy of the Production branch
# Usage: started every minute by inpartner-lms-autodeploy.timer, as the
# unprivileged user inpartner-deploy. Never run it as root.
#
# CI publishes a signed build after every green push to Production. This
# script asks GitHub which build is the newest and installs it. The server
# holds no GitHub credential and GitHub holds no server credential.
#
# - The signature must prove the build came from ci.yml on the Production
#   branch of this repository. It is checked BEFORE any downloaded file is
#   executed, so replacing the release files by hand does not get code here.
# - Builds are numbered. A lower number is ignored, so an older signed build
#   cannot be put back.
# - Each build is deployed at most once. After a failure it waits for the
#   next build, or for a person (see docs/deployment-otomatis.md).
# - A database dump is taken first. Uploaded files are not touched by a
#   deploy, so they are not part of that dump.
# - If the new build is unhealthy the previous one is put back, unless the
#   schema changed: rollback.sh refuses that and a person has to decide.
#
# Path overrides (tests): INPARTNER_APP_ROOT, INPARTNER_MIGRATE_ENV,
#   INPARTNER_BACKUP_ENV, INPARTNER_SERVICE_NAME, INPARTNER_DEPLOY_STATE,
#   INPARTNER_GH_BIN

umask 0027

REPO="inpartnerhub/LMS_INP"
BASE_URL="https://github.com/${REPO}/releases/download/auto-deploy"
SIGNER="https://github.com/${REPO}/.github/workflows/ci.yml@refs/heads/Production"
KEEP=5
RETRY_SECONDS=600
MIN_FREE_KB=1048576

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck disable=SC1091
source "${SCRIPT_DIR}/env-lib.sh"

APP_ROOT="${INPARTNER_APP_ROOT:-/opt/inpartner-lms}"
MIGRATE_ENV_FILE="${INPARTNER_MIGRATE_ENV:-/etc/inpartner-lms/migrate.env}"
BACKUP_ENV="${INPARTNER_BACKUP_ENV:-/etc/inpartner-lms/backup.env}"
SERVICE_NAME="${INPARTNER_SERVICE_NAME:-inpartner-lms.service}"
STATE="${INPARTNER_DEPLOY_STATE:-/var/lib/inpartner-lms-deploy}"
GH_BIN="${INPARTNER_GH_BIN:-/usr/local/lib/inpartner-lms/gh}"
export HOME="${STATE}" GH_CONFIG_DIR="${STATE}/gh" GH_NO_UPDATE_NOTIFIER=1
unset GH_TOKEN GITHUB_TOKEN || true

VERSION=""

say() { echo "[auto-deploy] $*"; }
status() {
  printf '%s %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$*" > "${STATE}/status"
  say "$*"
}
alert() {
  "${SCRIPT_DIR}/alert.sh" --env-file "${BACKUP_ENV}" --event auto_deploy_failed --unit "${SERVICE_NAME}" || true
}
current_version() { basename "$(readlink "${APP_ROOT}/current" 2>/dev/null || echo none)"; }

# Nothing on the live app has changed yet: say so and try again later.
give_up() {
  rm -rf "${STATE}/work"
  echo $(($(date +%s) + RETRY_SECONDS)) > "${STATE}/not-before"
  status "FAILED before deploying ${VERSION:-a build}: $*. The live app was not touched; next try in $((RETRY_SECONDS / 60)) minutes."
  if [[ "$(cat "${STATE}/alerted" 2>/dev/null)" != "${VERSION:-setup}" ]]; then
    printf '%s\n' "${VERSION:-setup}" > "${STATE}/alerted"
    alert
  fi
  exit 1
}

# Only a transfer that has really stalled is dropped and tried again. GitHub
# can serve a new build at about 100 KB/s: slow, but it does finish.
fetch() {
  curl -fsSL --proto '=https' --proto-redir '=https' --connect-timeout 10 \
    --speed-limit 1000 --speed-time 30 --retry 3 --retry-max-time 900 \
    --max-time "$3" --max-filesize "$4" -o "$2" "${BASE_URL}/$1"
}

if [[ "$(id -u)" == "0" ]]; then
  echo "ERROR: refusing to run as root: this script executes downloaded builds. Use: systemctl start inpartner-lms-autodeploy.service" >&2
  exit 1
fi
mkdir -p "${STATE}/backups"
exec 9> "${STATE}/lock"
flock -n 9 || exit 0

if [[ -f "${STATE}/not-before" && "$(date +%s)" -lt "$(cat "${STATE}/not-before")" ]]; then
  exit 0
fi

# Checked on every run, so the installer notices a broken setup right away
# and a deploy cannot fail on it halfway, with the app already stopped. A deploy
# run by hand as root leaves files here that this user cannot replace.
for path in current .previous_release .previous_schema; do
  if [[ -e "${APP_ROOT}/${path}" || -L "${APP_ROOT}/${path}" ]] \
      && [[ "$(stat -c %u "${APP_ROOT}/${path}")" != "$(id -u)" ]]; then
    give_up "${APP_ROOT}/${path} belongs to another user (a manual deploy?); run install-auto-deploy.sh again"
  fi
done
[[ -w "${APP_ROOT}" && -w "${APP_ROOT}/releases" ]] || give_up "no write access to ${APP_ROOT}"
[[ -r "${MIGRATE_ENV_FILE}" ]] || give_up "cannot read the migration credential"
# systemd opens the credential to this user with an ACL, which reads as mode
# 0440, and the deploy scripts rightly insist on 0600. Give them a copy in
# the private runtime directory: in memory, and gone when the service ends.
if [[ -n "${RUNTIME_DIRECTORY:-}" ]]; then
  install -m 0600 "${MIGRATE_ENV_FILE}" "${RUNTIME_DIRECTORY}/migrate.env" || give_up "cannot copy the migration credential"
  MIGRATE_ENV_FILE="${RUNTIME_DIRECTORY}/migrate.env"
  export INPARTNER_MIGRATE_ENV="${MIGRATE_ENV_FILE}"
fi

# Which build is the newest? Being offline is not a failure of a deploy.
if ! fetch VERSION "${STATE}/remote-version" 20 64 2> "${STATE}/fetch-error"; then
  say "no published build reachable: $(tail -n 1 "${STATE}/fetch-error")"
  exit 0
fi
remote="$(tr -d '[:space:]' < "${STATE}/remote-version")"
if [[ ! "${remote}" =~ ^prod-([1-9][0-9]{0,9})-[0-9a-f]{12}$ ]]; then
  say "ignoring an unexpected version string from GitHub."
  exit 0
fi
number="${BASH_REMATCH[1]}"
attempted="$(cat "${STATE}/attempted" 2>/dev/null || echo 0)"
[[ "${attempted}" =~ ^[0-9]+$ ]] || attempted=0
[[ "${number}" -gt "${attempted}" ]] || exit 0
VERSION="${remote}"

# Stopped by hand means maintenance: a deploy would start the app again.
if [[ "$(systemctl show -p ActiveState --value "${SERVICE_NAME}")" == "inactive" ]]; then
  say "${SERVICE_NAME} is stopped; ${VERSION} waits until it is started."
  exit 0
fi

say "New build ${VERSION} (running: $(current_version))."

free_kb="$(df -Pk "${STATE}" | awk 'NR == 2 { print $4 }')"
[[ "${free_kb}" -ge "${MIN_FREE_KB}" ]] || give_up "less than 1 GB of disk space left"

work="${STATE}/work"
rm -rf "${work}"
mkdir -p "${work}/files"
fetch build.tar.gz "${work}/build.tar.gz" 900 314572800 || give_up "download failed"
fetch build.attestation.jsonl "${work}/build.jsonl" 60 5242880 || give_up "signature download failed"

"${GH_BIN}" attestation verify "${work}/build.tar.gz" --bundle "${work}/build.jsonl" \
  --repo "${REPO}" --cert-identity "${SIGNER}" --source-ref refs/heads/Production \
  --deny-self-hosted-runners > "${work}/verify.log" 2>&1 \
  || give_up "the signature does not prove a Production CI build ($(grep -v '^$' "${work}/verify.log" | tail -n 1))"
say "Signature verified: built by CI from the Production branch."

tar -xzf "${work}/build.tar.gz" -C "${work}/files" --no-same-owner \
  server migrate seed ops SHA256SUMS || give_up "the build archive is incomplete"

# The version is outside the signature, the stamp inside the binary is not.
# This is also what makes the build number trustworthy.
stamp="$(ops_binary_version "${work}/files/server")"
[[ "${stamp}" == "${VERSION}" ]] || give_up "the signed build is '${stamp}', not ${VERSION}"

dump="${STATE}/backups/db-$(date -u +%Y%m%dT%H%M%SZ)-before-${VERSION}.dump"
# Joined with && on purpose: "set -e" does nothing inside ( ... ) || ...
(
  umask 077
  ops_parse_database_url "$(ops_env_file_get "${MIGRATE_ENV_FILE}" DATABASE_URL)" \
    && pg_dump --format=custom --file="${dump}.tmp" \
    && pg_restore --list "${dump}.tmp" > /dev/null \
    && mv "${dump}.tmp" "${dump}"
) || { rm -f "${dump}.tmp"; give_up "the database dump failed"; }
say "Database dump: ${dump}"

previous="$(current_version)"
printf '%s\n' "${number}" > "${STATE}/attempted"
rm -f "${STATE}/not-before"

if ! "${SCRIPT_DIR}/deploy-release.sh" "${VERSION}" "${work}/files" --skip-backup; then
  rm -rf "${work}"
  if [[ "$(current_version)" != "${VERSION}" ]]; then
    status "FAILED to deploy ${VERSION}; ${previous} is still the installed release. Check that the app is running. Database dump: ${dump}"
  elif "${SCRIPT_DIR}/rollback.sh" "${previous}"; then
    status "FAILED: ${VERSION} was unhealthy, ${previous} was put back and is healthy."
  else
    status "NEEDS A PERSON: ${VERSION} is unhealthy and ${previous} could not be put back. Database dump: ${dump}"
  fi
  alert
  exit 1
fi

# Same rule as roles.sql: the audit log stays append-only for the app, also
# when a migration recreated the table.
(
  ops_parse_database_url "$(ops_env_file_get "${MIGRATE_ENV_FILE}" DATABASE_URL)" \
    && psql -qX -v ON_ERROR_STOP=1 -c 'REVOKE UPDATE, DELETE, TRUNCATE ON public.audit_logs FROM inpartner_app'
) || say "WARN: could not re-apply the audit log grants; run deploy/sql/roles.sql by hand."

rm -rf "${work}"
status "OK: ${VERSION} is live (previous: ${previous})."

# Keep the newest few. Both lists sort by age because of their names.
dumps=("${STATE}"/backups/db-*.dump)
for ((i = 0; i < ${#dumps[@]} - KEEP; i++)); do rm -f "${dumps[i]}"; done
mapfile -t builds < <(cd "${APP_ROOT}/releases" && printf '%s\n' prod-*/ | tr -d / | sort -t- -k2,2n)
for ((i = 0; i < ${#builds[@]} - KEEP; i++)); do
  if [[ "${builds[i]}" != "${VERSION}" && "${builds[i]}" != "${previous}" ]]; then
    rm -rf "${APP_ROOT}/releases/${builds[i]:?}"
  fi
done
