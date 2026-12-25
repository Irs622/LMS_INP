#!/usr/bin/env bash
set -euo pipefail

# INPARTNER LMS — One-time setup of the pull-based auto deploy (as root)
# Usage: install-auto-deploy.sh        (safe to run again)
#
# Run it from a checkout of the Production branch. It touches only the LMS:
# its own user, /opt/inpartner-lms, /usr/local/lib/inpartner-lms, two systemd
# units and one polkit rule. The app is not restarted by this script; the
# first new build does that. See docs/deployment-otomatis.md.

GH_VERSION="2.108.0"
APP_ROOT="/opt/inpartner-lms"
ETC="/etc/inpartner-lms"
TOOLS="/usr/local/lib/inpartner-lms"
DEPLOY_USER="inpartner-deploy"
APP_USER="inpartner-lms"
UNIT="inpartner-lms-autodeploy"
SRC="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

die() { echo "ERROR: $*" >&2; exit 1; }
step() { echo "== $*"; }

[[ "$(id -u)" == "0" ]] || die "run this as root"

step "Checking the server (nothing is changed yet)"
for cmd in curl sha256sum tar flock pg_dump pg_restore psql systemctl pkcheck runuser; do
  command -v "${cmd}" > /dev/null || die "missing command: ${cmd}"
done
# Older polkit ignores rules that name one unit.
polkit_version="$(pkcheck --version | awk '{ print $NF }')"
[[ "${polkit_version}" =~ ^([0-9]+)$ && "${BASH_REMATCH[1]}" -ge 121 ]] \
  || die "polkit ${polkit_version} is too old; Ubuntu 24.04 is needed"
case "$(uname -m)" in
  x86_64) arch=amd64; gh_sha=09e70fd99387e52be0194131aafbac111d3404970ccc0a936f77654bba5f691e ;;
  aarch64) arch=arm64; gh_sha=46bb1b078dc84ce817b6a14dc1eeb3e1d7c7e6c16f61a84b73ed8a2f4466df02 ;;
  *) die "unsupported CPU: $(uname -m)" ;;
esac
id "${APP_USER}" > /dev/null || die "user ${APP_USER} does not exist; install the LMS first"
[[ -L "${APP_ROOT}/current" && -x "${APP_ROOT}/current/server" ]] || die "no installed release in ${APP_ROOT}"
for f in env migrate.env; do [[ -r "${ETC}/${f}" ]] || die "missing ${ETC}/${f}"; done
systemctl is-active --quiet inpartner-lms.service || die "inpartner-lms.service is not running"

step "Installing the signature checker (gh ${GH_VERSION}, pinned checksum)"
tmp="$(mktemp -d)"
trap 'rm -rf "${tmp}"' EXIT
name="gh_${GH_VERSION}_linux_${arch}"
curl -fsSL --proto '=https' -o "${tmp}/gh.tar.gz" \
  "https://github.com/cli/cli/releases/download/v${GH_VERSION}/${name}.tar.gz"
echo "${gh_sha}  ${tmp}/gh.tar.gz" | sha256sum -c --quiet || die "checksum of gh does not match"
tar -xzf "${tmp}/gh.tar.gz" -C "${tmp}" "${name}/bin/gh"
install -d -m 0755 -o root -g root "${TOOLS}"
install -m 0755 -o root -g root "${tmp}/${name}/bin/gh" "${TOOLS}/gh"

step "Creating the user ${DEPLOY_USER}"
systemctl stop "${UNIT}.timer" 2>/dev/null || true
if ! id "${DEPLOY_USER}" > /dev/null 2>&1; then
  useradd --system --user-group --no-create-home --home-dir /var/lib/inpartner-lms-deploy \
    --shell /usr/sbin/nologin "${DEPLOY_USER}"
fi

step "Installing the scripts (old copy: /var/backups/inpartner-lms)"
if [[ -d "${APP_ROOT}/scripts" ]]; then
  cp -a "${APP_ROOT}/scripts" "/var/backups/inpartner-lms/scripts-$(date -u +%Y%m%dT%H%M%SZ)"
fi
# Root also runs these scripts, so neither the app nor a deployed build may
# be able to change them.
install -d -m 0750 -o root -g "${APP_USER}" "${APP_ROOT}/scripts"
for script in "${SRC}"/scripts/*.sh; do
  [[ "${script}" == *_test.sh ]] && continue
  install -m 0750 -o root -g "${APP_USER}" "${script}" "${APP_ROOT}/scripts/"
done

step "Setting ownership in ${APP_ROOT}"
# Sticky directories: the deploy user can add releases and switch "current",
# but cannot rename or replace what belongs to root (scripts) or to the app.
chown "root:${DEPLOY_USER}" "${APP_ROOT}" "${APP_ROOT}/releases"
chmod 1771 "${APP_ROOT}" "${APP_ROOT}/releases"
[[ -e "${APP_ROOT}/.ops.lock" ]] || : > "${APP_ROOT}/.ops.lock"
chown "root:${APP_USER}" "${APP_ROOT}/.ops.lock"
chmod 0660 "${APP_ROOT}/.ops.lock"
chown -h "${DEPLOY_USER}:${APP_USER}" "${APP_ROOT}/current"
for f in .previous_release .previous_schema; do
  if [[ -e "${APP_ROOT}/${f}" ]]; then chown "${DEPLOY_USER}:${APP_USER}" "${APP_ROOT}/${f}"; fi
done

step "Installing the polkit rule and the systemd units"
install -m 0644 -o root -g root "${SRC}/polkit/50-inpartner-lms-autodeploy.rules" /etc/polkit-1/rules.d/
install -m 0644 -o root -g root "${SRC}/systemd/${UNIT}.service" "${SRC}/systemd/${UNIT}.timer" /etc/systemd/system/
systemctl daemon-reload

step "Proving what ${DEPLOY_USER} may and may not do"
runuser -u "${DEPLOY_USER}" -- sleep 120 2>/dev/null &
runuser_pid=$!
trap 'kill "${runuser_pid}" 2>/dev/null || true; rm -rf "${tmp}"' EXIT
probe=""
for _ in 1 2 3 4 5 6 7 8 9 10; do
  probe="$(pgrep -u "${DEPLOY_USER}" -x sleep | head -n 1 || true)"
  [[ -n "${probe}" ]] && break
  sleep 0.5
done
[[ -n "${probe}" ]] || die "could not start the permission probe"
may() {
  pkcheck --action-id org.freedesktop.systemd1.manage-units --process "${probe}" \
    --detail unit "$1" --detail verb "$2" > /dev/null 2>&1
}
allowed=false
for _ in 1 2 3 4 5 6 7 8 9 10; do   # polkit reloads its rules on its own
  if may inpartner-lms.service restart; then allowed=true; break; fi
  sleep 1
done
[[ "${allowed}" == "true" ]] || die "the polkit rule does not work; auto deploy was NOT switched on"
for other in "apache2.service restart" "ssh.service stop" "inpartner-lms.service kill"; do
  # shellcheck disable=SC2086
  if may ${other}; then die "${DEPLOY_USER} may also '${other}'; auto deploy was NOT switched on"; fi
done
for secret in "${ETC}/migrate.env" /etc/shadow; do
  if runuser -u "${DEPLOY_USER}" -- test -r "${secret}"; then die "${DEPLOY_USER} can read ${secret}"; fi
done
if runuser -u "${DEPLOY_USER}" -- test -w "${APP_ROOT}/scripts"; then die "${DEPLOY_USER} can change the scripts"; fi
echo "ok: may restart the LMS only, cannot read migrate.env, cannot change the scripts"

rm -f /var/lib/inpartner-lms-deploy/not-before
step "First run (installs a newer build if CI has published one)"
if ! systemctl start "${UNIT}.service"; then
  journalctl -u "${UNIT}.service" -n 40 --no-pager >&2 || true
  die "the first run failed; the timer was NOT switched on"
fi
journalctl -u "${UNIT}.service" -n 5 --no-pager || true
systemctl enable --now "${UNIT}.timer"

echo
echo "Auto deploy is on. Running release: $(basename "$(readlink "${APP_ROOT}/current")")"
echo "  Last result : cat /var/lib/inpartner-lms-deploy/status"
echo "  Log         : journalctl -u ${UNIT}"
echo "  Pause       : systemctl disable --now ${UNIT}.timer"
