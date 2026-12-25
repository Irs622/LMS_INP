#!/usr/bin/env bash
# INPARTNER LMS — Tests for auto-deploy.sh
#
# The network, gh, systemd, PostgreSQL and the deploy scripts are stubs; what
# is tested is which builds are allowed to reach them. Linux only, no root.
# Run: bash deploy/scripts/auto_deploy_test.sh
set -uo pipefail

if [[ "$(uname -s)" != "Linux" || "$(id -u)" == "0" ]]; then
  echo "SKIP - auto-deploy tests need Linux and a normal user"
  exit 0
fi

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TMP="$(mktemp -d)"
trap 'rm -rf "${TMP}"' EXIT
mkdir -p "${TMP}"/{bin,scripts,pub}
cp "${SCRIPT_DIR}/auto-deploy.sh" "${SCRIPT_DIR}/env-lib.sh" "${TMP}/scripts/"
printf 'DATABASE_URL=postgres://u@127.0.0.1:5432/lms\n' > "${TMP}/migrate.env"

FAILED=0
check() { if [[ "$2" == "$3" ]]; then echo "ok - $1"; else echo "FAIL - $1 (want '$3', got '$2')" >&2; FAILED=1; fi; }

stub() { printf '#!/usr/bin/env bash\n%s\n' "$2" > "$1"; chmod +x "$1"; }
# shellcheck disable=SC2016
{
  stub "${TMP}/bin/curl" 'url="${!#}"; while [[ $# -gt 1 ]]; do [[ "$1" == -o ]] && out="$2"; shift; done; cp "${PUB}/${url##*/}" "${out}" 2>/dev/null || exit 22'
  stub "${TMP}/bin/gh" 'echo "gh $*" >> "${LOG}"; exit "${GH_RC:-0}"'
  stub "${TMP}/bin/systemctl" 'echo "${APP_STATE:-active}"'
  stub "${TMP}/bin/pg_dump" 'for a; do [[ "$a" == --file=* ]] && echo dump > "${a#--file=}"; done; exit "${DUMP_RC:-0}"'
  stub "${TMP}/bin/pg_restore" 'exit 0'
  stub "${TMP}/bin/psql" 'exit 0'
  stub "${TMP}/scripts/alert.sh" 'echo alert >> "${LOG}"'
  stub "${TMP}/scripts/deploy-release.sh" 'echo "deploy $1" >> "${LOG}"; stat -c %a "${INPARTNER_MIGRATE_ENV}" > "${LOG}.mode"; ln -sfn "${INPARTNER_APP_ROOT}/releases/$1" "${INPARTNER_APP_ROOT}/current"; exit "${DEPLOY_RC:-0}"'
  stub "${TMP}/scripts/rollback.sh" 'echo "rollback $1" >> "${LOG}"; ln -sfn "${INPARTNER_APP_ROOT}/releases/$1" "${INPARTNER_APP_ROOT}/current"'
}

version() { echo "prod-$1-0123456789ab"; }
fresh() { rm -rf "${TMP}/app" "${TMP}/state"; mkdir -p "${TMP}/app/releases" "${TMP}/state"; ln -s "${TMP}/app/releases/v1" "${TMP}/app/current"; }
# publish <number> [number stamped in the binary]
publish() {
  local dir="${TMP}/build"
  rm -rf "${dir}"; mkdir -p "${dir}"
  stub "${dir}/server" "echo executed >> \"\${LOG}\"; echo $(version "${2:-$1}")"
  for f in migrate seed ops SHA256SUMS; do echo x > "${dir}/${f}"; done
  tar -C "${dir}" -czf "${TMP}/pub/build.tar.gz" server migrate seed ops SHA256SUMS
  echo '{}' > "${TMP}/pub/build.attestation.jsonl"
  version "$1" > "${TMP}/pub/VERSION"
}
run() {
  : > "${TMP}/log"
  env PATH="${TMP}/bin:${PATH}" PUB="${TMP}/pub" LOG="${TMP}/log" "$@" \
    INPARTNER_APP_ROOT="${TMP}/app" INPARTNER_DEPLOY_STATE="${TMP}/state" \
    INPARTNER_MIGRATE_ENV="${TMP}/migrate.env" INPARTNER_GH_BIN="${TMP}/bin/gh" \
    bash "${TMP}/scripts/auto-deploy.sh" > "${TMP}/out" 2>&1
  RC=$?
}
log() { grep -v '^gh ' "${TMP}/log" | tr '\n' ' ' | sed 's/ $//'; }

fresh; publish 7; run A=1
check "a good build is deployed" "${RC}:$(log)" "0:executed deploy $(version 7)"
gh_args="$(grep '^gh ' "${TMP}/log")"
for want in '--repo inpartnerhub/LMS_INP' \
  '--cert-identity https://github.com/inpartnerhub/LMS_INP/.github/workflows/ci.yml@refs/heads/Production' \
  '--source-ref refs/heads/Production' '--deny-self-hosted-runners'; do
  check "the signature check uses ${want%% *}" "$(grep -cF -- "${want}" <<< "${gh_args}")" 1
done
run A=1; check "the same build is not deployed twice" "${RC}:$(log)" "0:"

# On a real server the systemd credential reads as 0440.
fresh; mkdir -p "${TMP}/run"; chmod 0440 "${TMP}/migrate.env"; run RUNTIME_DIRECTORY="${TMP}/run"
check "the deploy scripts get the credential as 0600" "${RC}:$(cat "${TMP}/log.mode")" "0:600"
publish 6; run A=1; check "an older build is ignored" "${RC}:$(log)" "0:"

fresh; publish 8; run GH_RC=1
check "a bad signature: nothing is executed or deployed" "${RC}:$(log)" "1:alert"
run A=1; check "after a failure it waits before trying again" "${RC}:$(log)" "0:"

fresh; publish 9 5; run A=1
check "an old signed build under a new number is refused" "${RC}:$(log)" "1:executed alert"

fresh; publish 10; run DUMP_RC=1
check "no database dump, no deploy" "${RC}:$(log)" "1:executed alert"

fresh; publish 11; run APP_STATE=inactive
check "an app stopped by hand is left alone" "${RC}:$(log)" "0:"

fresh; publish 12; run DEPLOY_RC=1
check "an unhealthy build is rolled back" "${RC}:$(log)" "1:executed deploy $(version 12) rollback v1 alert"
run A=1; check "a failed build is not tried again" "${RC}:$(log)" "0:"

# shellcheck disable=SC2016
printf 'prod-13-$(id)\n' > "${TMP}/pub/VERSION"; run A=1
check "a malformed version is ignored" "${RC}:$(log)" "0:"

fresh
for n in 1 2 3 4 5 6 7; do mkdir "${TMP}/app/releases/$(version "${n}")"; done
mkdir "${TMP}/app/releases/v1" "${TMP}/app/releases/$(version 14)"
publish 14; run A=1
check "old auto builds are removed, other releases stay" \
  "$(cd "${TMP}/app/releases" && printf '%s\n' * | sort -V | sed 's/-0.*//' | tr '\n' ' ')" "prod-4 prod-5 prod-6 prod-7 prod-14 v1 "

[[ "${FAILED}" == "0" ]] && echo "auto-deploy tests passed"
exit "${FAILED}"
