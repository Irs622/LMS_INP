#!/usr/bin/env bash
# INPARTNER LMS — Ops guard tests (backup / restore / rollback / deploy).
#
# Self-contained: stub pg_dump/pg_restore/psql/openssl/curl/systemctl/etc.
# on a temporary PATH. Needs no root, no network, no database.
# Run: bash deploy/scripts/ops_guard_test.sh
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TMP="$(mktemp -d)"
STUB_BIN="${TMP}/bin"
STUB_LOG="${TMP}/stub.log"
mkdir -p "${STUB_BIN}"
: > "${STUB_LOG}"
trap 'rm -rf "${TMP}"' EXIT

PASS=0
FAIL=0
OUT=""
RC=0

ok() {
  PASS=$((PASS + 1))
  echo "ok - $1"
}
not_ok() {
  FAIL=$((FAIL + 1))
  echo "FAIL - $1" >&2
}
check_contains() { # desc haystack needle
  if [[ "$2" == *"$3"* ]]; then ok "$1"; else
    not_ok "$1 (missing: $3)"
    echo "--- output ---" >&2; echo "$2" >&2; echo "--------------" >&2
  fi
}
check_not_contains() { # desc haystack needle
  if [[ "$2" != *"$3"* ]]; then ok "$1"; else
    not_ok "$1 (unexpected: $3)"
    echo "--- output ---" >&2; echo "$2" >&2; echo "--------------" >&2
  fi
}
check_rc_zero() { # desc
  if [[ "${RC}" -eq 0 ]]; then ok "$1"; else
    not_ok "$1 (rc=${RC})"
    echo "--- output ---" >&2; echo "${OUT}" >&2; echo "--------------" >&2
  fi
}
check_rc_nonzero() { # desc
  if [[ "${RC}" -ne 0 ]]; then ok "$1"; else
    not_ok "$1 (rc=0)"
    echo "--- output ---" >&2; echo "${OUT}" >&2; echo "--------------" >&2
  fi
}
check_file() { # desc path
  if [[ -f "$2" ]]; then ok "$1"; else not_ok "$1 (no file: $2)"; fi
}
check_no_file() { # desc path
  if [[ ! -e "$2" ]]; then ok "$1"; else not_ok "$1 (unexpected file: $2)"; fi
}
clear_log() { : > "${STUB_LOG}"; }
log_contains() { # desc needle
  if grep -Fq -- "$2" "${STUB_LOG}"; then ok "$1"; else
    not_ok "$1 (stub log missing: $2)"
    echo "--- stub log ---" >&2; cat "${STUB_LOG}" >&2; echo "----------------" >&2
  fi
}
log_not_contains() { # desc needle
  if ! grep -Fq -- "$2" "${STUB_LOG}"; then ok "$1"; else
    not_ok "$1 (stub log unexpectedly contains: $2)"
    echo "--- stub log ---" >&2; cat "${STUB_LOG}" >&2; echo "----------------" >&2
  fi
}

# run_case VAR=value ... -- command ...
# Runs with a clean environment (stub PATH only) so "unset" really is unset.
run_case() {
  local -a envs=()
  while [[ $# -gt 0 && "$1" != "--" ]]; do
    envs+=("$1")
    shift
  done
  shift # drop --
  if [[ ${#envs[@]} -gt 0 ]]; then
    OUT="$(env -i PATH="${STUB_BIN}:/usr/bin:/bin" HOME="${TMP}" TMPDIR="${TMP}" \
      STUB_LOG="${STUB_LOG}" "${envs[@]}" "$@" 2>&1)"
  else
    OUT="$(env -i PATH="${STUB_BIN}:/usr/bin:/bin" HOME="${TMP}" TMPDIR="${TMP}" \
      STUB_LOG="${STUB_LOG}" "$@" 2>&1)"
  fi
  RC=$?
}

# --- Stubs -----------------------------------------------------------------
cat > "${STUB_BIN}/pg_dump" <<'STUB'
#!/usr/bin/env bash
echo "pg_dump $*" >> "${STUB_LOG}"
if [[ "${FAKE_PG_DUMP_FAIL:-}" == "1" ]]; then echo "fake pg_dump failure" >&2; exit 1; fi
out=""
for a in "$@"; do case "$a" in --file=*) out="${a#--file=}" ;; esac; done
if [[ -n "${out}" ]]; then printf 'fake-custom-dump\n' > "${out}"; else printf 'fake-custom-dump\n'; fi
STUB
cat > "${STUB_BIN}/pg_restore" <<'STUB'
#!/usr/bin/env bash
echo "pg_restore $*" >> "${STUB_LOG}"
for a in "$@"; do
  if [[ "${a}" == "--list" ]]; then
    if [[ "${FAKE_PG_RESTORE_LIST_FAIL:-}" == "1" ]]; then echo "fake list failure" >&2; exit 1; fi
    echo "TOC entry fake"
    exit 0
  fi
done
if [[ "${FAKE_PG_RESTORE_FAIL:-}" == "1" ]]; then echo "fake pg_restore failure" >&2; exit 1; fi
exit 0
STUB
cat > "${STUB_BIN}/psql" <<'STUB'
#!/usr/bin/env bash
echo "psql $*" >> "${STUB_LOG}"
echo 3
STUB
cat > "${STUB_BIN}/openssl" <<'STUB'
#!/usr/bin/env bash
# Passthrough stand-in for `openssl enc`: encrypt = stdin -> -out file,
# decrypt = -in file -> stdout. Round-trips within the test only.
echo "openssl $*" >> "${STUB_LOG}"
out=""; in=""; prev=""
for a in "$@"; do
  case "${prev}" in -out) out="${a}" ;; -in) in="${a}" ;; esac
  prev="${a}"
done
if [[ -n "${out}" ]]; then cat > "${out}";
elif [[ -n "${in}" ]]; then cat "${in}";
else cat; fi
STUB
cat > "${STUB_BIN}/curl" <<'STUB'
#!/usr/bin/env bash
echo "curl $*" >> "${STUB_LOG}"
if [[ "${FAKE_CURL_FAIL:-}" == "1" ]]; then exit 22; fi
if [[ "${FAKE_CURL_HEALTH:-}" == "fail" ]]; then echo '{"status":"error"}'; else echo '{"status":"ok"}'; fi
STUB
for cmd in systemctl journalctl rclone aws; do
  cat > "${STUB_BIN}/${cmd}" <<STUB
#!/usr/bin/env bash
echo "${cmd} \$*" >> "\${STUB_LOG}"
echo "fake ${cmd} output"
exit 0
STUB
done
chmod +x "${STUB_BIN}"/*

echo "== syntax =="
for f in "${SCRIPT_DIR}"/*.sh; do
  if bash -n "${f}"; then ok "bash -n $(basename "${f}")"; else not_ok "bash -n $(basename "${f}")"; fi
done

echo "== env parser =="
mkdir -p "${TMP}/envtest"
cat > "${TMP}/envtest/app.env" <<'EOF'
# a comment

export FOO=bar baz; $(touch pwned1) `touch pwned2`
QUOTED="a b $HOME `id` ; semi"
SINGLE='x $y ; z'
APP_TIMEZONE=Asia/Jakarta
NOT_ALLOWED=should-not-export
EMPTY=
PATH=/evil
EOF
cat > "${TMP}/envtest/probe.sh" <<'EOF'
#!/usr/bin/env bash
set -u
cd "$1"
# shellcheck disable=SC1091
source "$2/env-lib.sh"
load_env_file "$3" FOO QUOTED SINGLE APP_TIMEZONE EMPTY || exit 3
printf 'FOO=[%s]\n' "${FOO:-UNSET}"
printf 'QUOTED=[%s]\n' "${QUOTED:-UNSET}"
printf 'SINGLE=[%s]\n' "${SINGLE:-UNSET}"
printf 'APP_TIMEZONE=[%s]\n' "${APP_TIMEZONE:-UNSET}"
printf 'EMPTY=[%s]\n' "${EMPTY-UNSET}"
printf 'NOT_ALLOWED=[%s]\n' "${NOT_ALLOWED:-UNSET}"
printf 'PATH=[%s]\n' "${PATH}"
EOF
run_case -- bash "${TMP}/envtest/probe.sh" "${TMP}/envtest" "${SCRIPT_DIR}" "${TMP}/envtest/app.env"
check_rc_zero "env parser loads allowlisted vars"
check_contains "unquoted value kept verbatim, not executed" "${OUT}" 'FOO=[bar baz; $(touch pwned1) `touch pwned2`]'
check_contains "double-quoted value keeps \$ and backticks" "${OUT}" 'QUOTED=[a b $HOME `id` ; semi]'
check_contains "single-quoted value literal" "${OUT}" 'SINGLE=[x $y ; z]'
check_contains "APP_TIMEZONE loaded" "${OUT}" 'APP_TIMEZONE=[Asia/Jakarta]'
check_contains "empty value loaded" "${OUT}" 'EMPTY=[]'
check_contains "non-allowlisted var not exported" "${OUT}" 'NOT_ALLOWED=[UNSET]'
check_not_contains "PATH in env file cannot hijack" "${OUT}" 'PATH=[/evil]'
check_no_file "command substitution in value not executed (pwned1)" "${TMP}/envtest/pwned1"
check_no_file "backticks in value not executed (pwned2)" "${TMP}/envtest/pwned2"

cat > "${TMP}/envtest/probe_known.sh" <<'EOF'
#!/usr/bin/env bash
set -u
# shellcheck disable=SC1091
source "$1/env-lib.sh"
load_env_file "$2" || exit 3
printf 'APP_TIMEZONE=[%s]\n' "${APP_TIMEZONE:-UNSET}"
printf 'CUSTOM_X=[%s]\n' "${CUSTOM_X:-UNSET}"
printf 'PATH=[%s]\n' "${PATH}"
EOF
printf 'CUSTOM_X=1\nAPP_TIMEZONE=UTC\nPATH=/evil\n' > "${TMP}/envtest/known.env"
run_case -- bash "${TMP}/envtest/probe_known.sh" "${SCRIPT_DIR}" "${TMP}/envtest/known.env"
check_rc_zero "env parser without allowlist loads known vars"
check_contains "known var APP_TIMEZONE exported without allowlist" "${OUT}" 'APP_TIMEZONE=[UTC]'
check_contains "unknown var ignored without allowlist" "${OUT}" 'CUSTOM_X=[UNSET]'
check_not_contains "PATH ignored without allowlist" "${OUT}" 'PATH=[/evil]'

printf 'GOOD=1\nBAD LINE HERE\n' > "${TMP}/envtest/bad.env"
run_case -- bash "${TMP}/envtest/probe_known.sh" "${SCRIPT_DIR}" "${TMP}/envtest/bad.env"
check_rc_nonzero "malformed env line rejected"
check_contains "malformed error names file and line" "${OUT}" 'bad.env:2'

printf 'QUOTED="unterminated\n' > "${TMP}/envtest/bad2.env"
run_case -- bash "${TMP}/envtest/probe_known.sh" "${SCRIPT_DIR}" "${TMP}/envtest/bad2.env"
check_rc_nonzero "unterminated quote rejected"
check_contains "unterminated quote error is clear" "${OUT}" 'unterminated double-quoted'

echo "== backup offsite guards =="
mkdir -p "${TMP}/storage_src"
echo "certificate-bytes" > "${TMP}/storage_src/cert.txt"
printf 'test-passphrase\n' > "${TMP}/backup.key"
chmod 600 "${TMP}/backup.key"
DB_URL="postgres://inpartner:secret@127.0.0.1:5432/inpartner_lms?sslmode=disable"
BASE_ENV=(
  "DATABASE_URL=${DB_URL}"
  "STORAGE_DIR=${TMP}/storage_src"
  "BACKUP_ENCRYPTION_PASSPHRASE_FILE=${TMP}/backup.key"
)

clear_log
run_case "${BASE_ENV[@]}" APP_ENV=test -- \
  bash "${SCRIPT_DIR}/backup.sh" --output-dir "${TMP}/out_unset"
check_rc_nonzero "backup refuses unset OFFSITE_TOOL"
check_contains "unset OFFSITE_TOOL message" "${OUT}" 'OFFSITE_TOOL is not set'
log_not_contains "pg_dump not called when OFFSITE_TOOL unset" 'pg_dump'
check_file "failure marker written" "${TMP}/out_unset/.last-backup-failed"

clear_log
run_case "${BASE_ENV[@]}" APP_ENV=test OFFSITE_TOOL=none BACKUP_REQUIRE_OFFSITE=1 -- \
  bash "${SCRIPT_DIR}/backup.sh" --output-dir "${TMP}/out_require"
check_rc_nonzero "backup refuses none + BACKUP_REQUIRE_OFFSITE=1"
check_contains "require-offsite message" "${OUT}" 'BACKUP_REQUIRE_OFFSITE'
log_not_contains "pg_dump not called when offsite required but none" 'pg_dump'

clear_log
run_case "${BASE_ENV[@]}" APP_ENV=production OFFSITE_TOOL=none -- \
  bash "${SCRIPT_DIR}/backup.sh" --output-dir "${TMP}/out_prod"
check_rc_nonzero "backup refuses none + APP_ENV=production"
log_not_contains "pg_dump not called for production none" 'pg_dump'

clear_log
run_case "${BASE_ENV[@]}" APP_ENV=test OFFSITE_TOOL=rclone OFFSITE_REMOTE= -- \
  bash "${SCRIPT_DIR}/backup.sh" --output-dir "${TMP}/out_rclone"
check_rc_nonzero "backup refuses rclone without OFFSITE_REMOTE"
log_not_contains "pg_dump not called for rclone without remote" 'pg_dump'

clear_log
run_case "${BASE_ENV[@]}" APP_ENV=test OFFSITE_TOOL=none BACKUP_REQUIRE_OFFSITE=1 \
  ALERT_WEBHOOK_URL=https://hooks.example.invalid/xyz -- \
  bash "${SCRIPT_DIR}/backup.sh" --output-dir "${TMP}/out_alert"
check_rc_nonzero "backup failure with webhook still fails"
log_contains "alert webhook POST attempted" 'https://hooks.example.invalid/xyz'
check_file "failure marker written with webhook" "${TMP}/out_alert/.last-backup-failed"

clear_log
run_case "${BASE_ENV[@]}" APP_ENV=test OFFSITE_TOOL=none BACKUP_REQUIRE_OFFSITE=1 \
  ALERT_WEBHOOK_URL=https://hooks.example.invalid/xyz FAKE_CURL_FAIL=1 -- \
  bash "${SCRIPT_DIR}/backup.sh" --output-dir "${TMP}/out_alert_fail"
check_rc_nonzero "webhook failure does not mask backup failure"
check_contains "original error still reported" "${OUT}" 'BACKUP_REQUIRE_OFFSITE'

clear_log
run_case "${BASE_ENV[@]}" APP_ENV=test OFFSITE_TOOL=none BACKUP_REQUIRE_OFFSITE=0 -- \
  bash "${SCRIPT_DIR}/backup.sh" --output-dir "${TMP}/backups"
check_rc_zero "explicit none + no requirement succeeds (drill/test)"
ARCHIVE="$(printf '%s\n' "${OUT}" | sed -n 's/^BACKUP_FILE=//p' | tail -n 1)"
check_file "full backup archive created" "${ARCHIVE}"
check_no_file "success leaves no failure marker" "${TMP}/backups/.last-backup-failed"

run_case "${BASE_ENV[@]}" APP_ENV=test OFFSITE_TOOL=none BACKUP_REQUIRE_OFFSITE=0 -- \
  bash "${SCRIPT_DIR}/backup.sh" --db-only --output-dir "${TMP}/backups_dbonly"
check_rc_zero "db-only backup succeeds"
ARCHIVE_DBONLY="$(printf '%s\n' "${OUT}" | sed -n 's/^BACKUP_FILE=//p' | tail -n 1)"
check_file "db-only archive created" "${ARCHIVE_DBONLY}"

echo "== restore guards =="
TARGET_STORAGE="${TMP}/target_storage"
mkdir -p "${TARGET_STORAGE}"
echo "old" > "${TARGET_STORAGE}/old.txt"

clear_log
run_case -- bash "${SCRIPT_DIR}/restore.sh" \
  --archive "${ARCHIVE}" --passphrase-file "${TMP}/backup.key" \
  --database-url "${DB_URL}" --storage-dir "${TARGET_STORAGE}" --confirm
check_rc_nonzero "restore refuses bare --confirm for production DB"
check_contains "refusal instructs --confirm-target" "${OUT}" '--confirm-target inpartner_lms'
check_contains "target summary printed" "${OUT}" 'target database: inpartner_lms'
check_not_contains "password never printed" "${OUT}" 'secret'
log_not_contains "pg_restore not called on bare --confirm" 'pg_restore'
check_file "storage untouched after refused restore" "${TARGET_STORAGE}/old.txt"

clear_log
run_case -- bash "${SCRIPT_DIR}/restore.sh" \
  --archive "${ARCHIVE}" --passphrase-file "${TMP}/backup.key" \
  --database-url "${DB_URL}" --storage-dir "${TARGET_STORAGE}" \
  --confirm-target wrong_db
check_rc_nonzero "restore refuses wrong --confirm-target"
check_contains "mismatch message" "${OUT}" 'does not match target database'
log_not_contains "pg_restore not called on wrong confirm-target" 'pg_restore'

clear_log
run_case -- bash "${SCRIPT_DIR}/restore.sh" \
  --archive "${ARCHIVE}" --passphrase-file "${TMP}/backup.key" \
  --database-url "${DB_URL}" --storage-dir "${TARGET_STORAGE}" \
  --confirm-target inpartner_lms --dry-run
check_rc_zero "dry-run passes for correct target"
check_contains "dry-run reported" "${OUT}" 'DRY-RUN OK'
log_contains "dry-run validates dump via pg_restore --list" 'pg_restore --list'
log_not_contains "dry-run does not restore DB" '--dbname'
log_not_contains "dry-run takes no pre-restore backup" 'pg_dump'
check_file "dry-run leaves storage untouched" "${TARGET_STORAGE}/old.txt"
check_no_file "dry-run creates no pre-restore dir" "${TMP}/backups/pre-restore"

clear_log
run_case -- bash "${SCRIPT_DIR}/restore.sh" \
  --archive "${ARCHIVE}" --passphrase-file "${TMP}/backup.key" \
  --database-url "${DB_URL}" --confirm-target inpartner_lms
check_rc_nonzero "archive with storage but no --storage-dir refused"
check_contains "storage mismatch message" "${OUT}" 'no --storage-dir was given'
log_not_contains "DB untouched on storage mismatch" '--dbname'

clear_log
run_case -- bash "${SCRIPT_DIR}/restore.sh" \
  --archive "${ARCHIVE_DBONLY}" --passphrase-file "${TMP}/backup.key" \
  --database-url "${DB_URL}" --storage-dir "${TARGET_STORAGE}" \
  --confirm-target inpartner_lms
check_rc_nonzero "--storage-dir with storage-less archive refused"
check_contains "storage-less archive message" "${OUT}" 'contains no storage files'
log_not_contains "DB untouched on storage-less archive" '--dbname'

clear_log
run_case FAKE_PG_RESTORE_LIST_FAIL=1 -- bash "${SCRIPT_DIR}/restore.sh" \
  --archive "${ARCHIVE}" --passphrase-file "${TMP}/backup.key" \
  --database-url "${DB_URL}" --storage-dir "${TARGET_STORAGE}" \
  --confirm-target inpartner_lms --dry-run
check_rc_nonzero "invalid db.dump refused at pg_restore --list"
log_not_contains "DB untouched when dump invalid" '--dbname'

clear_log
run_case FAKE_PG_DUMP_FAIL=1 -- bash "${SCRIPT_DIR}/restore.sh" \
  --archive "${ARCHIVE}" --passphrase-file "${TMP}/backup.key" \
  --database-url "${DB_URL}" --storage-dir "${TARGET_STORAGE}" \
  --confirm-target inpartner_lms
check_rc_nonzero "pre-restore backup failure aborts restore"
check_contains "abort message" "${OUT}" 'pre-restore safety backup FAILED'
log_not_contains "pg_restore restore not called when safety backup fails" '--dbname'
check_file "storage untouched when safety backup fails" "${TARGET_STORAGE}/old.txt"

clear_log
run_case -- bash "${SCRIPT_DIR}/restore.sh" \
  --archive "${ARCHIVE}" --passphrase-file "${TMP}/backup.key" \
  --database-url "${DB_URL}" --storage-dir "${TARGET_STORAGE}" \
  --confirm-target inpartner_lms
check_rc_zero "full restore succeeds with correct confirmation"
PRE_DIR="$(printf '%s\n' "${OUT}" | sed -n 's/^PRE_RESTORE_BACKUP_DIR=//p' | tail -n 1)"
check_file "pre-restore safety dump exists" "${PRE_DIR}/db.dump"
check_file "pre-restore safety checksums exist" "${PRE_DIR}/SHA256SUMS"
check_file "pre-restore safety storage tar exists" "${PRE_DIR}/storage.tar.gz"
check_file "storage restored from archive" "${TARGET_STORAGE}/cert.txt"
check_no_file "old storage file replaced" "${TARGET_STORAGE}/old.txt"
log_contains "pg_restore restore called" '--dbname'

clear_log
run_case -- bash "${SCRIPT_DIR}/restore.sh" \
  --archive "${ARCHIVE}" --passphrase-file "${TMP}/backup.key" \
  --database-url "postgres://inpartner:secret@127.0.0.1:5432/inpartner_lms_drill_20261220120000" \
  --storage-dir "${TMP}/drill_storage" --confirm --dry-run
check_rc_zero "legacy --confirm accepted for *_drill_* scratch DB (drill compat)"

run_case -- bash "${SCRIPT_DIR}/restore.sh" \
  --archive "${ARCHIVE}" --passphrase-file "${TMP}/backup.key" \
  --database-url "postgres://inpartner:secret@127.0.0.1:5432/inpartner_lms_test" \
  --storage-dir "${TMP}/test_storage" --confirm --dry-run
check_rc_zero "legacy --confirm accepted for *_test DB"

echo "== rollback guards =="
printf 'fake-backup-archive\n' > "${TMP}/predeploy.tar.enc"
(cd "${TMP}" && sha256sum predeploy.tar.enc > predeploy.tar.enc.sha256)
printf 'fake-backup-archive\n' > "${TMP}/nosidecar.tar.enc"
printf 'fake-backup-archive\n' > "${TMP}/badsidecar.tar.enc"
echo "0000000000000000000000000000000000000000000000000000000000000000  badsidecar.tar.enc" \
  > "${TMP}/badsidecar.tar.enc.sha256"
cat > "${TMP}/prod.env" <<EOF
APP_ENV=production
APP_TIMEZONE=Asia/Jakarta
DATABASE_URL=${DB_URL}
EOF
cat > "${TMP}/test.env" <<EOF
APP_ENV=test
APP_TIMEZONE=Asia/Jakarta
DATABASE_URL=${DB_URL}
EOF

clear_log
run_case -- bash "${SCRIPT_DIR}/rollback.sh" v1.0.0 --migrate-down
check_rc_nonzero "migrate-down without confirmation/backup refused"
check_contains "refusal names --confirm-schema-rollback" "${OUT}" '--confirm-schema-rollback v1.0.0'
check_contains "destructive warning shown" "${OUT}" 'down 00001 drops 23 tables'
log_not_contains "systemctl not called on refused migrate-down" 'systemctl'

run_case -- bash "${SCRIPT_DIR}/rollback.sh" v1.0.0 --migrate-down \
  --confirm-schema-rollback v9.9.9 --backup-file "${TMP}/predeploy.tar.enc"
check_rc_nonzero "migrate-down with mismatched confirmation refused"

run_case -- bash "${SCRIPT_DIR}/rollback.sh" v1.0.0 --migrate-down \
  --confirm-schema-rollback v1.0.0
check_rc_nonzero "migrate-down without --backup-file refused"
check_contains "refusal names --backup-file" "${OUT}" '--backup-file'

run_case -- bash "${SCRIPT_DIR}/rollback.sh" v1.0.0 --migrate-down \
  --confirm-schema-rollback v1.0.0 --backup-file "${TMP}/does-not-exist.tar.enc"
check_rc_nonzero "migrate-down with missing backup file refused"

run_case -- bash "${SCRIPT_DIR}/rollback.sh" v1.0.0 --migrate-down \
  --confirm-schema-rollback v1.0.0 --backup-file "${TMP}/nosidecar.tar.enc" \
  --env-file "${TMP}/prod.env"
check_rc_nonzero "production migrate-down without checksum sidecar refused"
check_contains "sidecar requirement message" "${OUT}" 'checksum sidecar'

run_case -- bash "${SCRIPT_DIR}/rollback.sh" v1.0.0 --migrate-down \
  --confirm-schema-rollback v1.0.0 --backup-file "${TMP}/badsidecar.tar.enc" \
  --env-file "${TMP}/test.env"
check_rc_nonzero "migrate-down with bad backup checksum refused"
check_contains "checksum failure message" "${OUT}" 'checksum verification FAILED'

APP_ROOT="${TMP}/app"
mkdir -p "${APP_ROOT}/releases/v1.0.0" "${APP_ROOT}/releases/v2.0.0"
printf '#!/bin/sh\nexit 0\n' > "${APP_ROOT}/releases/v1.0.0/server"
printf '#!/bin/sh\nexit 0\n' > "${APP_ROOT}/releases/v2.0.0/server"
cat > "${APP_ROOT}/releases/v2.0.0/migrate" <<'EOF'
#!/usr/bin/env bash
echo "migrate $* ALLOW=${ALLOW_PRODUCTION_MIGRATE_DOWN:-}" >> "${STUB_LOG}"
exit 0
EOF
chmod +x "${APP_ROOT}/releases/v1.0.0/server" "${APP_ROOT}/releases/v2.0.0/server" \
  "${APP_ROOT}/releases/v2.0.0/migrate"
ln -sfn "${APP_ROOT}/releases/v2.0.0" "${APP_ROOT}/current"

clear_log
run_case "INPARTNER_APP_ROOT=${APP_ROOT}" INPARTNER_HEALTH_ATTEMPTS=2 INPARTNER_HEALTH_INTERVAL=0 -- \
  bash "${SCRIPT_DIR}/rollback.sh" v1.0.0
check_rc_zero "app-only rollback succeeds"
check_contains "schema untouched stated" "${OUT}" 'Schema: NOT touched'
log_contains "service restarted" 'systemctl restart'
log_not_contains "migrate not run for app-only rollback" 'migrate down'
if [[ "$(basename "$(readlink "${APP_ROOT}/current")")" == "v1.0.0" ]]; then
  ok "current symlink switched to v1.0.0"
else
  not_ok "current symlink switched to v1.0.0"
fi

ln -sfn "${APP_ROOT}/releases/v2.0.0" "${APP_ROOT}/current"
clear_log
run_case "INPARTNER_APP_ROOT=${APP_ROOT}" INPARTNER_HEALTH_ATTEMPTS=2 INPARTNER_HEALTH_INTERVAL=0 -- \
  bash "${SCRIPT_DIR}/rollback.sh" v1.0.0 --migrate-down \
  --confirm-schema-rollback v1.0.0 --backup-file "${TMP}/predeploy.tar.enc" \
  --env-file "${TMP}/test.env"
check_rc_zero "guarded migrate-down rollback succeeds"
log_contains "migrate down ran with production override token" \
  'migrate down ALLOW=I_UNDERSTAND_SCHEMA_ROLLBACK'

echo "== backup alert =="
mkdir -p "${TMP}/alert_backups"
printf 'timestamp_utc=2026-12-20T00:00:00Z\nhostname=testhost\nstage=dump\nexit_code=1\n' \
  > "${TMP}/alert_backups/.last-backup-failed"
cat > "${TMP}/alert.env" <<EOF
ALERT_WEBHOOK_URL=https://hooks.example.invalid/alert
BACKUP_LOCAL_DIR=${TMP}/alert_backups
APP_TIMEZONE=Asia/Jakarta
EOF
clear_log
run_case -- bash "${SCRIPT_DIR}/backup-alert.sh" --env-file "${TMP}/alert.env"
check_rc_zero "backup-alert succeeds with webhook"
check_contains "alert logged loudly" "${OUT}" 'ALERT: inpartner-lms-backup.service FAILED'
check_contains "alert names failed stage" "${OUT}" 'stage: dump'
log_contains "alert webhook POST attempted" 'https://hooks.example.invalid/alert'

printf 'BACKUP_LOCAL_DIR=%s\n' "${TMP}/alert_backups" > "${TMP}/alert_nowebhook.env"
run_case -- bash "${SCRIPT_DIR}/backup-alert.sh" --env-file "${TMP}/alert_nowebhook.env"
check_rc_zero "backup-alert without webhook still logs"
check_contains "journal-only note" "${OUT}" 'journal log only'

run_case FAKE_CURL_FAIL=1 -- bash "${SCRIPT_DIR}/backup-alert.sh" --env-file "${TMP}/alert.env"
check_rc_nonzero "backup-alert reports webhook delivery failure"
check_contains "webhook failure message" "${OUT}" 'webhook delivery FAILED'

echo "== deploy =="
DEPLOY_ROOT="${TMP}/deploy_app"
mkdir -p "${DEPLOY_ROOT}/scripts" "${DEPLOY_ROOT}/releases/v1.0.0" "${TMP}/artifact"
printf '#!/bin/sh\nexit 0\n' > "${DEPLOY_ROOT}/releases/v1.0.0/server"
chmod +x "${DEPLOY_ROOT}/releases/v1.0.0/server"
ln -sfn "${DEPLOY_ROOT}/releases/v1.0.0" "${DEPLOY_ROOT}/current"
cat > "${DEPLOY_ROOT}/scripts/backup.sh" <<'EOF'
#!/usr/bin/env bash
echo "backup.sh $*" >> "${STUB_LOG}"
echo "BACKUP_FILE=/fake/pre-deploy.tar.enc"
exit 0
EOF
printf '#!/bin/sh\nexit 0\n' > "${TMP}/artifact/server"
printf '#!/bin/sh\nexit 0\n' > "${TMP}/artifact/seed"
cat > "${TMP}/artifact/migrate" <<'EOF'
#!/usr/bin/env bash
echo "artifact-migrate $*" >> "${STUB_LOG}"
exit 0
EOF
chmod +x "${DEPLOY_ROOT}/scripts/backup.sh" "${TMP}/artifact/server" \
  "${TMP}/artifact/seed" "${TMP}/artifact/migrate"
cat > "${TMP}/app.env" <<EOF
APP_ENV=production
APP_BASE_URL=https://lms.example.invalid
APP_TIMEZONE=Asia/Jakarta
DATABASE_URL=${DB_URL}
STORAGE_DIR=${TMP}/storage_src
EOF
printf 'OFFSITE_TOOL=rclone\nOFFSITE_REMOTE=fake:bucket\n' > "${TMP}/backup.env"
DEPLOY_ENV=(
  "INPARTNER_APP_ROOT=${DEPLOY_ROOT}"
  "INPARTNER_ENV_FILE=${TMP}/app.env"
  "INPARTNER_BACKUP_ENV=${TMP}/backup.env"
  "INPARTNER_PRE_DEPLOY_BACKUP_DIR=${TMP}/predeploy"
  INPARTNER_HEALTH_ATTEMPTS=2
  INPARTNER_HEALTH_INTERVAL=0
)

clear_log
run_case "${DEPLOY_ENV[@]}" -- \
  bash "${SCRIPT_DIR}/deploy-release.sh" v2.0.0 "${TMP}/artifact"
check_rc_zero "deploy succeeds"
log_contains "pre-deploy snapshot taken" 'backup.sh --output-dir'
log_not_contains "pre-deploy snapshot is FULL, not --db-only" '--db-only'
log_contains "migrate up ran" 'artifact-migrate up'
if [[ "$(basename "$(readlink "${DEPLOY_ROOT}/current")")" == "v2.0.0" ]]; then
  ok "current symlink switched to v2.0.0"
else
  not_ok "current symlink switched to v2.0.0"
fi
check_contains "previous release recorded" "$(cat "${DEPLOY_ROOT}/.previous_release")" 'v1.0.0'

clear_log
run_case "${DEPLOY_ENV[@]}" FAKE_CURL_HEALTH=fail -- \
  bash "${SCRIPT_DIR}/deploy-release.sh" v3.0.0 "${TMP}/artifact"
check_rc_nonzero "deploy health failure exits nonzero"
check_contains "health failure names previous version" "${OUT}" 'Previous version: v2.0.0'
check_contains "schema not auto-rolled-back stated" "${OUT}" 'NOT automatically rolled back'
check_contains "manual rollback command given" "${OUT}" 'rollback.sh v2.0.0'

echo
echo "ops_guard_test: ${PASS} passed, ${FAIL} failed"
if [[ "${FAIL}" -gt 0 ]]; then
  exit 1
fi
