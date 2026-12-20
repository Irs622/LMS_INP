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

# Variables this project is known to use. Keep APP_TIMEZONE here: the app
# reads it (default Asia/Jakarta) even though older env examples omit it.
ENV_LIB_KNOWN_VARS=(
  APP_ADDR APP_BASE_URL APP_ENV APP_TIMEZONE
  DATABASE_URL STORAGE_DIR LOG_LEVEL
  SESSION_COOKIE_NAME SESSION_TTL_HOURS TRUSTED_PROXIES
  SEED_ADMIN SEED_ADMIN_EMAIL SEED_ADMIN_NAME SEED_ADMIN_PASSWORD
  SEED_EXTERNAL_LEARNER SEED_EXTERNAL_LEARNER_EMAIL SEED_EXTERNAL_LEARNER_NAME
  SEED_EXTERNAL_LEARNER_ORG SEED_EXTERNAL_LEARNER_PASSWORD
  SEED_INSTRUCTOR SEED_INSTRUCTOR_EMAIL SEED_INSTRUCTOR_NAME SEED_INSTRUCTOR_PASSWORD
  SEED_LEARNER SEED_LEARNER_EMAIL SEED_LEARNER_NAME SEED_LEARNER_PASSWORD
  SEED_LEARNING_ADMIN SEED_LEARNING_ADMIN_EMAIL SEED_LEARNING_ADMIN_NAME
  SEED_LEARNING_ADMIN_PASSWORD
  BACKUP_LOCAL_DIR BACKUP_RETENTION_DAYS BACKUP_ENCRYPTION_PASSPHRASE_FILE
  BACKUP_REQUIRE_OFFSITE BACKUP_FAILURE_MARKER
  OFFSITE_TOOL OFFSITE_REMOTE AWS_ENDPOINT_URL
  ALERT_WEBHOOK_URL ALLOW_PRODUCTION_MIGRATE_DOWN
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
