# shellcheck shell=bash
# INPARTNER LMS — Safe env-file parser for ops scripts.
#
# This file is a library: source it, then call load_env_file. It NEVER
# sources or evaluates the env file itself, so values such as
#   FOO=bar; rm -rf /        BAR=$(touch /tmp/pwned)        BAZ=`id`
# are treated as inert literal text.
#
# Usage:
#   load_env_file <file> [VAR ...]
#
# - With VAR arguments (allowlist): only those variables are exported.
# - Without VAR arguments: only variables in ENV_LIB_KNOWN_VARS below are
#   exported; unknown keys are ignored (never exported), so a stray
#   PATH=/evil or LD_PRELOAD=... line cannot hijack the calling script.
# - Every line is still validated, even for non-exported keys: a malformed
#   line fails loudly with "<file>:<line>" instead of being silently skipped.
#
# Supported syntax (one assignment per line):
#   # comment            blank lines            export KEY=value
#   KEY=value            KEY="value with spaces"   KEY='literal $value'
#   KEY=unquoted value with spaces, $dollar, `backticks`, ; semicolons
# Inside double quotes only \" and \\ are unescaped; $ and backticks stay
# literal. Inside single quotes everything is literal. An unquoted value is
# the rest of the line verbatim (trailing whitespace trimmed); there is no
# inline-comment stripping, so quote the value if it must end with " #...".
# A trailing comment is allowed after a quoted value: KEY="v" # comment.
# Duplicate keys: the last assignment wins.
#
# Note: systemd EnvironmentFile= is parsed by systemd, not by a shell, and
# is unaffected by this library. Keep env files valid for both parsers:
# plain KEY=value lines, quoted when the value contains spaces or '#'.

# Inherited-environment hygiene: an ops script run from an interactive root
# shell must not inherit loader/shell hooks or stale credentials that fill
# gaps the env file deliberately left empty. load_env_file additionally
# unsets every variable it is about to load, so the file is authoritative.
unset LD_PRELOAD LD_LIBRARY_PATH LD_AUDIT DYLD_INSERT_LIBRARIES \
  DYLD_LIBRARY_PATH BASH_ENV ENV CDPATH GLOBIGNORE PROMPT_COMMAND 2>/dev/null || true

# Variables this project is known to use. Keep APP_TIMEZONE here: the app
# reads it (default Asia/Jakarta) even though older env examples omit it.
ENV_LIB_KNOWN_VARS=(
  APP_ADDR APP_BASE_URL APP_ENV APP_TIMEZONE APP_VERSION APP_VERSION_FILE
  DATABASE_URL STORAGE_DIR LOG_LEVEL API_DOCS_ENABLED
  SESSION_COOKIE_NAME SESSION_TTL_HOURS SESSION_IDLE_TIMEOUT_MINUTES TRUSTED_PROXIES MFA_ENCRYPTION_KEY
  SEED_ADMIN SEED_ADMIN_EMAIL SEED_ADMIN_NAME SEED_ADMIN_PASSWORD
  SEED_EXTERNAL_LEARNER SEED_EXTERNAL_LEARNER_EMAIL SEED_EXTERNAL_LEARNER_NAME
  SEED_EXTERNAL_LEARNER_ORG SEED_EXTERNAL_LEARNER_PASSWORD
  SEED_INSTRUCTOR SEED_INSTRUCTOR_EMAIL SEED_INSTRUCTOR_NAME SEED_INSTRUCTOR_PASSWORD
  SEED_LEARNER SEED_LEARNER_EMAIL SEED_LEARNER_NAME SEED_LEARNER_PASSWORD
  SEED_LEARNING_ADMIN SEED_LEARNING_ADMIN_EMAIL SEED_LEARNING_ADMIN_NAME
  SEED_LEARNING_ADMIN_PASSWORD
  BACKUP_LOCAL_DIR BACKUP_RETENTION_DAYS BACKUP_ENCRYPTION_PASSPHRASE_FILE
  BACKUP_REQUIRE_OFFSITE BACKUP_FAILURE_MARKER BACKUP_MAX_AGE_HOURS
  BACKUP_MIN_FREE_MB
  OFFSITE_TOOL OFFSITE_REMOTE OFFSITE_RETENTION_DAYS OFFSITE_MIN_KEEP
  AWS_ENDPOINT_URL AWS_REGION AWS_DEFAULT_REGION AWS_PROFILE
  AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN
  AWS_SHARED_CREDENTIALS_FILE AWS_CONFIG_FILE
  RCLONE_CONFIG RCLONE_CACHE_DIR
  ALERT_WEBHOOK_URL ALLOW_PRODUCTION_MIGRATE_DOWN
  MONITOR_DISK_PATHS MONITOR_DISK_MAX_PCT MONITOR_TLS_CERT_FILE
  MONITOR_TLS_HOST MONITOR_TLS_MIN_DAYS MONITOR_SERVICE_NAME MONITOR_STATE_FILE
  DRILL_LOGIN_EMAIL DRILL_LOGIN_PASSWORD DRILL_MAX_AGE_HOURS
  MONITOR_HEALTH_URL MONITOR_DEADMAN_URL MONITOR_ALERT_REPEAT_HOURS
  BACKUP_ALLOW_ENV_DRIFT ROLLBACK_BACKUP_MAX_AGE_HOURS MIGRATE_TIMEOUT_SECONDS
)

_env_lib_contains() {
  local needle="$1"
  shift
  local item
  for item in "$@"; do
    if [[ "${item}" == "${needle}" ]]; then
      return 0
    fi
  done
  return 1
}

_env_lib_error() {
  # Never echo the offending line: it may contain a secret.
  echo "ERROR: malformed env file $1:$2: $3" >&2
}

load_env_file() {
  local file="${1:-}"
  if [[ $# -gt 0 ]]; then
    shift
  fi
  if [[ -z "${file}" || ! -r "${file}" ]]; then
    echo "ERROR: env file not readable: ${file:-<empty>}" >&2
    return 1
  fi

  local -a allowlist=()
  if [[ $# -gt 0 ]]; then
    allowlist=("$@")
  fi
  # The file is authoritative: clear inherited values for every variable
  # this load may set, so a stale exported DATABASE_URL/AWS_* in the
  # operator's shell cannot silently fill a gap in the env file.
  local _clear
  if [[ ${#allowlist[@]} -gt 0 ]]; then
    for _clear in "${allowlist[@]}"; do unset "${_clear}" || true; done
  else
    for _clear in "${ENV_LIB_KNOWN_VARS[@]}"; do unset "${_clear}" || true; done
  fi

  local line trimmed rest key val after lineno=0 i ch closed
  while IFS= read -r line || [[ -n "${line}" ]]; do
    lineno=$((lineno + 1))
    line="${line%$'\r'}"

    # Strip leading whitespace for blank/comment/assignment detection.
    trimmed="${line#"${line%%[![:space:]]*}"}"
    if [[ -z "${trimmed}" || "${trimmed}" == \#* ]]; then
      continue
    fi
    if [[ "${trimmed}" =~ ^export[[:space:]]+(.*)$ ]]; then
      trimmed="${BASH_REMATCH[1]}"
    fi
    if [[ ! "${trimmed}" =~ ^([A-Za-z_][A-Za-z0-9_]*)[[:space:]]*=(.*)$ ]]; then
      _env_lib_error "${file}" "${lineno}" "expected KEY=value assignment"
      return 1
    fi
    key="${BASH_REMATCH[1]}"
    rest="${BASH_REMATCH[2]}"
    # Leading whitespace before the value is not part of the value;
    # quote the value if a leading space is intended.
    rest="${rest#"${rest%%[![:space:]]*}"}"

    val=""
    after=""
    if [[ "${rest}" == \"* ]]; then
      closed=false
      i=1
      while [[ ${i} -lt ${#rest} ]]; do
        ch="${rest:${i}:1}"
        if [[ "${ch}" == '\' && "${rest:$((i + 1)):1}" == '"' ]]; then
          val+='"'
          i=$((i + 2))
        elif [[ "${ch}" == '\' && "${rest:$((i + 1)):1}" == '\' ]]; then
          val+='\'
          i=$((i + 2))
        elif [[ "${ch}" == '"' ]]; then
          closed=true
          after="${rest:$((i + 1))}"
          break
        else
          val+="${ch}"
          i=$((i + 1))
        fi
      done
      if [[ "${closed}" != "true" ]]; then
        _env_lib_error "${file}" "${lineno}" "unterminated double-quoted value for ${key}"
        return 1
      fi
    elif [[ "${rest}" == \'* ]]; then
      rest="${rest:1}"
      if [[ "${rest}" != *\'* ]]; then
        _env_lib_error "${file}" "${lineno}" "unterminated single-quoted value for ${key}"
        return 1
      fi
      val="${rest%%\'*}"
      after="${rest#*\'}"
    else
      # Unquoted: rest of line verbatim, trailing whitespace trimmed.
      val="${rest%"${rest##*[![:space:]]}"}"
      after=""
    fi

    if [[ -n "${after}" ]]; then
      after="${after#"${after%%[![:space:]]*}"}"
      if [[ -n "${after}" && "${after}" != \#* ]]; then
        _env_lib_error "${file}" "${lineno}" "unexpected text after quoted value for ${key}"
        return 1
      fi
    fi

    if [[ ${#allowlist[@]} -gt 0 ]]; then
      if ! _env_lib_contains "${key}" "${allowlist[@]}"; then
        continue
      fi
    elif ! _env_lib_contains "${key}" "${ENV_LIB_KNOWN_VARS[@]}"; then
      continue
    fi
    export "${key}=${val}"
  done < "${file}"
}

# --- Shared ops helpers -------------------------------------------------------
# Everything below is used by backup/restore/rollback/deploy/drill/monitor.
# Design rules: secrets never appear in argv (visible in `ps`) or logs;
# database tools receive credentials via PG* environment variables, the
# alert webhook URL via curl's stdin config, and passphrases via files.

# ops_sanitize_token <string>: keep only JSON/log-safe characters.
ops_sanitize_token() {
  printf '%s' "$1" | tr -c 'A-Za-z0-9._-' '_'
}

# ops_url_decode <string>: percent-decode (DSN userinfo/host/db parts).
ops_url_decode() {
  local s="$1" out="" i=0 ch hex
  while [[ ${i} -lt ${#s} ]]; do
    ch="${s:${i}:1}"
    if [[ "${ch}" == "%" && "${s:$((i + 1)):2}" =~ ^[0-9A-Fa-f]{2}$ ]]; then
      hex="${s:$((i + 1)):2}"
      # shellcheck disable=SC2059
      out+="$(printf "\\x${hex}")"
      i=$((i + 3))
    else
      out+="${ch}"
      i=$((i + 1))
    fi
  done
  printf '%s' "${out}"
}

# ops_parse_database_url <dsn>
# Parses a postgres:// URL into PG* variables (exported) plus
# OPS_DB_HOST / OPS_DB_PORT / OPS_DB_NAME / OPS_DB_USER for display and
# confirmation binding. The password goes only into PGPASSWORD (process
# environment), never argv. Query parameters are NOT silently dropped:
# sslmode/connect_timeout/application_name are honored; anything that could
# retarget the connection (host/port/dbname/user/password/...) or is unknown
# is refused, so the confirmed target is the actual target.
ops_parse_database_url() {
  local dsn="$1"
  ops_clear_pg_env
  if [[ "${dsn}" == *'#'* ]]; then
    echo "ERROR: database URL must not contain a fragment" >&2
    return 1
  fi
  local query=""
  local no_query="${dsn}"
  if [[ "${dsn}" == *'?'* ]]; then
    query="${dsn#*\?}"
    no_query="${dsn%%\?*}"
  fi
  case "${no_query}" in
    postgres://*|postgresql://*) ;;
    *)
      echo "ERROR: database URL must be a postgres:// URL so the target can be confirmed exactly; keyword DSNs are refused." >&2
      return 1
      ;;
  esac
  local rest="${no_query#*://}"
  if [[ "${rest}" != */* ]]; then
    echo "ERROR: database URL has no database name in its path: refusing to guess the target." >&2
    return 1
  fi
  local authority="${rest%%/*}"
  local db_path="${rest#*/}"
  OPS_DB_NAME="$(ops_url_decode "${db_path}")"
  if [[ -z "${OPS_DB_NAME}" || "${OPS_DB_NAME}" == */* ]]; then
    echo "ERROR: could not parse a single database name from database URL path." >&2
    return 1
  fi
  local userinfo="" hostport="${authority}"
  if [[ "${authority}" == *@* ]]; then
    userinfo="${authority%@*}"
    hostport="${authority##*@}"
  fi
  OPS_DB_USER=""
  local password=""
  if [[ -n "${userinfo}" ]]; then
    if [[ "${userinfo}" == *:* ]]; then
      OPS_DB_USER="$(ops_url_decode "${userinfo%%:*}")"
      password="$(ops_url_decode "${userinfo#*:}")"
    else
      OPS_DB_USER="$(ops_url_decode "${userinfo}")"
    fi
  fi
  OPS_DB_HOST=""
  OPS_DB_PORT="5432"
  if [[ -n "${hostport}" ]]; then
    if [[ "${hostport}" == \[*\]* ]]; then
      OPS_DB_HOST="${hostport%%]*}]"
      local after_bracket="${hostport#*]}"
      if [[ "${after_bracket}" == :* ]]; then
        OPS_DB_PORT="${after_bracket#:}"
      elif [[ -n "${after_bracket}" ]]; then
        echo "ERROR: malformed host:port in database URL" >&2
        return 1
      fi
    elif [[ "${hostport}" == *:* ]]; then
      OPS_DB_HOST="${hostport%%:*}"
      OPS_DB_PORT="${hostport##*:}"
    else
      OPS_DB_HOST="${hostport}"
    fi
  fi
  OPS_DB_HOST="$(ops_url_decode "${OPS_DB_HOST}")"
  if [[ ! "${OPS_DB_PORT}" =~ ^[0-9]+$ ]]; then
    echo "ERROR: non-numeric port in database URL" >&2
    return 1
  fi

  # Query parameters: honor a small safe set, refuse the rest loudly.
  PGSSLMODE=""
  PGCONNECT_TIMEOUT=""
  PGAPPNAME=""
  if [[ -n "${query}" ]]; then
    local pair key val
    local IFS='&'
    # shellcheck disable=SC2206
    local -a pairs=(${query})
    unset IFS
    for pair in "${pairs[@]}"; do
      [[ -z "${pair}" ]] && continue
      key="$(ops_url_decode "${pair%%=*}")"
      val=""
      if [[ "${pair}" == *=* ]]; then
        val="$(ops_url_decode "${pair#*=}")"
      fi
      case "${key}" in
        sslmode) PGSSLMODE="${val}" ;;
        connect_timeout) PGCONNECT_TIMEOUT="${val}" ;;
        application_name) PGAPPNAME="${val}" ;;
        *)
          echo "ERROR: unsupported database URL query parameter '${key}': refusing to silently ignore it (it could retarget the connection). Supported: sslmode, connect_timeout, application_name." >&2
          return 1
          ;;
      esac
    done
  fi

  export PGDATABASE="${OPS_DB_NAME}"
  if [[ -n "${OPS_DB_HOST}" ]]; then
    # A percent-encoded socket directory (host=%2Fvar%2Frun%2Fpostgresql)
    # decodes to a path; libpq treats a leading / as a Unix socket dir.
    export PGHOST="${OPS_DB_HOST}"
  else
    unset PGHOST || true
  fi
  export PGPORT="${OPS_DB_PORT}"
  if [[ -n "${OPS_DB_USER}" ]]; then export PGUSER="${OPS_DB_USER}"; else unset PGUSER || true; fi
  if [[ -n "${password}" ]]; then export PGPASSWORD="${password}"; else unset PGPASSWORD || true; fi
  if [[ -n "${PGSSLMODE}" ]]; then export PGSSLMODE; else unset PGSSLMODE || true; fi
  if [[ -n "${PGCONNECT_TIMEOUT}" ]]; then export PGCONNECT_TIMEOUT; else unset PGCONNECT_TIMEOUT || true; fi
  if [[ -n "${PGAPPNAME}" ]]; then export PGAPPNAME; else unset PGAPPNAME || true; fi
  export OPS_DB_HOST OPS_DB_PORT OPS_DB_NAME OPS_DB_USER
  return 0
}

# ops_target_id: "host:port/dbname" identity used for confirmations.
# A socket target is rendered as socket:<dir>:port/dbname.
ops_target_id() {
  local host="${OPS_DB_HOST:-}"
  if [[ -z "${host}" ]]; then
    host="(local-socket)"
  fi
  printf '%s:%s/%s' "${host}" "${OPS_DB_PORT:-5432}" "${OPS_DB_NAME:-}"
}

# ops_find_binary <name> <script_dir>: locate a release binary (ops/migrate/
# server). Search order: $INPARTNER_OPS_BIN (ops only), <app_root>/current,
# sibling of the scripts dir, repo bin/, PATH. Prints path or returns 1.
ops_find_binary() {
  local name="$1" script_dir="${2:-}"
  local app_root="${INPARTNER_APP_ROOT:-/opt/inpartner-lms}"
  if [[ "${name}" == "ops" && -n "${INPARTNER_OPS_BIN:-}" && -x "${INPARTNER_OPS_BIN}" ]]; then
    printf '%s' "${INPARTNER_OPS_BIN}"
    return 0
  fi
  local candidate
  for candidate in \
    "${app_root}/current/${name}" \
    "${script_dir}/../current/${name}" \
    "${script_dir}/${name}" \
    "${script_dir}/../../bin/${name}" \
    "${script_dir}/../../bin/linux-amd64/${name}"; do
    if [[ -n "${script_dir}" && -x "${candidate}" ]]; then
      printf '%s' "${candidate}"
      return 0
    fi
  done
  if command -v "inpartner-${name}" >/dev/null 2>&1; then
    command -v "inpartner-${name}"
    return 0
  fi
  return 1
}

# ops_require_binary <name> <script_dir>: like ops_find_binary but exits the
# calling script with a clear message. Sets OPS_BIN_<NAME upper>.
ops_require_binary() {
  local name="$1" script_dir="${2:-}"
  local found=""
  if ! found="$(ops_find_binary "${name}" "${script_dir}")"; then
    echo "ERROR: required release binary '${name}' not found (looked in ${INPARTNER_APP_ROOT:-/opt/inpartner-lms}/current, next to the scripts, and repo bin/). Build/install the full release (server, migrate, seed, ops) first; see docs/deployment.md." >&2
    return 1
  fi
  printf '%s' "${found}"
}

# ops_lock_file_perms <lockfile>
# Deploy/rollback run as root, backup/monitor as the app user: the lock
# file must stay flock-able by both, via group access only (0660
# root:inpartner-lms / inpartner-lms:inpartner-lms). Never world-writable: any local
# user could otherwise hold the ops lock and block deploys/backups. The
# app group is created by the systemd unit setup; on dev/test hosts the
# owner alone still works with 0660.
ops_lock_file_perms() {
  local lockfile="$1"
  chgrp "${INPARTNER_APP_GROUP:-inpartner-lms}" "${lockfile}" 2>/dev/null || true
  chmod 0660 "${lockfile}" 2>/dev/null || true
}

# ops_acquire_lock <lockfile> [wait_seconds]
# Takes an exclusive flock held until process exit. Returns 1 with a clear
# message if another ops process holds it beyond the wait.
OPS_LOCK_FD=""
ops_acquire_lock() {
  local lockfile="$1" wait_s="${2:-30}"
  if ! command -v flock >/dev/null 2>&1; then
    echo "ERROR: flock is required for ops locking but not installed (util-linux)." >&2
    return 1
  fi
  mkdir -p "$(dirname "${lockfile}")" 2>/dev/null || true
  exec {OPS_LOCK_FD}>"${lockfile}" || {
    echo "ERROR: cannot open ops lock file ${lockfile}" >&2
    return 1
  }
  ops_lock_file_perms "${lockfile}"
  if ! flock -w "${wait_s}" "${OPS_LOCK_FD}"; then
    echo "ERROR: another ops process holds ${lockfile}; refusing to run concurrently (waited ${wait_s}s)." >&2
    return 1
  fi
  printf '%s pid=%s since=%s\n' "$(basename "$0")" "$$" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" >&"${OPS_LOCK_FD}" || true
  return 0
}

# ops_send_webhook <event> <stage> <exit_code>
# POSTs a generic JSON alert to $ALERT_WEBHOOK_URL. The URL (which usually
# embeds a secret token) is passed via curl's stdin config, never argv, and
# the payload contains no secrets/paths. Returns 0 if delivered or not
# configured; 1 if configured but delivery failed.
ops_send_webhook() {
  local event="$1" stage="$2" rc="$3"
  if [[ -z "${ALERT_WEBHOOK_URL:-}" ]]; then
    return 0
  fi
  if ! command -v curl >/dev/null 2>&1; then
    echo "WARN: ALERT_WEBHOOK_URL is set but curl is not installed; alert not sent" >&2
    return 1
  fi
  local payload
  payload="{\"event\":\"$(ops_sanitize_token "${event}")\",\"service\":\"inpartner-lms\",\"hostname\":\"$(ops_sanitize_token "$(hostname 2>/dev/null || echo unknown)")\",\"timestamp_utc\":\"$(date -u +%Y-%m-%dT%H:%M:%SZ)\",\"stage\":\"$(ops_sanitize_token "${stage}")\",\"exit_code\":${rc}}"
  # Escape for curl config syntax: backslash and double quote.
  local esc_url="${ALERT_WEBHOOK_URL//\\/\\\\}"
  esc_url="${esc_url//\"/\\\"}"
  local esc_payload="${payload//\\/\\\\}"
  esc_payload="${esc_payload//\"/\\\"}"
  if printf 'url = "%s"\nrequest = "POST"\nheader = "Content-Type: application/json"\ndata = "%s"\nmax-time = 10\nfail\nsilent\nshow-error\n' \
      "${esc_url}" "${esc_payload}" | curl --config - >/dev/null 2>&1; then
    return 0
  fi
  echo "WARN: failed to send alert webhook (original error is unchanged)" >&2
  return 1
}

# ops_health_check <url> <expected_version_or_empty> <attempts> <interval>
# Succeeds only when /healthz answers status ok AND, when an expected
# version is given, the body's version matches it exactly (proving the new
# release is the one serving). Prints the body on success.
ops_health_check() {
  local url="$1" expected="$2" attempts="$3" interval="$4"
  local attempt=1 body=""
  while [[ "${attempt}" -le "${attempts}" ]]; do
    if body="$(curl -fsS --max-time 3 "${url}" 2>/dev/null)" \
        && [[ "${body}" == *'"status":"ok"'* ]] \
        && [[ "${body}" != *'"schema":"mismatch"'* ]] \
        && [[ "${body}" != *'"storage":"fail"'* ]] \
        && [[ "${body}" != *'"write":"fail"'* ]]; then
      if [[ -z "${expected}" || "${body}" == *"\"version\":\"${expected}\""* ]]; then
        printf '%s' "${body}"
        return 0
      fi
      echo "[health] answering but version mismatch (expected ${expected}): ${body}" >&2
    fi
    attempt=$((attempt + 1))
    if [[ "${attempt}" -le "${attempts}" ]]; then
      sleep "${interval}"
    fi
  done
  return 1
}

# ops_sha256_file <file>: print hex digest.
ops_sha256_file() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print $1}'
  else
    echo "ERROR: neither sha256sum nor shasum is installed" >&2
    return 1
  fi
}

# ops_verify_sidecar <archive>: the .sha256 sidecar is MANDATORY (checksum
# wajib); verify it. Returns 1 with message on any problem.
ops_verify_sidecar() {
  local archive="$1"
  if [[ ! -f "${archive}.sha256" ]]; then
    echo "ERROR: mandatory checksum sidecar ${archive}.sha256 is missing; refusing to trust the archive." >&2
    return 1
  fi
  local expected actual
  expected="$(awk 'NR==1{print $1}' "${archive}.sha256")"
  if [[ ! "${expected}" =~ ^[0-9a-fA-F]{64}$ ]]; then
    echo "ERROR: checksum sidecar ${archive}.sha256 is malformed." >&2
    return 1
  fi
  actual="$(ops_sha256_file "${archive}")" || return 1
  if [[ "${actual,,}" != "${expected,,}" ]]; then
    echo "ERROR: archive checksum verification FAILED for ${archive}." >&2
    return 1
  fi
  return 0
}

# --- Publish / ownership / identity helpers -----------------------------------

# ops_fsync_dir <dir>: durability barrier after an atomic rename, so a
# crash cannot resurrect a missing/partial marker or archive name.
ops_fsync_dir() {
  local dir="$1"
  if [[ -n "${OPS_BIN:-}" && -x "${OPS_BIN:-}" ]]; then
    "${OPS_BIN}" fsync-dir --dir "${dir}" 2>/dev/null && return 0
  fi
  if command -v python3 >/dev/null 2>&1; then
    python3 -c 'import os,sys; fd=os.open(sys.argv[1],os.O_RDONLY); os.fsync(fd); os.close(fd)' "${dir}" 2>/dev/null && return 0
  fi
  sync 2>/dev/null || true
  return 0
}

# ops_atomic_write <path> <mode>: stdin -> temp file in same dir -> fsync ->
# rename -> fsync dir. A crash never leaves a torn marker under its final
# name, and readers (monitor) never see a half-written state file.
ops_atomic_write() {
  local path="$1" mode="${2:-600}"
  local dir tmp
  dir="$(dirname "${path}")"
  mkdir -p "${dir}" || return 1
  tmp="$(mktemp "${dir}/.tmp.XXXXXX")" || return 1
  if ! cat > "${tmp}"; then
    rm -f "${tmp}"
    return 1
  fi
  chmod "${mode}" "${tmp}" 2>/dev/null || true
  # fsync the temp file before rename (dd conv=fsync on a no-op rewrite is
  # not portable; python3/ops cover the VPS, sync is the fallback).
  if command -v python3 >/dev/null 2>&1; then
    python3 -c 'import os,sys; fd=os.open(sys.argv[1],os.O_RDWR); os.fsync(fd); os.close(fd)' "${tmp}" 2>/dev/null || true
  fi
  mv -f "${tmp}" "${path}" || { rm -f "${tmp}"; return 1; }
  ops_fsync_dir "${dir}"
  ops_chown_app "${path}" || true
  return 0
}

# ops_chown_app [-r] <path>...: when running as root, hand files to the app
# user. Restore/deploy/backup run under sudo, but the application (and the
# backup/monitor units) run as inpartner-lms: root-owned storage/archives/
# markers are exactly how a "successful" restore left the app unable to
# write. Returns 1 when root but chown failed (caller decides fail-closed).
ops_chown_app() {
  local recursive=false
  if [[ "${1:-}" == "-r" ]]; then
    recursive=true
    shift
  fi
  if [[ "$(id -u 2>/dev/null || echo 1)" != "0" ]]; then
    return 0
  fi
  local user="${INPARTNER_APP_USER:-inpartner-lms}"
  local group="${INPARTNER_APP_GROUP:-inpartner-lms}"
  if ! id "${user}" >/dev/null 2>&1; then
    echo "WARN: app user '${user}' does not exist; cannot chown $* (set INPARTNER_APP_USER)" >&2
    return 1
  fi
  if [[ "${recursive}" == "true" ]]; then
    chown -R "${user}:${group}" "$@"
  else
    chown "${user}:${group}" "$@"
  fi
}

# ops_env_file_get <file> <var>: print one variable from an env file using
# the safe parser, in a subshell so the caller's environment is untouched.
# Prints empty when unset. Used for backup-vs-app env drift checks.
ops_env_file_get() {
  local file="$1" var="$2"
  (
    load_env_file "${file}" "${var}" >/dev/null 2>&1 || exit 0
    printf '%s' "${!var:-}"
  )
}

# ops_binary_version <binary>: build-time stamp of a release binary
# (server/ops `version`), empty when unknown/legacy.
ops_binary_version() {
  local out=""
  out="$("$1" version 2>/dev/null | head -n 1 | tr -d '[:space:]')" || true
  printf '%s' "${out}"
}

# ops_expected_schema <migrate-binary>: EXPECTED_SCHEMA of that binary,
# empty for legacy binaries without the `expected` subcommand.
ops_expected_schema() {
  local out=""
  out="$("$1" expected 2>/dev/null | sed -n 's/^EXPECTED_SCHEMA=//p' | tail -n 1)" || true
  if [[ "${out}" =~ ^[0-9]+$ ]]; then
    printf '%s' "${out}"
  fi
}

# ops_parse_s3_remote <s3://bucket[/prefix]>: sets OPS_S3_BUCKET /
# OPS_S3_PREFIX (prefix may be empty; no leading/trailing slash). The old
# ${remote#*/} parsing silently produced bucket-as-prefix when no prefix
# was configured, verifying/pruning the wrong keys.
ops_parse_s3_remote() {
  local remote="$1"
  case "${remote}" in
    s3://*) ;;
    *) echo "ERROR: OFFSITE_REMOTE for aws must look like s3://<bucket>[/<prefix>], got: ${remote}" >&2; return 1 ;;
  esac
  local rest="${remote#s3://}"
  OPS_S3_BUCKET="${rest%%/*}"
  if [[ "${rest}" == */* ]]; then
    OPS_S3_PREFIX="${rest#*/}"
  else
    OPS_S3_PREFIX=""
  fi
  OPS_S3_PREFIX="${OPS_S3_PREFIX%/}"
  if [[ ! "${OPS_S3_BUCKET}" =~ ^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$ ]]; then
    echo "ERROR: invalid S3 bucket name in OFFSITE_REMOTE: '${OPS_S3_BUCKET}'" >&2
    return 1
  fi
  case "/${OPS_S3_PREFIX}/" in
    *"/../"*|*"//"*)
      echo "ERROR: invalid S3 prefix in OFFSITE_REMOTE: '${OPS_S3_PREFIX}'" >&2
      return 1
      ;;
  esac
  export OPS_S3_BUCKET OPS_S3_PREFIX
  return 0
}

# ops_s3_key <filename>: full object key for a file under the parsed prefix.
ops_s3_key() {
  if [[ -n "${OPS_S3_PREFIX:-}" ]]; then
    printf '%s/%s' "${OPS_S3_PREFIX}" "$1"
  else
    printf '%s' "$1"
  fi
}

# ops_validate_rclone_remote <remote:path>: remote name charset + no
# traversal in the path part.
ops_validate_rclone_remote() {
  local remote="$1"
  if [[ "${remote}" != *:* ]]; then
    echo "ERROR: OFFSITE_REMOTE for rclone must look like <remote>:<path>, got: ${remote}" >&2
    return 1
  fi
  local name="${remote%%:*}" path="${remote#*:}"
  if [[ ! "${name}" =~ ^[A-Za-z0-9][A-Za-z0-9_-]*$ ]]; then
    echo "ERROR: invalid rclone remote name: '${name}'" >&2
    return 1
  fi
  case "/${path}/" in
    *"/../"*)
      echo "ERROR: rclone remote path must not contain '..': ${remote}" >&2
      return 1
      ;;
  esac
  return 0
}

# ops_passphrase_length <file>: length of the first line (never prints it).
ops_passphrase_length() {
  local line=""
  IFS= read -r line < "$1" || true
  line="${line%$'\r'}"
  printf '%s' "${#line}"
}

# ops_clear_pg_env: drop inherited libpq variables so only the parsed DSN
# decides the connection target.
ops_clear_pg_env() {
  unset PGHOST PGPORT PGDATABASE PGUSER PGPASSWORD PGPASSFILE PGSERVICE \
    PGSERVICEFILE PGSSLMODE PGSSLCERT PGSSLKEY PGSSLROOTCERT \
    PGCONNECT_TIMEOUT PGAPPNAME PGOPTIONS 2>/dev/null || true
}

# ops_backup_ts_epoch <YYYYMMDDTHHMMSSZ|ISO8601>: epoch seconds or empty.
ops_backup_ts_epoch() {
  local ts="$1" iso=""
  if [[ "${ts}" =~ ^([0-9]{4})([0-9]{2})([0-9]{2})T([0-9]{2})([0-9]{2})([0-9]{2})Z$ ]]; then
    iso="${BASH_REMATCH[1]}-${BASH_REMATCH[2]}-${BASH_REMATCH[3]}T${BASH_REMATCH[4]}:${BASH_REMATCH[5]}:${BASH_REMATCH[6]}Z"
  else
    iso="${ts}"
  fi
  date -u -d "${iso}" +%s 2>/dev/null || date -u -j -f '%Y-%m-%dT%H:%M:%SZ' "${iso}" +%s 2>/dev/null || true
}
