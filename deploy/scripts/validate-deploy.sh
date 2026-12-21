#!/usr/bin/env bash
set -euo pipefail

# Validate nginx + systemd deployment artifacts without a VPS:
# - nginx -t on the full site + bootstrap site with a dummy certificate
# - systemd-analyze verify on all units (exec paths stubbed to /bin/true,
#   env files dropped: this checks unit syntax/sandbox directives, not
#   whether the release is installed)
# Missing tools are a loud SKIP locally; CI installs both and sets
# VALIDATE_DEPLOY_REQUIRE=1 so a skip there is a failure.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DEPLOY_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
REQUIRE="${VALIDATE_DEPLOY_REQUIRE:-0}"
TMP="$(mktemp -d)"
trap 'rm -rf "${TMP}"' EXIT

fail=0

if command -v nginx >/dev/null 2>&1 && command -v openssl >/dev/null 2>&1; then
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
    else
      echo "FAIL - nginx -t ${conf}" >&2
      cat "${TMP}/nginx-test.log" >&2
      fail=1
    fi
  done
else
  echo "SKIP - nginx/openssl not installed; nginx config not validated" >&2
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
