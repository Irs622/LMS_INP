#!/usr/bin/env bash
set -euo pipefail

# Validate nginx + systemd deployment artifacts without a VPS:
# - nginx -t on the full site + bootstrap site with a dummy certificate
# - both sites started on local ports to prove that certificate verification
#   tokens never reach the access or error log
# - systemd-analyze verify on all units (exec paths stubbed to /bin/true,
#   env files dropped: this checks unit syntax/sandbox directives, not
#   whether the release is installed)
# Missing tools are a loud SKIP locally; CI installs both and sets
# VALIDATE_DEPLOY_REQUIRE=1 so a skip there is a failure.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DEPLOY_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
REQUIRE="${VALIDATE_DEPLOY_REQUIRE:-0}"
TMP="$(mktemp -d)"
cleanup() {
  if [[ -s "${TMP}/nginx.pid" ]]; then
    kill "$(cat "${TMP}/nginx.pid")" 2>/dev/null || true
  fi
  rm -rf "${TMP}"
}
trap cleanup EXIT

fail=0

# Requests token URLs in every way that makes nginx log a request line: plain
# http, over the rate limit, and with the upstream down.
check_token_logs() {
  local conf="$1" marker="VALIDATE-DEPLOY-TOKEN" path url codes=""
  local -a bases=("http://127.0.0.1:18080")
  : > "${TMP}/logs/access.log"
  : > "${TMP}/logs/error.log"
  if ! nginx -c "${TMP}/nginx.conf" -p "${TMP}" 2>"${TMP}/nginx-start.log"; then
    echo "FAIL - start nginx ${conf}" >&2
    cat "${TMP}/nginx-start.log" >&2
    return 1
  fi
  if [[ "${conf}" == "inpartner-lms.conf" ]]; then
    bases+=("https://127.0.0.1:18443")
  fi
  for url in "${bases[@]}"; do
    for path in /verify /api/v1/certificates/verify; do
      codes+="$(curl -sk --max-time 20 \
        -o /dev/null -w '%{http_code} ' "${url}${path}/${marker}?[1-30]" || true)"
    done
  done
  # Proves that logging itself works, so an empty result means something.
  if [[ "${conf}" == "inpartner-lms.conf" ]]; then
    curl -sk --max-time 20 -o /dev/null "https://127.0.0.1:18443/log-probe" || true
  fi
  nginx -c "${TMP}/nginx.conf" -p "${TMP}" -s quit 2>/dev/null || true
  for _ in $(seq 1 50); do
    [[ -e "${TMP}/nginx.pid" ]] || break
    sleep 0.1
  done

  if grep -h "${marker}" "${TMP}/logs/access.log" "${TMP}/logs/error.log" >"${TMP}/leaks.log"; then
    echo "FAIL - ${conf} writes verification tokens to its logs:" >&2
    head -n 3 "${TMP}/leaks.log" >&2
    return 1
  fi
  if [[ "${conf}" == "inpartner-lms.conf" ]]; then
    if [[ "${codes}" != *301* || "${codes}" != *429* ]] || ! grep -q log-probe "${TMP}/logs/access.log"; then
      echo "FAIL - ${conf} token log check did not exercise the site (codes: ${codes})" >&2
      return 1
    fi
  elif [[ "${codes}" != *503* ]]; then
    echo "FAIL - ${conf} token log check did not exercise the site (codes: ${codes})" >&2
    return 1
  fi
  echo "ok - no verification token in logs ${conf}"
}

if command -v nginx >/dev/null 2>&1 && command -v openssl >/dev/null 2>&1 && command -v curl >/dev/null 2>&1; then
  mkdir -p "${TMP}/certs" "${TMP}/www" "${TMP}/logs" "${TMP}/tmp"
  openssl req -x509 -newkey rsa:2048 -nodes -days 1 \
    -keyout "${TMP}/certs/privkey.pem" -out "${TMP}/certs/fullchain.pem" \
    -subj "/CN=lms.inpartner.co.id" >/dev/null 2>&1
  cp "${TMP}/certs/fullchain.pem" "${TMP}/certs/chain.pem"
  for conf in inpartner-lms.conf inpartner-lms-bootstrap.conf; do
    sed -e "s|/etc/letsencrypt/live/lms.inpartner.co.id|${TMP}/certs|g" \
        -e "s|/var/www/certbot|${TMP}/www|g" \
        -e 's|listen 80\([^0-9]\)|listen 18080\1|g' \
        -e 's|listen \[::\]:80\([^0-9]\)|listen [::]:18080\1|g' \
        -e 's|listen 443\([^0-9]\)|listen 18443\1|g' \
        -e 's|listen \[::\]:443\([^0-9]\)|listen [::]:18443\1|g' \
        "${DEPLOY_DIR}/nginx/${conf}" > "${TMP}/site.conf"
    cat > "${TMP}/nginx.conf" <<EOF
pid ${TMP}/nginx.pid;
error_log ${TMP}/logs/error.log;
events { worker_connections 64; }
http {
    access_log ${TMP}/logs/access.log;
    # Same as Ubuntu's stock nginx.conf: a site repeating it at http level fails.
    gzip on;
    client_body_temp_path ${TMP}/tmp/body;
    proxy_temp_path ${TMP}/tmp/proxy;
    fastcgi_temp_path ${TMP}/tmp/fastcgi;
    uwsgi_temp_path ${TMP}/tmp/uwsgi;
    scgi_temp_path ${TMP}/tmp/scgi;
    include ${TMP}/site.conf;
}
EOF
    if nginx -t -c "${TMP}/nginx.conf" -p "${TMP}" 2>"${TMP}/nginx-test.log"; then
      echo "ok - nginx -t ${conf}"
      check_token_logs "${conf}" || fail=1
    else
      echo "FAIL - nginx -t ${conf}" >&2
      cat "${TMP}/nginx-test.log" >&2
      fail=1
    fi
  done
else
  echo "SKIP - nginx/openssl/curl not installed; nginx config not validated" >&2
  [[ "${REQUIRE}" == "1" ]] && fail=1
fi

if command -v systemd-analyze >/dev/null 2>&1; then
  mkdir -p "${TMP}/units"
  for unit in "${DEPLOY_DIR}"/systemd/*; do
    sed -e 's|^ExecStart=/opt/inpartner-lms/[^ ]*|ExecStart=/bin/true|' \
        -e '/^EnvironmentFile=/d' \
        -e 's|^User=.*|User=root|' -e 's|^Group=.*|Group=root|' \
        -e 's|^WorkingDirectory=.*|WorkingDirectory=/|' \
        "${unit}" > "${TMP}/units/$(basename "${unit}")"
  done
  if systemd-analyze verify "${TMP}"/units/*.service "${TMP}"/units/*.timer 2>"${TMP}/systemd.log"; then
    echo "ok - systemd-analyze verify (all units)"
  else
    echo "FAIL - systemd-analyze verify" >&2
    cat "${TMP}/systemd.log" >&2
    fail=1
  fi
else
  echo "SKIP - systemd-analyze not installed; units not validated" >&2
  [[ "${REQUIRE}" == "1" ]] && fail=1
fi

exit "${fail}"
