#!/usr/bin/env bash
# INPARTNER LMS — Ops guard tests (backup / restore / rollback / deploy /
# drill / monitor / alert).
#
# Self-contained: stub pg_dump/pg_restore/psql/curl/systemctl/rclone/aws on
# a temporary PATH; the real `ops` AEAD binary is built with Go (or taken
# from $INPARTNER_OPS_BIN). Needs no root, no network, no database.
# Run: bash deploy/scripts/ops_guard_test.sh
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/../.." && pwd)"
TMP="$(mktemp -d)"
STUB_BIN="${TMP}/bin"
STUB_LOG="${TMP}/stub.log"
CURL_STDIN_LOG="${TMP}/curl-stdin.log"
SERVICE_STATE="${TMP}/service-state"
mkdir -p "${STUB_BIN}"
: > "${STUB_LOG}"
: > "${CURL_STDIN_LOG}"
echo "inactive" > "${SERVICE_STATE}"
trap 'rm -rf "${TMP}"' EXIT

PASS=0
FAIL=0
OUT=""
RC=0

ok() { PASS=$((PASS + 1)); echo "ok - $1"; }
not_ok() { FAIL=$((FAIL + 1)); echo "FAIL - $1" >&2; }
check_contains() {
  if [[ "$2" == *"$3"* ]]; then ok "$1"; else
    not_ok "$1 (missing: $3)"; echo "--- output ---" >&2; echo "$2" >&2; echo "--------------" >&2
  fi
}
check_not_contains() {
  if [[ "$2" != *"$3"* ]]; then ok "$1"; else
    not_ok "$1 (unexpected: $3)"; echo "--- output ---" >&2; echo "$2" >&2; echo "--------------" >&2
  fi
}
check_rc_zero() {
  if [[ "${RC}" -eq 0 ]]; then ok "$1"; else
    not_ok "$1 (rc=${RC})"; echo "--- output ---" >&2; echo "${OUT}" >&2; echo "--------------" >&2
  fi
}
check_rc_nonzero() {
  if [[ "${RC}" -ne 0 ]]; then ok "$1"; else
    not_ok "$1 (rc=0)"; echo "--- output ---" >&2; echo "${OUT}" >&2; echo "--------------" >&2
  fi
}
check_file() { if [[ -f "$2" ]]; then ok "$1"; else not_ok "$1 (no file: $2)"; fi; }
check_no_file() { if [[ ! -e "$2" ]]; then ok "$1"; else not_ok "$1 (unexpected file: $2)"; fi; }
clear_log() { : > "${STUB_LOG}"; : > "${CURL_STDIN_LOG}"; }
log_contains() {
  if grep -Fq -- "$2" "${STUB_LOG}"; then ok "$1"; else
    not_ok "$1 (stub log missing: $2)"; echo "--- stub log ---" >&2; cat "${STUB_LOG}" >&2; echo "----------------" >&2
  fi
}
log_not_contains() {
  if ! grep -Fq -- "$2" "${STUB_LOG}"; then ok "$1"; else
    not_ok "$1 (stub log unexpectedly contains: $2)"; echo "--- stub log ---" >&2; cat "${STUB_LOG}" >&2; echo "----------------" >&2
  fi
}
# log_order <desc> <first> <second>: first occurrence of $2 precedes $3.
log_order() {
  local a b
  a="$(grep -n -F -- "$2" "${STUB_LOG}" | head -n 1 | cut -d: -f1)"
  b="$(grep -n -F -- "$3" "${STUB_LOG}" | head -n 1 | cut -d: -f1)"
  if [[ -n "${a}" && -n "${b}" && "${a}" -lt "${b}" ]]; then ok "$1"; else
    not_ok "$1 (order: '$2' at ${a:-none}, '$3' at ${b:-none})"
    echo "--- stub log ---" >&2; cat "${STUB_LOG}" >&2; echo "----------------" >&2
  fi
}

# run_case VAR=value ... -- command ...
run_case() {
  local -a envs=()
  while [[ $# -gt 0 && "$1" != "--" ]]; do
    envs+=("$1"); shift
  done
  shift
  if [[ ${#envs[@]} -gt 0 ]]; then
    OUT="$(env -i PATH="${STUB_BIN}:/usr/bin:/bin" HOME="${TMP}" TMPDIR="${TMP}" \
      STUB_LOG="${STUB_LOG}" CURL_STDIN_LOG="${CURL_STDIN_LOG}" \
      SERVICE_STATE="${SERVICE_STATE}" INPARTNER_OPS_BIN="${OPS_BIN}" \
      INPARTNER_APP_USER="$(id -un)" INPARTNER_APP_GROUP="$(id -gn)" \
      "${envs[@]}" "$@" 2>&1)"
  else
    OUT="$(env -i PATH="${STUB_BIN}:/usr/bin:/bin" HOME="${TMP}" TMPDIR="${TMP}" \
      STUB_LOG="${STUB_LOG}" CURL_STDIN_LOG="${CURL_STDIN_LOG}" \
      SERVICE_STATE="${SERVICE_STATE}" INPARTNER_OPS_BIN="${OPS_BIN}" \
      INPARTNER_APP_USER="$(id -un)" INPARTNER_APP_GROUP="$(id -gn)" \
      "$@" 2>&1)"
  fi
  RC=$?
}

# --- Real ops binary (AEAD) ---------------------------------------------------
OPS_BIN="${INPARTNER_OPS_BIN:-}"
if [[ -z "${OPS_BIN}" || ! -x "${OPS_BIN}" ]]; then
  if command -v go >/dev/null 2>&1; then
    OPS_BIN="${TMP}/ops"
    (cd "${ROOT_DIR}" && go build -o "${OPS_BIN}" ./cmd/ops) || {
      echo "FAIL - could not build cmd/ops for guard tests" >&2; exit 1;
    }
  elif [[ -x "${ROOT_DIR}/bin/ops" ]]; then
    OPS_BIN="${ROOT_DIR}/bin/ops"
  else
    echo "FAIL - ops binary required: install Go or set INPARTNER_OPS_BIN" >&2
    exit 1
  fi
fi

# --- Stubs ---------------------------------------------------------------------
cat > "${STUB_BIN}/pg_dump" <<'STUB'
#!/usr/bin/env bash
echo "pg_dump $* PGDATABASE=${PGDATABASE:-} PGHOST=${PGHOST:-}" >> "${STUB_LOG}"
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
    echo "TOC entry fake"; exit 0
  fi
done
if [[ "${FAKE_PG_RESTORE_FAIL:-}" == "1" ]]; then echo "fake pg_restore failure" >&2; exit 1; fi
exit 0
STUB
cat > "${STUB_BIN}/psql" <<'STUB'
#!/usr/bin/env bash
echo "psql $* PGDATABASE=${PGDATABASE:-}" >> "${STUB_LOG}"
args="$*"
case "${args}" in
  *has_table_privilege*)
    if [[ "${args}" == *"audit_logs"* ]]; then
      echo "${FAKE_AUDIT_TAMPER:-f}"
    else
      echo "ok"
    fi
    ;;
  *goose_db_version*) echo "${FAKE_SCHEMA_VERSION:-9}" ;;
  *rolcreatedb*) echo "${FAKE_CREATEDB:-t}" ;;
  *COUNT*) echo 3 ;;
  *) echo 3 ;;
esac
exit 0
STUB
cat > "${STUB_BIN}/curl" <<'STUB'
#!/usr/bin/env bash
echo "curl $*" >> "${STUB_LOG}"
for a in "$@"; do
  if [[ "${a}" == "--config" ]]; then
    cat >> "${CURL_STDIN_LOG}"
    if [[ "${FAKE_CURL_FAIL:-}" == "1" ]]; then exit 22; fi
    exit 0
  fi
done
if [[ "${FAKE_CURL_FAIL:-}" == "1" ]]; then exit 22; fi
if [[ "${FAKE_CURL_HEALTH:-}" == "fail" ]]; then
  echo '{"status":"error","database":"down","version":"none"}'
else
  echo "{\"status\":\"ok\",\"database\":\"up\",\"version\":\"${FAKE_HEALTH_VERSION:-dev}\"}"
fi
STUB
cat > "${STUB_BIN}/systemctl" <<'STUB'
#!/usr/bin/env bash
echo "systemctl $*" >> "${STUB_LOG}"
cmd="${1:-}"
case "${cmd}" in
  is-active)
    if [[ "$(cat "${SERVICE_STATE}" 2>/dev/null)" == "active" ]]; then
      [[ "$*" == *"--quiet"* ]] || echo "active"
      exit 0
    fi
    [[ "$*" == *"--quiet"* ]] || echo "inactive"
    exit 3
    ;;
  stop)
    if [[ "${FAKE_STOP_FAIL:-}" == "1" ]]; then echo "fake stop failure" >&2; exit 1; fi
    echo "inactive" > "${SERVICE_STATE}"
    ;;
  start|restart)
    echo "active" > "${SERVICE_STATE}"
    ;;
  show)
    if [[ "$*" == *"LoadState"* ]]; then echo "loaded"; else echo "${FAKE_NRESTARTS:-0}"; fi
    ;;
esac
exit 0
STUB
cat > "${STUB_BIN}/journalctl" <<'STUB'
#!/usr/bin/env bash
echo "journalctl $*" >> "${STUB_LOG}"
echo "fake journal output"
exit 0
STUB
cat > "${STUB_BIN}/rclone" <<'STUB'
#!/usr/bin/env bash
echo "rclone $*" >> "${STUB_LOG}"
cmd="${1:-}"
case "${cmd}" in
  listremotes) echo "r2:" ;;
  copy)
    src="$2"; dst="$3"
    # Record the copied file size for lsjson verification.
    mkdir -p "${TMPDIR}/rclone-remote"
    cp "${src}" "${TMPDIR}/rclone-remote/$(basename "${src}")" 2>/dev/null || true
    ;;
  lsjson)
    last="${@: -1}"
    f="${TMPDIR}/rclone-remote/$(basename "${last}")"
    size="$(stat -c '%s' "${f}" 2>/dev/null || echo 0)"
    if [[ "${FAKE_RCLONE_SIZE_MISMATCH:-}" == "1" ]]; then size=1; fi
    echo "{\"Path\":\"$(basename "${last}")\",\"Size\":${size}}"
    ;;
  hashsum)
    last="${@: -1}"
    f="${TMPDIR}/rclone-remote/$(basename "${last}")"
    if [[ -f "${f}" ]]; then sha256sum "${f}"; else echo "unsupported" >&2; exit 1; fi
    ;;
  lsf)
    printf '%s\n' \
      'inpartner-lms-20261220T000000Z.tar.enc' \
      'inpartner-lms-20261219T000000Z.tar.enc' \
      'inpartner-lms-20261218T000000Z.tar.enc' \
      'inpartner-lms-20200101T000000Z.tar.enc'
    ;;
  delete) ;;
esac
exit 0
STUB
cat > "${STUB_BIN}/aws" <<'STUB'
#!/usr/bin/env bash
echo "aws $*" >> "${STUB_LOG}"
args="$*"
case "${args}" in
  *"s3 cp"*)
    src=""
    for a in "$@"; do case "${a}" in s3://*) ;; /*) src="${a}" ;; esac; done
    if [[ -n "${src}" && -f "${src}" ]]; then
      mkdir -p "${TMPDIR}/aws-remote"
      cp "${src}" "${TMPDIR}/aws-remote/$(basename "${src}")"
      sha256sum "${src}" | awk '{print $1}' > "${TMPDIR}/aws-remote/$(basename "${src}").hexsha"
    fi
    ;;
  *head-object*)
    key=""
    prev=""
    for a in "$@"; do [[ "${prev}" == "--key" ]] && key="${a}"; prev="${a}"; done
    f="${TMPDIR}/aws-remote/$(basename "${key}")"
    size="$(stat -c '%s' "${f}" 2>/dev/null || echo 0)"
    hexsha="$(cat "${f}.hexsha" 2>/dev/null || echo "")"
    b64="$(printf '%s' "${hexsha}" | python3 -c 'import sys,base64; print(base64.b64encode(bytes.fromhex(sys.stdin.read().strip())).decode())' 2>/dev/null)"
    echo "{\"ContentLength\": ${size}, \"ChecksumSHA256\": \"${b64}\"}"
    ;;
  *list-objects-v2*)
    if [[ "${args}" == *"NextContinuationToken"* ]]; then
      echo "None"
    elif [[ "${args}" == *"ends_with"* ]]; then
      echo "prod/inpartner-lms-20261220T000000Z.tar.enc prod/inpartner-lms-20261219T000000Z.tar.enc prod/inpartner-lms-20261218T000000Z.tar.enc prod/inpartner-lms-20200101T000000Z.tar.enc"
    elif [[ "${args}" == *"sort_by"* ]]; then
      echo "prod/inpartner-lms-20261220T000000Z.tar.enc"
    else
      echo "prod/inpartner-lms-20200101T000000Z.tar.enc"
    fi
    ;;
  *"s3 rm"*) ;;
esac
exit 0
STUB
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
check_contains "APP_TIMEZONE loaded" "${OUT}" 'APP_TIMEZONE=[Asia/Jakarta]'
check_contains "non-allowlisted var not exported" "${OUT}" 'NOT_ALLOWED=[UNSET]'
check_not_contains "PATH in env file cannot hijack" "${OUT}" 'PATH=[/evil]'
check_no_file "command substitution not executed" "${TMP}/envtest/pwned1"

cat > "${TMP}/envtest/probe_known.sh" <<'EOF'
#!/usr/bin/env bash
set -u
source "$1/env-lib.sh"
load_env_file "$2" || exit 3
printf 'APP_TIMEZONE=[%s]\n' "${APP_TIMEZONE:-UNSET}"
printf 'API_DOCS_ENABLED=[%s]\n' "${API_DOCS_ENABLED:-UNSET}"
printf 'SESSION_IDLE_TIMEOUT_MINUTES=[%s]\n' "${SESSION_IDLE_TIMEOUT_MINUTES:-UNSET}"
printf 'AWS_ACCESS_KEY_ID=[%s]\n' "${AWS_ACCESS_KEY_ID:-UNSET}"
printf 'CUSTOM_X=[%s]\n' "${CUSTOM_X:-UNSET}"
printf 'PATH=[%s]\n' "${PATH}"
EOF
printf 'CUSTOM_X=1\nAPP_TIMEZONE=UTC\nAPI_DOCS_ENABLED=false\nSESSION_IDLE_TIMEOUT_MINUTES=45\nAWS_ACCESS_KEY_ID=AKIAEXAMPLE\nPATH=/evil\n' > "${TMP}/envtest/known.env"
run_case -- bash "${TMP}/envtest/probe_known.sh" "${SCRIPT_DIR}" "${TMP}/envtest/known.env"
check_rc_zero "env parser without allowlist loads known vars"
check_contains "API_DOCS_ENABLED known" "${OUT}" 'API_DOCS_ENABLED=[false]'
check_contains "SESSION_IDLE_TIMEOUT_MINUTES known" "${OUT}" 'SESSION_IDLE_TIMEOUT_MINUTES=[45]'
check_contains "AWS_ACCESS_KEY_ID known" "${OUT}" 'AWS_ACCESS_KEY_ID=[AKIAEXAMPLE]'
check_contains "unknown var ignored without allowlist" "${OUT}" 'CUSTOM_X=[UNSET]'
check_not_contains "PATH ignored without allowlist" "${OUT}" 'PATH=[/evil]'

printf 'GOOD=1\nBAD LINE HERE\n' > "${TMP}/envtest/bad.env"
run_case -- bash "${TMP}/envtest/probe_known.sh" "${SCRIPT_DIR}" "${TMP}/envtest/bad.env"
check_rc_nonzero "malformed env line rejected"
check_contains "malformed error names file and line" "${OUT}" 'bad.env:2'

echo "== DSN parsing (secret handling) =="
cat > "${TMP}/envtest/dsn_probe.sh" <<'EOF'
#!/usr/bin/env bash
set -u
source "$1/env-lib.sh"
ops_parse_database_url "$2" || exit 3
printf 'TARGET=%s\n' "$(ops_target_id)"
printf 'PGDATABASE=%s PGHOST=%s PGPORT=%s PGUSER=%s PGSSLMODE=%s\n' \
  "${PGDATABASE:-}" "${PGHOST:-}" "${PGPORT:-}" "${PGUSER:-}" "${PGSSLMODE:-}"
EOF
run_case -- bash "${TMP}/envtest/dsn_probe.sh" "${SCRIPT_DIR}" \
  "postgres://inpartner:p%40ss%3Aword@db.internal:5433/inpartner_lms?sslmode=require"
check_rc_zero "DSN parses"
check_contains "target binds host:port/db" "${OUT}" 'TARGET=db.internal:5433/inpartner_lms'
check_contains "PG vars set" "${OUT}" 'PGDATABASE=inpartner_lms PGHOST=db.internal PGPORT=5433 PGUSER=inpartner PGSSLMODE=require'
check_not_contains "password never printed" "${OUT}" 'p@ss'
run_case -- bash "${TMP}/envtest/dsn_probe.sh" "${SCRIPT_DIR}" \
  "postgres://inpartner:secret@127.0.0.1:5432/inpartner_lms?host=evil.example"
check_rc_nonzero "retargeting query param refused"
check_contains "refusal names parameter" "${OUT}" "unsupported database URL query parameter 'host'"

echo "== backup guards =="
mkdir -p "${TMP}/storage_src/materials"
echo "certificate-bytes" > "${TMP}/storage_src/cert.txt"
echo "material-bytes" > "${TMP}/storage_src/materials/a.pdf"
printf 'test-passphrase-0123456789\n' > "${TMP}/backup.key"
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
log_not_contains "pg_dump not called when OFFSITE_TOOL unset" 'pg_dump'
check_file "failure marker written" "${TMP}/out_unset/.last-backup-failed"

clear_log
run_case "${BASE_ENV[@]}" APP_ENV=production OFFSITE_TOOL=none -- \
  bash "${SCRIPT_DIR}/backup.sh" --output-dir "${TMP}/out_prod"
check_rc_nonzero "backup refuses none + APP_ENV=production"
log_not_contains "pg_dump not called for production none" 'pg_dump'

# Full backup with missing storage fails hard BEFORE dumping.
clear_log
run_case "DATABASE_URL=${DB_URL}" "STORAGE_DIR=${TMP}/does-not-exist" \
  "BACKUP_ENCRYPTION_PASSPHRASE_FILE=${TMP}/backup.key" \
  APP_ENV=test OFFSITE_TOOL=none BACKUP_REQUIRE_OFFSITE=0 -- \
  bash "${SCRIPT_DIR}/backup.sh" --output-dir "${TMP}/out_nostorage"
check_rc_nonzero "full backup fails hard when storage missing"
check_contains "storage-missing message" "${OUT}" 'Refusing to silently produce a DB-only archive'
log_not_contains "pg_dump not called when storage missing" 'pg_dump'

# Webhook URL must not appear in argv (curl stdin config instead).
clear_log
run_case "${BASE_ENV[@]}" APP_ENV=test OFFSITE_TOOL=none BACKUP_REQUIRE_OFFSITE=1 \
  ALERT_WEBHOOK_URL=https://hooks.example.invalid/SECRETTOKEN -- \
  bash "${SCRIPT_DIR}/backup.sh" --output-dir "${TMP}/out_alert"
check_rc_nonzero "backup failure with webhook still fails"
log_not_contains "webhook URL not in argv" 'SECRETTOKEN'
if grep -Fq 'SECRETTOKEN' "${CURL_STDIN_LOG}"; then
  ok "webhook URL passed via curl stdin config"
else
  not_ok "webhook URL passed via curl stdin config"
fi

clear_log
run_case "${BASE_ENV[@]}" APP_ENV=test OFFSITE_TOOL=none BACKUP_REQUIRE_OFFSITE=0 -- \
  bash "${SCRIPT_DIR}/backup.sh" --output-dir "${TMP}/backups"
check_rc_zero "explicit none + no requirement succeeds (drill/test)"
ARCHIVE="$(printf '%s\n' "${OUT}" | sed -n 's/^BACKUP_FILE=//p' | tail -n 1)"
check_file "full backup archive created" "${ARCHIVE}"
check_file "mandatory sidecar created" "${ARCHIVE}.sha256"
check_file "success marker written" "${TMP}/backups/.last-backup-success"
check_no_file "success leaves no failure marker" "${TMP}/backups/.last-backup-failed"
if head -c 8 "${ARCHIVE}" | grep -q 'INPBAK2'; then
  ok "archive is AEAD v2 format"
else
  not_ok "archive is AEAD v2 format"
fi
log_not_contains "DB password not in pg_dump argv" 'secret'
log_not_contains "DATABASE_URL not in argv" 'postgres://'

run_case "${BASE_ENV[@]}" APP_ENV=test OFFSITE_TOOL=none BACKUP_REQUIRE_OFFSITE=0 -- \
  bash "${SCRIPT_DIR}/backup.sh" --db-only --output-dir "${TMP}/backups_dbonly"
check_rc_zero "db-only backup succeeds"
ARCHIVE_DBONLY="$(printf '%s\n' "${OUT}" | sed -n 's/^BACKUP_FILE=//p' | tail -n 1)"
check_file "db-only backup archive created" "${ARCHIVE_DBONLY}"
check_contains "db-only mode reported" "${OUT}" 'BACKUP_MODE=db-only'
check_contains "db-only has_storage false" "${OUT}" 'BACKUP_HAS_STORAGE=false'

# Symlink inside storage: refuse before dump (archive would be unrestorable).
mkdir -p "${TMP}/storage_link"
echo x > "${TMP}/storage_link/real.txt"
ln -s /etc/hostname "${TMP}/storage_link/evil-link"
clear_log
run_case "DATABASE_URL=${DB_URL}" "STORAGE_DIR=${TMP}/storage_link" \
  "BACKUP_ENCRYPTION_PASSPHRASE_FILE=${TMP}/backup.key" \
  APP_ENV=test OFFSITE_TOOL=none BACKUP_REQUIRE_OFFSITE=0 -- \
  bash "${SCRIPT_DIR}/backup.sh" --output-dir "${TMP}/out_link"
check_rc_nonzero "backup refuses symlink in storage"
check_contains "symlink named" "${OUT}" 'evil-link'
log_not_contains "pg_dump not called when storage has symlink" 'pg_dump'

# World-readable passphrase refused in production before dump.
cp "${TMP}/backup.key" "${TMP}/world.key"
chmod 644 "${TMP}/world.key"
clear_log
run_case "DATABASE_URL=${DB_URL}" "STORAGE_DIR=${TMP}/storage_src" \
  "BACKUP_ENCRYPTION_PASSPHRASE_FILE=${TMP}/world.key" \
  APP_ENV=production OFFSITE_TOOL=rclone OFFSITE_REMOTE=r2:bucket \
  "RCLONE_CONFIG=${TMP}/nope/rclone.conf" -- \
  bash "${SCRIPT_DIR}/backup.sh" --output-dir "${TMP}/out_worldkey"
check_rc_nonzero "backup refuses world-readable passphrase in production"
check_contains "world-readable key message" "${OUT}" 'must be 600 or 400 in production'
log_not_contains "pg_dump not called with world-readable passphrase" 'pg_dump'

# Short passphrase refused before dump.
printf 'short\n' > "${TMP}/short.key"
chmod 600 "${TMP}/short.key"
clear_log
run_case "${BASE_ENV[@]}" "BACKUP_ENCRYPTION_PASSPHRASE_FILE=${TMP}/short.key" \
  APP_ENV=test OFFSITE_TOOL=none BACKUP_REQUIRE_OFFSITE=0 -- \
  bash "${SCRIPT_DIR}/backup.sh" --output-dir "${TMP}/out_shortkey"
check_rc_nonzero "backup refuses short passphrase"
check_contains "passphrase length message" "${OUT}" 'minimum 16'
log_not_contains "pg_dump not called with short passphrase" 'pg_dump'

# Env drift: app env points at another storage dir.
cat > "${TMP}/drift_app.env" <<EOF
APP_ENV=test
STORAGE_DIR=${TMP}/somewhere_else
DATABASE_URL=${DB_URL}
EOF
clear_log
run_case "${BASE_ENV[@]}" APP_ENV=test OFFSITE_TOOL=none BACKUP_REQUIRE_OFFSITE=0 \
  "INPARTNER_ENV_FILE=${TMP}/drift_app.env" -- \
  bash "${SCRIPT_DIR}/backup.sh" --output-dir "${TMP}/out_drift"
check_rc_nonzero "backup refuses env drift vs app env"
check_contains "drift named" "${OUT}" 'drifted from app env'
log_not_contains "pg_dump not called on env drift" 'pg_dump'

# The drill's own backup may differ in APP_ENV, but never in what it reads.
run_case "${BASE_ENV[@]}" APP_ENV=drill OFFSITE_TOOL=none BACKUP_REQUIRE_OFFSITE=0 \
  "INPARTNER_ENV_FILE=${TMP}/drift_app.env" -- \
  bash "${SCRIPT_DIR}/backup.sh" --output-dir "${TMP}/out_drift"
check_contains "APP_ENV drift named" "${OUT}" 'APP_ENV(backup=drill app=test)'
run_case "${BASE_ENV[@]}" APP_ENV=drill OFFSITE_TOOL=none BACKUP_REQUIRE_OFFSITE=0 \
  INPARTNER_DRILL_BACKUP=1 "INPARTNER_ENV_FILE=${TMP}/drift_app.env" -- \
  bash "${SCRIPT_DIR}/backup.sh" --output-dir "${TMP}/out_drift"
check_rc_nonzero "drill backup still refuses storage drift"
check_contains "storage drift named" "${OUT}" 'drifted from app env'
check_not_contains "drill backup may use APP_ENV=drill" "${OUT}" 'APP_ENV(backup=drill'

echo "== backup offsite credentials + verification + retention =="
mkdir -p "${TMP}/rclone-config"
printf '[r2]\ntype = s3\n' > "${TMP}/rclone-config/rclone.conf"
clear_log
run_case "${BASE_ENV[@]}" APP_ENV=production OFFSITE_TOOL=rclone \
  OFFSITE_REMOTE=r2:inpartner-lms-backups/prod \
  "RCLONE_CONFIG=${TMP}/rclone-config/rclone.conf" \
  "RCLONE_CACHE_DIR=${TMP}/rclone-cache" OFFSITE_RETENTION_DAYS=30 -- \
  bash "${SCRIPT_DIR}/backup.sh" --output-dir "${TMP}/backups_rclone"
check_rc_zero "rclone offsite backup succeeds"
log_contains "rclone upload" 'rclone copy'
log_contains "rclone remote verification" 'rclone lsjson'
log_contains "rclone offsite retention" 'rclone delete'
check_contains "offsite verified stated" "${OUT}" 'Offsite copy verified'

clear_log
run_case "${BASE_ENV[@]}" APP_ENV=production OFFSITE_TOOL=rclone \
  OFFSITE_REMOTE=r2:bucket "RCLONE_CONFIG=${TMP}/nope/rclone.conf" -- \
  bash "${SCRIPT_DIR}/backup.sh" --output-dir "${TMP}/backups_rclone_bad"
check_rc_nonzero "rclone missing config fails before dump"
log_not_contains "pg_dump not called when rclone config missing" 'pg_dump'

clear_log
run_case "${BASE_ENV[@]}" APP_ENV=production OFFSITE_TOOL=aws \
  OFFSITE_REMOTE=s3://inpartner-lms-backups/prod AWS_REGION=ap-southeast-3 \
  AWS_ACCESS_KEY_ID=AKIAEXAMPLE AWS_SECRET_ACCESS_KEY=awssecretvalue \
  OFFSITE_RETENTION_DAYS=30 -- \
  bash "${SCRIPT_DIR}/backup.sh" --output-dir "${TMP}/backups_aws"
check_rc_zero "aws offsite backup succeeds"
log_contains "aws upload with checksum" '--checksum-algorithm SHA256'
log_contains "aws remote verification" 'head-object'
log_contains "aws offsite retention prune" 's3 rm'
log_not_contains "aws secret not in argv" 'awssecretvalue'

clear_log
run_case "${BASE_ENV[@]}" APP_ENV=production OFFSITE_TOOL=aws \
  OFFSITE_REMOTE=s3://bucket/prod AWS_REGION=ap-southeast-3 \
  "AWS_SHARED_CREDENTIALS_FILE=${TMP}/nope/credentials" \
  "AWS_CONFIG_FILE=${TMP}/nope/config" -- \
  bash "${SCRIPT_DIR}/backup.sh" --output-dir "${TMP}/backups_aws_bad"
check_rc_nonzero "aws without credentials fails before dump"
log_not_contains "pg_dump not called when aws credentials missing" 'pg_dump'

echo "== restore guards =="
TARGET_STORAGE="${TMP}/target_storage"
mkdir -p "${TARGET_STORAGE}"
echo "old" > "${TARGET_STORAGE}/old.txt"
echo "inactive" > "${SERVICE_STATE}"

clear_log
run_case -- bash "${SCRIPT_DIR}/restore.sh" \
  --archive "${ARCHIVE}" --passphrase-file "${TMP}/backup.key" \
  --database-url "${DB_URL}" --storage-dir "${TARGET_STORAGE}" --confirm
check_rc_nonzero "restore refuses bare --confirm for production DB"
check_contains "refusal instructs bound confirm-target" "${OUT}" '--confirm-target 127.0.0.1:5432/inpartner_lms'
check_not_contains "password never printed" "${OUT}" 'secret'
log_not_contains "pg_restore not called on bare --confirm" 'pg_restore'
check_file "storage untouched after refused restore" "${TARGET_STORAGE}/old.txt"

clear_log
run_case -- bash "${SCRIPT_DIR}/restore.sh" \
  --archive "${ARCHIVE}" --passphrase-file "${TMP}/backup.key" \
  --database-url "${DB_URL}" --storage-dir "${TARGET_STORAGE}" \
  --confirm-target inpartner_lms --confirm-storage "${TARGET_STORAGE}"
check_rc_nonzero "db-name-only confirm refused for non-scratch (host/port binding)"
check_contains "binding message" "${OUT}" 'must bind host and port'

clear_log
run_case -- bash "${SCRIPT_DIR}/restore.sh" \
  --archive "${ARCHIVE}" --passphrase-file "${TMP}/backup.key" \
  --database-url "${DB_URL}" --storage-dir "${TARGET_STORAGE}" \
  --confirm-target 127.0.0.1:5432/inpartner_lms
check_rc_nonzero "storage restore without --confirm-storage refused"
check_contains "confirm-storage message" "${OUT}" '--confirm-storage'

clear_log
run_case -- bash "${SCRIPT_DIR}/restore.sh" \
  --archive "${ARCHIVE}" --passphrase-file "${TMP}/backup.key" \
  --database-url "${DB_URL}" --storage-dir "${TARGET_STORAGE}" \
  --confirm-target 127.0.0.1:5432/inpartner_lms \
  --confirm-storage "${TARGET_STORAGE}" --dry-run
check_rc_zero "dry-run passes for bound target"
check_contains "dry-run reported" "${OUT}" 'DRY-RUN OK'
log_not_contains "dry-run does not restore DB" '--single-transaction'
log_not_contains "dry-run takes no pre-restore backup" 'pg_dump'
check_file "dry-run leaves storage untouched" "${TARGET_STORAGE}/old.txt"

# Missing sidecar: checksum is mandatory.
cp "${ARCHIVE}" "${TMP}/nosidecar.tar.enc"
clear_log
run_case -- bash "${SCRIPT_DIR}/restore.sh" \
  --archive "${TMP}/nosidecar.tar.enc" --passphrase-file "${TMP}/backup.key" \
  --database-url "${DB_URL}" --storage-dir "${TARGET_STORAGE}" \
  --confirm-target 127.0.0.1:5432/inpartner_lms \
  --confirm-storage "${TARGET_STORAGE}" --dry-run
check_rc_nonzero "missing checksum sidecar refused"
check_contains "sidecar mandatory message" "${OUT}" 'mandatory checksum sidecar'

# Tampered archive fails sidecar/AEAD.
cp "${ARCHIVE}" "${TMP}/tampered.tar.enc"
cp "${ARCHIVE}.sha256" "${TMP}/tampered.tar.enc.sha256"
printf 'X' >> "${TMP}/tampered.tar.enc"
clear_log
run_case -- bash "${SCRIPT_DIR}/restore.sh" \
  --archive "${TMP}/tampered.tar.enc" --passphrase-file "${TMP}/backup.key" \
  --database-url "${DB_URL}" --storage-dir "${TARGET_STORAGE}" \
  --confirm-target 127.0.0.1:5432/inpartner_lms \
  --confirm-storage "${TARGET_STORAGE}" --dry-run
check_rc_nonzero "tampered archive refused"

clear_log
run_case -- bash "${SCRIPT_DIR}/restore.sh" \
  --archive "${ARCHIVE}" --passphrase-file "${TMP}/backup.key" \
  --database-url "${DB_URL}" \
  --confirm-target 127.0.0.1:5432/inpartner_lms
check_rc_nonzero "archive with storage but no --storage-dir refused"
check_contains "storage mismatch message" "${OUT}" 'no --storage-dir was given'

clear_log
run_case FAKE_PG_DUMP_FAIL=1 -- bash "${SCRIPT_DIR}/restore.sh" \
  --archive "${ARCHIVE}" --passphrase-file "${TMP}/backup.key" \
  --database-url "${DB_URL}" --storage-dir "${TARGET_STORAGE}" \
  --confirm-target 127.0.0.1:5432/inpartner_lms \
  --confirm-storage "${TARGET_STORAGE}"
check_rc_nonzero "pre-restore backup failure aborts restore"
check_contains "abort message" "${OUT}" 'pre-restore safety backup FAILED'
log_not_contains "pg_restore not called when safety backup fails" '--single-transaction'
check_file "storage untouched when safety backup fails" "${TARGET_STORAGE}/old.txt"

# Service active: restore stops it first, then proceeds.
echo "active" > "${SERVICE_STATE}"
clear_log
run_case -- bash "${SCRIPT_DIR}/restore.sh" \
  --archive "${ARCHIVE}" --passphrase-file "${TMP}/backup.key" \
  --database-url "${DB_URL}" --storage-dir "${TARGET_STORAGE}" \
  --confirm-target 127.0.0.1:5432/inpartner_lms \
  --confirm-storage "${TARGET_STORAGE}"
check_rc_zero "full restore succeeds (service stopped first)"
log_contains "service stopped" 'systemctl stop'
log_order "stop before pg_restore" 'systemctl stop' 'pg_restore --single-transaction'
log_contains "pg_restore single-transaction" '--single-transaction'
log_not_contains "DB password not in pg_restore argv" 'secret'
PRE_FILE="$(printf '%s\n' "${OUT}" | sed -n 's/^PRE_RESTORE_BACKUP_FILE=//p' | tail -n 1)"
check_file "encrypted pre-restore backup exists" "${PRE_FILE}"
check_file "pre-restore sidecar exists" "${PRE_FILE}.sha256"
if head -c 8 "${PRE_FILE}" | grep -q 'INPBAK2'; then
  ok "pre-restore backup is AEAD encrypted (not plaintext)"
else
  not_ok "pre-restore backup is AEAD encrypted (not plaintext)"
fi
check_file "storage restored from archive" "${TARGET_STORAGE}/cert.txt"
check_no_file "old storage file replaced" "${TARGET_STORAGE}/old.txt"

# Restore fails if append-only audit verification detects tamper privilege.
mkdir -p "${TMP}/target_storage_audit"
echo "old" > "${TMP}/target_storage_audit/old.txt"
clear_log
run_case FAKE_AUDIT_TAMPER=t -- bash "${SCRIPT_DIR}/restore.sh" \
  --archive "${ARCHIVE}" --passphrase-file "${TMP}/backup.key" \
  --database-url "${DB_URL}" --storage-dir "${TMP}/target_storage_audit" \
  --confirm-target 127.0.0.1:5432/inpartner_lms \
  --confirm-storage "${TMP}/target_storage_audit"
check_rc_nonzero "restore fails when audit_logs tamper check returns true"
check_contains "audit tamper message" "${OUT}" 'can still tamper with audit_logs'

# Service that cannot be stopped aborts the restore.
mkdir -p "${TMP}/target_storage2"
echo "old" > "${TMP}/target_storage2/old.txt"
echo "active" > "${SERVICE_STATE}"
clear_log
run_case FAKE_STOP_FAIL=1 -- bash "${SCRIPT_DIR}/restore.sh" \
  --archive "${ARCHIVE}" --passphrase-file "${TMP}/backup.key" \
  --database-url "${DB_URL}" --storage-dir "${TMP}/target_storage2" \
  --confirm-target 127.0.0.1:5432/inpartner_lms \
  --confirm-storage "${TMP}/target_storage2"
check_rc_nonzero "restore aborts when service cannot be stopped"
check_contains "still-active message" "${OUT}" 'still active'
log_not_contains "pg_restore not called when service stuck" '--single-transaction'
echo "inactive" > "${SERVICE_STATE}"

# Legacy CBC archive (openssl) still restores, with a loud warning.
LEGACY_DIR="${TMP}/legacy"
mkdir -p "${LEGACY_DIR}/payload"
printf 'fake-custom-dump\n' > "${LEGACY_DIR}/payload/db.dump"
printf 'mode=db-only\nhas_storage=false\n' > "${LEGACY_DIR}/payload/metadata.txt"
(cd "${LEGACY_DIR}/payload" && sha256sum db.dump metadata.txt > SHA256SUMS)
tar -C "${LEGACY_DIR}/payload" -cf "${LEGACY_DIR}/plain.tar" .
openssl enc -aes-256-cbc -pbkdf2 -iter 200000 -salt \
  -pass "file:${TMP}/backup.key" \
  -in "${LEGACY_DIR}/plain.tar" -out "${LEGACY_DIR}/legacy.tar.enc"
(cd "${LEGACY_DIR}" && sha256sum legacy.tar.enc > legacy.tar.enc.sha256)
clear_log
run_case -- bash "${SCRIPT_DIR}/restore.sh" \
  --archive "${LEGACY_DIR}/legacy.tar.enc" --passphrase-file "${TMP}/backup.key" \
  --database-url "${DB_URL}" --db-only \
  --confirm-target 127.0.0.1:5432/inpartner_lms --dry-run
check_rc_zero "legacy CBC archive verifies (dry-run)"
check_contains "legacy warning printed" "${OUT}" 'LEGACY_CBC=1'

# Evil tar (path escape) inside an AEAD archive is rejected.
EVIL_DIR="${TMP}/evil"
mkdir -p "${EVIL_DIR}/payload"
printf 'x' > "${EVIL_DIR}/payload/db.dump"
tar -C "${EVIL_DIR}" -cf "${EVIL_DIR}/evil.tar" --transform 's|payload/db.dump|../evil|' payload/db.dump 2>/dev/null \
  || tar -C "${EVIL_DIR}/payload" -cf "${EVIL_DIR}/evil.tar" ../payload/db.dump
"${OPS_BIN}" encrypt --passphrase-file "${TMP}/backup.key" \
  --in "${EVIL_DIR}/evil.tar" --out "${EVIL_DIR}/evil.tar.enc"
(cd "${EVIL_DIR}" && sha256sum evil.tar.enc > evil.tar.enc.sha256)
clear_log
run_case -- bash "${SCRIPT_DIR}/restore.sh" \
  --archive "${EVIL_DIR}/evil.tar.enc" --passphrase-file "${TMP}/backup.key" \
  --database-url "${DB_URL}" --db-only \
  --confirm-target 127.0.0.1:5432/inpartner_lms --dry-run
check_rc_nonzero "tar path-escape archive rejected"

clear_log
run_case -- bash "${SCRIPT_DIR}/restore.sh" \
  --archive "${ARCHIVE}" --passphrase-file "${TMP}/backup.key" \
  --database-url "postgres://inpartner:secret@127.0.0.1:5432/inpartner_lms_drill_20261220" \
  --storage-dir "${TMP}/drill_storage" --confirm --dry-run
check_rc_zero "legacy --confirm accepted for *_drill_* scratch DB"

echo "== rollback guards =="
mkdir -p "${TMP}/predeploy_payload"
printf 'fake-custom-dump\n' > "${TMP}/predeploy_payload/db.dump"
printf 'storage' > "${TMP}/predeploy_payload/storage.tar.gz"
printf 'timestamp_utc=%s\nmode=full\nhas_storage=true\nschema_version=9\n' \
  "$(date -u +%Y%m%dT%H%M%SZ)" > "${TMP}/predeploy_payload/metadata.txt"
(cd "${TMP}/predeploy_payload" && sha256sum db.dump storage.tar.gz metadata.txt > SHA256SUMS)
tar -C "${TMP}/predeploy_payload" -cf "${TMP}/predeploy.tar" .
"${OPS_BIN}" encrypt --passphrase-file "${TMP}/backup.key" \
  --in "${TMP}/predeploy.tar" --out "${TMP}/predeploy.tar.enc"
(cd "${TMP}" && sha256sum predeploy.tar.enc > predeploy.tar.enc.sha256)
PREDEPLOY_SHA12="$(sha256sum "${TMP}/predeploy.tar.enc" | cut -c1-12)"
printf 'BACKUP_ENCRYPTION_PASSPHRASE_FILE=%s\n' "${TMP}/backup.key" > "${TMP}/rollback_backup.env"
printf 'fake-backup-archive\n' > "${TMP}/nosidecar2.tar.enc"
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

APP_ROOT="${TMP}/app"
mkdir -p "${APP_ROOT}/releases/v1.0.0" "${APP_ROOT}/releases/v2.0.0"
for v in v1.0.0 v2.0.0; do
  printf '#!/bin/sh\nexit 0\n' > "${APP_ROOT}/releases/${v}/server"
  chmod +x "${APP_ROOT}/releases/${v}/server"
done
cat > "${APP_ROOT}/releases/v2.0.0/migrate" <<'EOF'
#!/usr/bin/env bash
echo "migrate $* ALLOW=${ALLOW_PRODUCTION_MIGRATE_DOWN:-}" >> "${STUB_LOG}"
if [[ "$1" == "version" ]]; then echo "SCHEMA_VERSION=${FAKE_SCHEMA_VERSION:-9}"; fi
if [[ "$1" == "expected" ]]; then echo "EXPECTED_SCHEMA=9"; fi
exit 0
EOF
cat > "${APP_ROOT}/releases/v1.0.0/migrate" <<'EOF'
#!/usr/bin/env bash
echo "migrate-v1 $*" >> "${STUB_LOG}"
if [[ "$1" == "version" ]]; then echo "SCHEMA_VERSION=${FAKE_SCHEMA_VERSION:-9}"; fi
if [[ "$1" == "expected" ]]; then echo "EXPECTED_SCHEMA=7"; fi
exit 0
EOF
chmod +x "${APP_ROOT}/releases/v2.0.0/migrate" "${APP_ROOT}/releases/v1.0.0/migrate"
ln -sfn "${APP_ROOT}/releases/v2.0.0" "${APP_ROOT}/current"
printf 'v1.0.0\n' > "${APP_ROOT}/.previous_release"
echo "active" > "${SERVICE_STATE}"

clear_log
run_case "INPARTNER_APP_ROOT=${APP_ROOT}" -- bash "${SCRIPT_DIR}/rollback.sh"
check_rc_nonzero "rollback without explicit target refused"
check_contains "explicit target message" "${OUT}" 'explicit target_version is required'

clear_log
run_case "INPARTNER_APP_ROOT=${APP_ROOT}" -- bash "${SCRIPT_DIR}/rollback.sh" v2.0.0
check_rc_nonzero "rollback to current version refused (anti-repeat)"
check_contains "anti-repeat message" "${OUT}" 'repeated rollback'

clear_log
run_case "INPARTNER_APP_ROOT=${APP_ROOT}" -- \
  bash "${SCRIPT_DIR}/rollback.sh" v1.0.0 --migrate-down
check_rc_nonzero "migrate-down without schema from/to refused"
check_contains "schema from/to message" "${OUT}" '--schema-from'
log_not_contains "systemctl not called on refused migrate-down" 'systemctl'

run_case "INPARTNER_APP_ROOT=${APP_ROOT}" -- \
  bash "${SCRIPT_DIR}/rollback.sh" v1.0.0 --migrate-down \
  --schema-from 9 --schema-to 7 --confirm-schema-rollback wrong --backup-env-file "${TMP}/rollback_backup.env" \
  --backup-file "${TMP}/predeploy.tar.enc" --env-file "${TMP}/test.env"
check_rc_nonzero "migrate-down with wrong confirm token refused"
check_contains "expected token named" "${OUT}" "v1.0.0:9->7:${PREDEPLOY_SHA12}"

run_case "INPARTNER_APP_ROOT=${APP_ROOT}" -- \
  bash "${SCRIPT_DIR}/rollback.sh" v1.0.0 --migrate-down \
  --schema-from 9 --schema-to 0 --confirm-schema-rollback 'v1.0.0:9->0' \
  --backup-file "${TMP}/predeploy.tar.enc" --env-file "${TMP}/test.env"
check_rc_nonzero "schema rollback to 0 refused"

run_case "INPARTNER_APP_ROOT=${APP_ROOT}" -- \
  bash "${SCRIPT_DIR}/rollback.sh" v1.0.0 --migrate-down \
  --schema-from 9 --schema-to 7 --confirm-schema-rollback "v1.0.0:9->7:${PREDEPLOY_SHA12}" --backup-env-file "${TMP}/rollback_backup.env" \
  --backup-file "${TMP}/nosidecar2.tar.enc" --env-file "${TMP}/test.env"
check_rc_nonzero "migrate-down without backup sidecar refused (mandatory)"

clear_log
run_case "INPARTNER_APP_ROOT=${APP_ROOT}" FAKE_SCHEMA_VERSION=8 -- \
  bash "${SCRIPT_DIR}/rollback.sh" v1.0.0 --migrate-down \
  --schema-from 9 --schema-to 7 --confirm-schema-rollback "v1.0.0:9->7:${PREDEPLOY_SHA12}" --backup-env-file "${TMP}/rollback_backup.env" \
  --backup-file "${TMP}/predeploy.tar.enc" --env-file "${TMP}/test.env"
check_rc_nonzero "schema-from mismatch with live schema refused"
check_contains "live schema named" "${OUT}" 'live schema version is 8'
log_not_contains "down-to not run on schema mismatch" 'down-to'

# App-only rollback across a schema change is refused in preflight.
clear_log
run_case "INPARTNER_APP_ROOT=${APP_ROOT}" FAKE_SCHEMA_VERSION=9 -- \
  bash "${SCRIPT_DIR}/rollback.sh" v1.0.0 --env-file "${TMP}/test.env"
check_rc_nonzero "app-only rollback to incompatible schema refused"
check_contains "incompatible named" "${OUT}" 'expects schema 7'
log_not_contains "app not stopped on incompatible rollback" 'systemctl stop'

clear_log
run_case "INPARTNER_APP_ROOT=${APP_ROOT}" INPARTNER_HEALTH_ATTEMPTS=2 \
  INPARTNER_HEALTH_INTERVAL=0 FAKE_HEALTH_VERSION=v1.0.0 FAKE_SCHEMA_VERSION=7 -- \
  bash "${SCRIPT_DIR}/rollback.sh" v1.0.0 --env-file "${TMP}/test.env"
check_rc_zero "app-only rollback succeeds"
check_contains "schema untouched stated" "${OUT}" 'Schema: NOT touched'
log_order "stop before restart" 'systemctl stop' 'systemctl restart'
log_not_contains "migrate not run for app-only rollback" 'migrate down'
if [[ "$(basename "$(readlink "${APP_ROOT}/current")")" == "v1.0.0" ]]; then
  ok "current symlink switched to v1.0.0"
else
  not_ok "current symlink switched to v1.0.0"
fi
check_contains "previous_release updated to rolled-back-from" \
  "$(cat "${APP_ROOT}/.previous_release")" 'v2.0.0'

# Repeat of the same command now targets the current version: refused.
run_case "INPARTNER_APP_ROOT=${APP_ROOT}" -- bash "${SCRIPT_DIR}/rollback.sh" v1.0.0
check_rc_nonzero "repeated rollback command refused"

ln -sfn "${APP_ROOT}/releases/v2.0.0" "${APP_ROOT}/current"
echo "active" > "${SERVICE_STATE}"
clear_log
run_case "INPARTNER_APP_ROOT=${APP_ROOT}" INPARTNER_HEALTH_ATTEMPTS=2 \
  INPARTNER_HEALTH_INTERVAL=0 FAKE_HEALTH_VERSION=v1.0.0 FAKE_SCHEMA_VERSION=9 -- \
  bash "${SCRIPT_DIR}/rollback.sh" v1.0.0 --migrate-down \
  --schema-from 9 --schema-to 7 --confirm-schema-rollback "v1.0.0:9->7:${PREDEPLOY_SHA12}" --backup-env-file "${TMP}/rollback_backup.env" \
  --backup-file "${TMP}/predeploy.tar.enc" --env-file "${TMP}/test.env"
check_rc_zero "guarded migrate-down rollback succeeds"
log_contains "down-to exact target with override token" \
  'migrate down-to 7 ALLOW=I_UNDERSTAND_SCHEMA_ROLLBACK'
log_order "app stopped before schema down" 'systemctl stop' 'migrate down-to'
log_order "schema down before restart" 'migrate down-to' 'systemctl restart'

# Health identity: old version still answering fails the check.
ln -sfn "${APP_ROOT}/releases/v2.0.0" "${APP_ROOT}/current"
run_case "INPARTNER_APP_ROOT=${APP_ROOT}" INPARTNER_HEALTH_ATTEMPTS=2 \
  INPARTNER_HEALTH_INTERVAL=0 FAKE_HEALTH_VERSION=v2.0.0 FAKE_SCHEMA_VERSION=7 -- \
  bash "${SCRIPT_DIR}/rollback.sh" v1.0.0 --env-file "${TMP}/test.env"
check_rc_nonzero "rollback health check rejects wrong version identity"

echo "== alert =="
mkdir -p "${TMP}/alert_backups"
printf 'timestamp_utc=2026-12-20T00:00:00Z\nhostname=testhost\nstage=dump\nexit_code=1\n' \
  > "${TMP}/alert_backups/.last-backup-failed"
cat > "${TMP}/alert.env" <<EOF
ALERT_WEBHOOK_URL=https://hooks.example.invalid/SECRETTOKEN
BACKUP_LOCAL_DIR=${TMP}/alert_backups
APP_TIMEZONE=Asia/Jakarta
EOF
clear_log
run_case -- bash "${SCRIPT_DIR}/backup-alert.sh" --env-file "${TMP}/alert.env"
check_rc_zero "backup-alert succeeds with webhook"
check_contains "alert logged loudly" "${OUT}" 'inpartner-lms-backup.service FAILED'
check_contains "alert names failed stage" "${OUT}" 'stage: dump'
log_not_contains "webhook URL not in argv" 'SECRETTOKEN'
if grep -Fq 'SECRETTOKEN' "${CURL_STDIN_LOG}"; then
  ok "webhook URL via curl stdin"
else
  not_ok "webhook URL via curl stdin"
fi

printf 'BACKUP_LOCAL_DIR=%s\n' "${TMP}/alert_backups" > "${TMP}/alert_nowebhook.env"
run_case -- bash "${SCRIPT_DIR}/backup-alert.sh" --env-file "${TMP}/alert_nowebhook.env"
check_rc_zero "backup-alert without webhook still logs"
check_contains "journal-only note" "${OUT}" 'journal log only'

echo "== monitor =="
MON_DIR="${TMP}/monitor_backups"
mkdir -p "${MON_DIR}"
printf 'timestamp_utc=%s\narchive=x.tar.enc\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
  > "${MON_DIR}/.last-backup-success"
# Short-lived TLS cert (1 day) vs 14-day threshold.
openssl req -x509 -newkey rsa:2048 -keyout "${TMP}/tls.key" -out "${TMP}/tls.crt" \
  -days 1 -nodes -subj "/CN=localhost" >/dev/null 2>&1
cat > "${TMP}/monitor.env" <<EOF
BACKUP_LOCAL_DIR=${MON_DIR}
BACKUP_MAX_AGE_HOURS=30
MONITOR_DISK_PATHS=${TMP}
MONITOR_DISK_MAX_PCT=99
MONITOR_TLS_CERT_FILE=${TMP}/tls.crt
MONITOR_TLS_MIN_DAYS=14
EOF
echo "active" > "${SERVICE_STATE}"
clear_log
run_case -- bash "${SCRIPT_DIR}/monitor.sh" --env-file "${TMP}/monitor.env"
check_rc_nonzero "monitor alerts on expiring TLS"
check_contains "tls alert" "${OUT}" 'tls_expiring'

sed -i 's/MONITOR_TLS_MIN_DAYS=14/MONITOR_TLS_MIN_DAYS=0/' "${TMP}/monitor.env"
run_case -- bash "${SCRIPT_DIR}/monitor.sh" --env-file "${TMP}/monitor.env"
check_rc_zero "monitor passes when all checks ok"
check_contains "backup fresh" "${OUT}" 'backup fresh'

printf 'timestamp_utc=2020-01-01T00:00:00Z\narchive=x.tar.enc\n' > "${MON_DIR}/.last-backup-success"
run_case -- bash "${SCRIPT_DIR}/monitor.sh" --env-file "${TMP}/monitor.env"
check_rc_nonzero "monitor alerts on stale backup"
check_contains "stale alert" "${OUT}" 'backup_stale'

printf 'timestamp_utc=%s\narchive=x.tar.enc\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
  > "${MON_DIR}/.last-backup-success"
echo "inactive" > "${SERVICE_STATE}"
run_case -- bash "${SCRIPT_DIR}/monitor.sh" --env-file "${TMP}/monitor.env"
check_rc_nonzero "monitor alerts on service down"
check_contains "service down alert" "${OUT}" 'service_down'
echo "active" > "${SERVICE_STATE}"
run_case FAKE_NRESTARTS=10 -- bash "${SCRIPT_DIR}/monitor.sh" --env-file "${TMP}/monitor.env"
check_rc_nonzero "monitor alerts on crash loop (NRestarts jump)"
check_contains "crash loop alert" "${OUT}" 'crash_loop'

# Deep healthz failure alerts even though the service is "active".
run_case FAKE_CURL_HEALTH=fail -- bash "${SCRIPT_DIR}/monitor.sh" --env-file "${TMP}/monitor.env"
check_rc_nonzero "monitor alerts on healthz degraded"
check_contains "healthz alert" "${OUT}" 'healthz_down'

# Dedup: same failure twice -> one webhook; recovery -> one more.
cat >> "${TMP}/monitor.env" <<EOF
ALERT_WEBHOOK_URL=https://hooks.example.invalid/SECRETTOKEN
MONITOR_DEADMAN_URL=https://deadman.example.invalid/PINGTOKEN
EOF
rm -f "${MON_DIR}/.monitor-state"
clear_log
run_case FAKE_CURL_HEALTH=fail -- bash "${SCRIPT_DIR}/monitor.sh" --env-file "${TMP}/monitor.env"
check_rc_nonzero "monitor dedup first failure"
run_case FAKE_CURL_HEALTH=fail -- bash "${SCRIPT_DIR}/monitor.sh" --env-file "${TMP}/monitor.env"
check_rc_nonzero "monitor dedup second failure still fails"
check_contains "second alert deduplicated" "${OUT}" 'deduplicated'
webhook_count="$(grep -c 'SECRETTOKEN' "${CURL_STDIN_LOG}" || true)"
if [[ "${webhook_count}" == "1" ]]; then
  ok "exactly one webhook for repeated failure"
else
  not_ok "exactly one webhook for repeated failure (got ${webhook_count})"
fi
clear_log
run_case -- bash "${SCRIPT_DIR}/monitor.sh" --env-file "${TMP}/monitor.env"
check_rc_zero "monitor recovers"
check_contains "recovery reported" "${OUT}" 'recovered: healthz_down'
check_contains "dead-man ping on healthy run" "${OUT}" 'dead-man ping delivered'
log_not_contains "dead-man URL not in argv" 'PINGTOKEN'

echo "== drill guards =="
run_case "DATABASE_URL=${DB_URL}" APP_ENV=production \
  "BACKUP_ENCRYPTION_PASSPHRASE_FILE=${TMP}/missing.key" -- \
  bash "${SCRIPT_DIR}/restore-drill.sh"
check_rc_nonzero "drill refuses unreadable configured passphrase"
check_contains "real passphrase message" "${OUT}" 'REAL passphrase'

run_case "DATABASE_URL=${DB_URL}" APP_ENV=production -- \
  bash "${SCRIPT_DIR}/restore-drill.sh"
check_rc_nonzero "production drill refuses ephemeral key"

run_case "DATABASE_URL=${DB_URL}" APP_ENV=test OFFSITE_TOOL=none -- \
  bash "${SCRIPT_DIR}/restore-drill.sh" --offsite
check_rc_nonzero "offsite drill requires rclone/aws + real key"

echo "== deploy =="
DEPLOY_ROOT="${TMP}/deploy_app"
mkdir -p "${DEPLOY_ROOT}/scripts" "${DEPLOY_ROOT}/releases/v1.0.0" "${TMP}/artifact"
printf '#!/bin/sh\nexit 0\n' > "${DEPLOY_ROOT}/releases/v1.0.0/server"
cat > "${DEPLOY_ROOT}/releases/v1.0.0/migrate" <<'EOF'
#!/usr/bin/env bash
echo "old-migrate $*" >> "${STUB_LOG}"
if [[ "$1" == "version" ]]; then echo "SCHEMA_VERSION=7"; fi
exit 0
EOF
chmod +x "${DEPLOY_ROOT}/releases/v1.0.0/server" "${DEPLOY_ROOT}/releases/v1.0.0/migrate"
ln -sfn "${DEPLOY_ROOT}/releases/v1.0.0" "${DEPLOY_ROOT}/current"
# Stub backup.sh that produces a REAL full AEAD archive + sidecar, so
# deploy's metadata verification runs for real.
cat > "${DEPLOY_ROOT}/scripts/backup.sh" <<EOF
#!/usr/bin/env bash
echo "backup.sh \$*" >> "\${STUB_LOG}"
out_dir=""
prev=""
for a in "\$@"; do [[ "\${prev}" == "--output-dir" ]] && out_dir="\${a}"; prev="\${a}"; done
mkdir -p "\${out_dir}" "\${out_dir}/payload"
printf 'fake-custom-dump\n' > "\${out_dir}/payload/db.dump"
printf 'storage' > "\${out_dir}/payload/storage.tar.gz"
printf 'mode=full\nhas_storage=true\nschema_version=7\n' > "\${out_dir}/payload/metadata.txt"
(cd "\${out_dir}/payload" && sha256sum db.dump storage.tar.gz metadata.txt > SHA256SUMS)
tar -C "\${out_dir}/payload" -cf "\${out_dir}/plain.tar" .
"\${INPARTNER_OPS_BIN}" encrypt --passphrase-file "${TMP}/backup.key" \\
  --in "\${out_dir}/plain.tar" --out "\${out_dir}/inpartner-lms-20261220T000000Z.tar.enc"
(cd "\${out_dir}" && sha256sum inpartner-lms-20261220T000000Z.tar.enc > inpartner-lms-20261220T000000Z.tar.enc.sha256)
echo "BACKUP_FILE=\${out_dir}/inpartner-lms-20261220T000000Z.tar.enc"
exit 0
EOF
cat > "${TMP}/artifact/server" <<'EOF'
#!/usr/bin/env bash
if [[ "${1:-}" == "version" && -n "${FAKE_ARTIFACT_VERSION:-}" ]]; then echo "${FAKE_ARTIFACT_VERSION}"; fi
exit 0
EOF
printf '#!/bin/sh\nexit 0\n' > "${TMP}/artifact/seed"
cat > "${TMP}/artifact/ops" <<'EOF'
#!/usr/bin/env bash
if [[ "${1:-}" == "version" && -n "${FAKE_ARTIFACT_VERSION:-}" ]]; then echo "${FAKE_ARTIFACT_VERSION}"; fi
exit 0
EOF
cat > "${TMP}/artifact/migrate" <<'EOF'
#!/usr/bin/env bash
echo "artifact-migrate $*" >> "${STUB_LOG}"
if [[ "$1" == "version" ]]; then echo "SCHEMA_VERSION=9"; fi
if [[ "$1" == "expected" ]]; then echo "EXPECTED_SCHEMA=9"; fi
exit 0
EOF
chmod +x "${DEPLOY_ROOT}/scripts/backup.sh" "${TMP}/artifact/server" \
  "${TMP}/artifact/seed" "${TMP}/artifact/ops" "${TMP}/artifact/migrate"
cat > "${TMP}/app.env" <<EOF
APP_ENV=production
APP_BASE_URL=https://lms.example.invalid
APP_TIMEZONE=Asia/Jakarta
DATABASE_URL=${DB_URL}
STORAGE_DIR=${TMP}/storage_src
EOF
cat > "${TMP}/backup.env" <<EOF
OFFSITE_TOOL=rclone
OFFSITE_REMOTE=fake:bucket
BACKUP_ENCRYPTION_PASSPHRASE_FILE=${TMP}/backup.key
EOF
cat > "${TMP}/migrate.env" <<EOF
APP_ENV=production
DATABASE_URL=postgres://inpartner_migrate:secret@127.0.0.1:5432/inpartner_lms?sslmode=disable
EOF
chmod 600 "${TMP}/migrate.env"
DEPLOY_ENV=(
  "INPARTNER_APP_ROOT=${DEPLOY_ROOT}"
  "INPARTNER_ENV_FILE=${TMP}/app.env"
  "INPARTNER_MIGRATE_ENV=${TMP}/migrate.env"
  "INPARTNER_BACKUP_ENV=${TMP}/backup.env"
  "INPARTNER_PRE_DEPLOY_BACKUP_DIR=${TMP}/predeploy"
  INPARTNER_HEALTH_ATTEMPTS=2
  INPARTNER_HEALTH_INTERVAL=0
)
echo "active" > "${SERVICE_STATE}"

# Production deploy refuses unstamped artifact without --allow-unstamped.
clear_log
run_case "${DEPLOY_ENV[@]}" FAKE_HEALTH_VERSION=v2.0.0 -- \
  bash "${SCRIPT_DIR}/deploy-release.sh" v2.0.0 "${TMP}/artifact" --skip-backup
check_rc_nonzero "production deploy refuses unstamped artifact"
check_contains "unstamped artifact message" "${OUT}" 'is unstamped (dev)'

# Production deploy refuses missing migrate.env.
clear_log
run_case "INPARTNER_APP_ROOT=${DEPLOY_ROOT}" "INPARTNER_ENV_FILE=${TMP}/app.env" \
  "INPARTNER_MIGRATE_ENV=${TMP}/missing-migrate.env" "INPARTNER_BACKUP_ENV=${TMP}/backup.env" \
  "INPARTNER_PRE_DEPLOY_BACKUP_DIR=${TMP}/predeploy" \
  INPARTNER_HEALTH_ATTEMPTS=2 INPARTNER_HEALTH_INTERVAL=0 FAKE_HEALTH_VERSION=v2.0.0 FAKE_ARTIFACT_VERSION=v2.0.0 -- \
  bash "${SCRIPT_DIR}/deploy-release.sh" v2.0.0 "${TMP}/artifact" --skip-backup
check_rc_nonzero "production deploy refuses missing migrate.env"
check_contains "missing migrate.env message" "${OUT}" 'missing migrate env file'
log_not_contains "migrate not run without migrate.env" 'artifact-migrate up'

clear_log
run_case "${DEPLOY_ENV[@]}" FAKE_HEALTH_VERSION=v2.0.0 FAKE_ARTIFACT_VERSION=v2.0.0 -- \
  bash "${SCRIPT_DIR}/deploy-release.sh" v2.0.0 "${TMP}/artifact"
check_rc_zero "deploy succeeds"
log_contains "pre-deploy snapshot taken" 'backup.sh --output-dir'
log_not_contains "pre-deploy snapshot is FULL, not --db-only" '--db-only'
check_contains "backup metadata verified" "${OUT}" 'Pre-deploy snapshot verified'
log_order "app stopped before migrate up" 'systemctl stop' 'artifact-migrate up'
log_order "migrate up before restart" 'artifact-migrate up' 'systemctl restart'
if [[ "$(basename "$(readlink "${DEPLOY_ROOT}/current")")" == "v2.0.0" ]]; then
  ok "current symlink switched to v2.0.0"
else
  not_ok "current symlink switched to v2.0.0"
fi
check_contains "previous release recorded" "$(cat "${DEPLOY_ROOT}/.previous_release")" 'v1.0.0'
check_contains "previous schema recorded" "$(cat "${DEPLOY_ROOT}/.previous_schema")" '7'
check_contains "VERSION identity file written" "$(cat "${DEPLOY_ROOT}/releases/v2.0.0/VERSION")" 'v2.0.0'
check_file "ops binary installed in release" "${DEPLOY_ROOT}/releases/v2.0.0/ops"

# Health identity mismatch (old binary answering) fails deploy.
clear_log
run_case "${DEPLOY_ENV[@]}" FAKE_HEALTH_VERSION=v2.0.0 FAKE_ARTIFACT_VERSION=v3.0.0 -- \
  bash "${SCRIPT_DIR}/deploy-release.sh" v3.0.0 "${TMP}/artifact"
check_rc_nonzero "deploy health failure on version mismatch"
check_contains "health failure names previous version" "${OUT}" 'Previous version: v2.0.0'
check_contains "schema not auto-rolled-back stated" "${OUT}" 'NOT automatically rolled back'
check_contains "manual rollback command given" "${OUT}" 'rollback.sh v2.0.0'
check_contains "schema versions named" "${OUT}" 'schema before: 9, after: 9'

# Ops lock held by another process blocks deploy.
( flock -x "${DEPLOY_ROOT}/.ops.lock" sleep 5 ) &
LOCK_PID=$!
sleep 1
run_case "${DEPLOY_ENV[@]}" FAKE_HEALTH_VERSION=v4.0.0 FAKE_ARTIFACT_VERSION=v4.0.0 INPARTNER_OPS_LOCK_WAIT=2 -- \
  bash "${SCRIPT_DIR}/deploy-release.sh" v4.0.0 "${TMP}/artifact"
check_rc_nonzero "deploy refused while ops lock held"
check_contains "lock message" "${OUT}" 'another ops process holds'
kill "${LOCK_PID}" 2>/dev/null || true
wait "${LOCK_PID}" 2>/dev/null || true

# Retry the failed v3.0.0 deploy: identical release reused, health passes.
clear_log
run_case "${DEPLOY_ENV[@]}" FAKE_HEALTH_VERSION=v3.0.0 FAKE_ARTIFACT_VERSION=v3.0.0 -- \
  bash "${SCRIPT_DIR}/deploy-release.sh" v3.0.0 "${TMP}/artifact" --retry
check_rc_zero "deploy --retry of current release succeeds"
check_contains "identical release reused" "${OUT}" 'already installed with identical binaries'

# Failed health check after a schema change: the printed rollback must be one
# that rollback.sh accepts (new backup, token with the backup hash, quoted).
ln -sfn "${DEPLOY_ROOT}/releases/v1.0.0" "${DEPLOY_ROOT}/current"
run_case "${DEPLOY_ENV[@]}" FAKE_HEALTH_VERSION=v1.0.0 FAKE_ARTIFACT_VERSION=v5.0.0 -- \
  bash "${SCRIPT_DIR}/deploy-release.sh" v5.0.0 "${TMP}/artifact"
check_rc_nonzero "deploy health failure after a schema change"
check_contains "hint asks for a new full backup" "${OUT}" 'Take a NEW full backup'
check_contains "hint names the backup command" "${OUT}" "scripts/backup.sh --output-dir ${TMP}/predeploy --env-file ${TMP}/backup.env"
check_contains "hint token is quoted and carries the backup hash" "${OUT}" \
  "--confirm-schema-rollback 'v1.0.0:9->7:<first 12 characters of BACKUP_SHA256>'"
check_not_contains "hint does not offer the refused pre-deploy snapshot" "${OUT}" '--backup-file /'

echo "== verify-golive (#44) =="
GOLIVE_DIR="${TMP}/golive"
GOLIVE_STUB="${GOLIVE_DIR}/bin"
mkdir -p "${GOLIVE_DIR}/backups" "${GOLIVE_DIR}/app/current" "${GOLIVE_STUB}"
cat > "${GOLIVE_DIR}/migrate" <<'EOF'
#!/usr/bin/env bash
if [[ "${FAKE_MIGRATE_FAIL:-}" == "1" ]]; then exit 1; fi
# Like the real binary: production refuses to start without an https base URL.
if [[ "${APP_ENV:-}" == "production" && "${APP_BASE_URL:-}" != https://* ]]; then exit 1; fi
exit 0
EOF
chmod +x "${GOLIVE_DIR}/migrate"
ln -sfn "${GOLIVE_DIR}/migrate" "${GOLIVE_DIR}/app/current/migrate"
printf 'top-secret-passphrase-12345\n' > "${GOLIVE_DIR}/backup.key"
chmod 600 "${GOLIVE_DIR}/backup.key"
touch "${GOLIVE_DIR}/tls.pem"

cat > "${GOLIVE_STUB}/openssl" <<'STUB'
#!/usr/bin/env bash
args="$*"
if [[ "${args}" == *"s_client"* ]]; then
  echo "OCSP Response Status: successful"
  echo "-----BEGIN CERTIFICATE-----"
  echo "-----END CERTIFICATE-----"
elif [[ "${args}" == *"x509"* ]]; then
  echo "notAfter=Dec 31 23:59:59 2030 GMT"
fi
exit 0
STUB
cat > "${GOLIVE_STUB}/curl" <<'STUB'
#!/usr/bin/env bash
out_file="" hdr_file="" write_fmt="" url="" prev=""
for a in "$@"; do
  case "${prev}" in
    -o) out_file="${a}"; prev=""; continue ;;
    -D) hdr_file="${a}"; prev=""; continue ;;
    -w) write_fmt="${a}"; prev=""; continue ;;
    --max-time) prev=""; continue ;;
  esac
  case "${a}" in
    -o|-D|-w|--max-time) prev="${a}" ;;
    http://*|https://*) url="${a}" ;;
  esac
done
if [[ -n "${hdr_file}" ]]; then
  cat > "${hdr_file}" <<'HDR'
HTTP/2 200
Strict-Transport-Security: max-age=31536000; includeSubDomains
X-Content-Type-Options: nosniff
X-Frame-Options: DENY
Content-Security-Policy: default-src 'self'
HDR
fi
body='{"status":"ok","database":"up"}'
code="200"
case "${url}" in
  */api/docs|*/api/openapi.yaml|*/.env|*/.git/HEAD)
    code="404"; body="not found"
    ;;
  https://*/healthz) code="${FAKE_GOLIVE_HEALTHZ:-403}"; body="forbidden" ;;
esac
if [[ -n "${FAKE_GOLIVE_NO_HSTS:-}" && -n "${hdr_file}" ]]; then
  grep -v '^Strict-Transport-Security' "${hdr_file}" > "${hdr_file}.new"; mv "${hdr_file}.new" "${hdr_file}"
fi
if [[ "${FAKE_GOLIVE_DOCS_EXPOSED:-}" == "1" && "${url}" == */api/docs ]]; then
  code="200"; body="<html>docs</html>"
fi
if [[ -n "${out_file}" ]]; then printf '%s' "${body}" > "${out_file}"; fi
if [[ -n "${write_fmt}" ]]; then
  printf '%s' "${code}"
else
  printf '%s\n' "${body}"
fi
exit 0
STUB
cat > "${GOLIVE_STUB}/systemctl" <<'STUB'
#!/usr/bin/env bash
if [[ "${FAKE_UNIT_DOWN:-}" == "1" ]]; then exit 3; fi
exit 0
STUB
chmod +x "${GOLIVE_STUB}"/*

cat > "${GOLIVE_DIR}/env" <<'EOF'
APP_ENV=production
APP_BASE_URL=https://lms.example.com
API_DOCS_ENABLED=false
SESSION_COOKIE_NAME=inpartner_session
MFA_ENCRYPTION_KEY=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
EOF
cat > "${GOLIVE_DIR}/backup.env" <<EOF
DATABASE_URL=postgres://inpartner:secret@127.0.0.1:5432/inpartner_lms?sslmode=disable
STORAGE_DIR=${GOLIVE_DIR}/storage
BACKUP_LOCAL_DIR=${GOLIVE_DIR}/backups
BACKUP_ENCRYPTION_PASSPHRASE_FILE=${GOLIVE_DIR}/backup.key
BACKUP_REQUIRE_OFFSITE=1
OFFSITE_TOOL=rclone
OFFSITE_REMOTE=r2:inpartner-lms-backups
# Example: ALERT_WEBHOOK_URL=https://hooks.example.com/services/CHANGE_ME
ALERT_WEBHOOK_URL=https://alerts.example.com/hook
MONITOR_TLS_CERT_FILE=${GOLIVE_DIR}/tls.pem
EOF
cat > "${GOLIVE_DIR}/migrate.env" <<'EOF'
APP_ENV=production
APP_BASE_URL=https://lms.example.com
DATABASE_URL=postgres://inpartner_migrate:secret@127.0.0.1:5432/inpartner_lms?sslmode=disable
EOF
chmod 600 "${GOLIVE_DIR}/env" "${GOLIVE_DIR}/backup.env" "${GOLIVE_DIR}/migrate.env"
now_utc="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
printf 'timestamp_utc=%s\n' "${now_utc}" > "${GOLIVE_DIR}/backups/.last-backup-success"
printf 'timestamp_utc=%s\nmode=offsite\n' "${now_utc}" > "${GOLIVE_DIR}/backups/.last-offsite-drill-success"

GOLIVE_ARGS=(
  --app-root "${GOLIVE_DIR}/app"
  --env-file "${GOLIVE_DIR}/env"
  --backup-env "${GOLIVE_DIR}/backup.env"
  --migrate-env "${GOLIVE_DIR}/migrate.env"
)

run_case "PATH=${GOLIVE_STUB}:${PATH}" -- bash "${SCRIPT_DIR}/verify-golive.sh" "${GOLIVE_ARGS[@]}"
check_rc_zero "verify-golive succeeds when all Go-Live gates pass"
check_contains "verify-golive summary reports zero fail" "${OUT}" '0 failed'
check_contains "template cookie name accepted" "${OUT}" 'served as __Host-inpartner_session'
check_contains "blocked public /healthz passes" "${OUT}" '/healthz blocked from the public address (403)'

check_contains "migrate compat runs with the production base URL" "${OUT}" 'migrate compat passed'
check_contains "verify-audit runs with the production base URL" "${OUT}" 'verify-audit passed'
check_contains "CHANGE_ME in a comment is ignored" "${OUT}" 'backup.env free of CHANGE_ME'

# A real leftover value still fails.
sed 's|^OFFSITE_REMOTE=.*|OFFSITE_REMOTE=CHANGE_ME|' "${GOLIVE_DIR}/backup.env" > "${GOLIVE_DIR}/backup.env.bad"
chmod 600 "${GOLIVE_DIR}/backup.env.bad"
run_case "PATH=${GOLIVE_STUB}:${PATH}" -- bash "${SCRIPT_DIR}/verify-golive.sh" "${GOLIVE_ARGS[@]}" \
  --backup-env "${GOLIVE_DIR}/backup.env.bad"
check_rc_nonzero "verify-golive refuses a CHANGE_ME value"
check_contains "CHANGE_ME value flagged" "${OUT}" 'backup.env still contains unresolved CHANGE_ME'

# HSTS may be off on a port of a shared host, never on the default port.
run_case "PATH=${GOLIVE_STUB}:${PATH}" FAKE_GOLIVE_NO_HSTS=1 -- \
  bash "${SCRIPT_DIR}/verify-golive.sh" "${GOLIVE_ARGS[@]}" --public-url https://lms.example.com:8092
check_rc_zero "verify-golive accepts a shared-host port without HSTS"
check_contains "missing HSTS on a port is a warning" "${OUT}" 'HSTS not sent on lms.example.com:8092'
run_case "PATH=${GOLIVE_STUB}:${PATH}" FAKE_GOLIVE_NO_HSTS=1 -- bash "${SCRIPT_DIR}/verify-golive.sh" "${GOLIVE_ARGS[@]}"
check_rc_nonzero "verify-golive refuses the default port without HSTS"
run_case "PATH=${GOLIVE_STUB}:${PATH}" FAKE_GOLIVE_HEALTHZ=502 -- bash "${SCRIPT_DIR}/verify-golive.sh" "${GOLIVE_ARGS[@]}"
check_rc_nonzero "verify-golive refuses a broken public /healthz"

# Exposing /api/docs or leaving SEED_ADMIN_PASSWORD fails loudly.
cp "${GOLIVE_DIR}/env" "${GOLIVE_DIR}/env.bad"
printf 'SEED_ADMIN_PASSWORD=TempInit123!\n' >> "${GOLIVE_DIR}/env.bad"
run_case "PATH=${GOLIVE_STUB}:${PATH}" FAKE_GOLIVE_DOCS_EXPOSED=1 -- \
  bash "${SCRIPT_DIR}/verify-golive.sh" --app-root "${GOLIVE_DIR}/app" --env-file "${GOLIVE_DIR}/env.bad" \
  --backup-env "${GOLIVE_DIR}/backup.env" --migrate-env "${GOLIVE_DIR}/migrate.env"
check_rc_nonzero "verify-golive fails when SEED_ADMIN_PASSWORD set or /api/docs exposed"
check_contains "SEED_ADMIN_PASSWORD flagged" "${OUT}" 'SEED_ADMIN_PASSWORD is still set'
check_contains "/api/docs 200 flagged" "${OUT}" '/api/docs returned HTTP 200'
check_not_contains "secret never echoed in failure output" "${OUT}" 'TempInit123!'

# Missing offsite drill marker fails ADR-002 gate.
mv "${GOLIVE_DIR}/backups/.last-offsite-drill-success" "${GOLIVE_DIR}/backups/.drill.bak"
run_case "PATH=${GOLIVE_STUB}:${PATH}" -- bash "${SCRIPT_DIR}/verify-golive.sh" "${GOLIVE_ARGS[@]}"
check_rc_nonzero "verify-golive refuses Go-Live without offsite restore-drill proof"
check_contains "ADR-002 drill missing message" "${OUT}" 'offsite restore-drill proof missing'
mv "${GOLIVE_DIR}/backups/.drill.bak" "${GOLIVE_DIR}/backups/.last-offsite-drill-success"

echo
echo "ops_guard_test: ${PASS} passed, ${FAIL} failed"
if [[ "${FAIL}" -gt 0 ]]; then
  exit 1
fi
