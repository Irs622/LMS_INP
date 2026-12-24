#!/usr/bin/env bash
set -euo pipefail

# Validate nginx, Apache and systemd deployment artifacts without a VPS:
# - nginx -t on the full site + bootstrap site with a dummy certificate
# - both sites started on local ports to prove that certificate verification
#   tokens never reach the access or error log
# - the Apache site started next to another site, before and after the first
#   certificate: same token check, plus client headers that must be overwritten
# - systemd-analyze verify on all units (exec paths stubbed to /bin/true,
#   env files dropped: this checks unit syntax/sandbox directives, not
#   whether the release is installed)
# Missing tools are a loud SKIP locally; CI installs them and sets
# VALIDATE_DEPLOY_REQUIRE=1 so a skip there is a failure.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DEPLOY_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
REQUIRE="${VALIDATE_DEPLOY_REQUIRE:-0}"
TMP="$(mktemp -d)"
cleanup() {
  if [[ -s "${TMP}/nginx.pid" ]]; then
    kill "$(cat "${TMP}/nginx.pid")" 2>/dev/null || true
  fi
  if [[ -s "${TMP}/apache.pid" ]]; then
    kill "$(cat "${TMP}/apache.pid")" 2>/dev/null || true
  fi
  if [[ -n "${BACKEND_PID:-}" ]]; then
    kill "${BACKEND_PID}" 2>/dev/null || true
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

APACHE_MODULES="${APACHE_MODULES_DIR:-/usr/lib/apache2/modules}"
LMS_HOST="lms.inpartner.co.id"

# apache_get <http|https> <host> <path> [curl args...]
apache_get() {
  local scheme="$1" host="$2" path="$3" port=18081
  shift 3
  [[ "${scheme}" == "https" ]] && port=18444
  curl -sk --max-time 20 --path-as-is \
    --resolve "${host}:${port}:127.0.0.1" "$@" "${scheme}://${host}:${port}${path}" || true
}

apache_stop() {
  local pid=""
  pid="$(cat "${TMP}/apache.pid" 2>/dev/null || true)"
  [[ -n "${pid}" ]] && kill "${pid}" 2>/dev/null
  for _ in $(seq 1 50); do
    [[ -e "${TMP}/apache.pid" ]] || break
    sleep 0.1
  done
}

expect() {
  local name="$1" want="$2" got="$3"
  if [[ "${got}" == *"${want}"* ]]; then
    echo "ok - apache ${name}"
  else
    echo "FAIL - apache ${name}: expected '${want}', got '${got}'" >&2
    fail=1
  fi
}

check_apache() {
  local module marker="VALIDATE-DEPLOY-TOKEN" out scheme path
  mkdir -p "${TMP}/apache/logs" "${TMP}/apache/le" "${TMP}/apache/www/.well-known/acme-challenge" "${TMP}/apache/other"
  echo "acme-ok" > "${TMP}/apache/www/.well-known/acme-challenge/probe"
  echo "other-site" > "${TMP}/apache/other/index.html"
  sed -e "s|/etc/letsencrypt/live|${TMP}/apache/le|g" \
      -e "s|/var/www/certbot|${TMP}/apache/www|g" \
      -e 's|\(<VirtualHost .*\):80 127\.0\.0\.1:80>|\1:18081 127.0.0.1:18081>|' \
      -e 's|\(<VirtualHost .*\):443 127\.0\.0\.1:443>|\1:18444 127.0.0.1:18444>|' \
      -e 's|127\.0\.0\.1:8080|127.0.0.1:18082|g' \
      "${DEPLOY_DIR}/apache/inpartner-lms.conf" > "${TMP}/apache/site.conf"
  {
    echo "ServerRoot ${TMP}/apache"
    echo "ServerName localhost"
    echo "PidFile ${TMP}/apache.pid"
    echo "ErrorLog logs/main-error_log"
    [[ "$(id -u)" == "0" ]] && printf 'User nobody\nGroup nogroup\n'
    for module in mpm_prefork authn_core authz_core authz_host alias dir headers mime \
      proxy proxy_http rewrite setenvif socache_shmcb ssl; do
      echo "LoadModule ${module}_module ${APACHE_MODULES}/mod_${module}.so"
    done
    cat <<EOF
TypesConfig /dev/null
Listen 127.0.0.1:18081
Listen 127.0.0.1:18444
CustomLog logs/main-access_log "%r %{Referer}i"
<Directory "${TMP}/apache/other">
  Require all granted
</Directory>
<VirtualHost 127.0.0.1:18081>
  ServerName other.example
  DocumentRoot ${TMP}/apache/other
</VirtualHost>
<VirtualHost 127.0.0.1:18444>
  ServerName other.example
  DocumentRoot ${TMP}/apache/other
  SSLEngine on
  SSLCertificateFile ${TMP}/certs/fullchain.pem
  SSLCertificateKeyFile ${TMP}/certs/privkey.pem
</VirtualHost>
Include ${TMP}/apache/site.conf
EOF
  } > "${TMP}/apache/httpd.conf"
  chmod 0755 "${TMP}"

  # Stands in for the Go application and repeats the headers it received.
  python3 -c '
import http.server
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path.endswith("-drop"):
            self.close_connection = True
            return
        body = "".join("%s=%s\n" % (k, self.headers.get_all(k)) for k in
            ("Host", "X-Real-IP", "X-Forwarded-For", "X-Forwarded-Proto")) + "path=" + self.path
        self.send_response(200)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body.encode())
    def log_message(self, *a): pass
http.server.ThreadingHTTPServer(("127.0.0.1", 18082), H).serve_forever()' &
  BACKEND_PID=$!

  # 1. Before the first certificate: only the ACME challenge is served.
  if ! apache2 -f "${TMP}/apache/httpd.conf" -k start 2>"${TMP}/apache-start.log"; then
    echo "FAIL - start apache without certificate" >&2
    cat "${TMP}/apache-start.log" >&2
    fail=1
    return
  fi
  expect "serves the ACME challenge before the certificate" "acme-ok" \
    "$(apache_get http "${LMS_HOST}" /.well-known/acme-challenge/probe --retry 5 --retry-connrefused)"
  expect "answers 503 before the certificate" "503" \
    "$(apache_get http "${LMS_HOST}" / -o /dev/null -w '%{http_code}')"
  apache_stop

  # 2. With the certificate.
  mkdir -p "${TMP}/apache/le/${LMS_HOST}"
  cp "${TMP}/certs/"*.pem "${TMP}/apache/le/${LMS_HOST}/"
  if ! apache2 -f "${TMP}/apache/httpd.conf" -k start 2>"${TMP}/apache-start.log"; then
    echo "FAIL - start apache with certificate" >&2
    cat "${TMP}/apache-start.log" >&2
    fail=1
    return
  fi
  expect "still serves the ACME challenge" "acme-ok" \
    "$(apache_get http "${LMS_HOST}" /.well-known/acme-challenge/probe --retry 5 --retry-connrefused)"
  expect "redirects http to https" "301 https://${LMS_HOST}/a%20b?c=%20d" \
    "$(apache_get http "${LMS_HOST}" '/a%20b?c=%20d' -o /dev/null -w '%{http_code} %{redirect_url}')"
  out="$(apache_get https "${LMS_HOST}" '/a%2Fb?c=1' -H 'X-Real-IP: 203.0.113.9' -H 'X-Forwarded-For: 203.0.113.9' -H 'X-Forwarded-Proto: http')"
  expect "pins Host" "Host=['${LMS_HOST}']" "${out}"
  expect "overwrites X-Real-IP" "X-Real-IP=['127.0.0.1']" "${out}"
  expect "overwrites X-Forwarded-For" "X-Forwarded-For=['127.0.0.1']" "${out}"
  expect "sets X-Forwarded-Proto" "X-Forwarded-Proto=['https']" "${out}"
  expect "keeps the request path as sent" "path=/a%2Fb?c=1" "${out}"
  expect "hides dotfiles" "404" "$(apache_get https "${LMS_HOST}" /.env -o /dev/null -w '%{http_code}')"
  for scheme in http https; do
    expect "leaves the other ${scheme} site alone" "other-site" "$(apache_get "${scheme}" other.example /)"
    expect "is not the default ${scheme} site" "other-site" "$(apache_get "${scheme}" unknown.example /)"
  done

  # Token URLs on both ports, as Referer, and with the application down.
  for scheme in http https; do
    for path in /verify /api/v1/certificates/verify; do
      apache_get "${scheme}" "${LMS_HOST}" "${path}/${marker}" -o /dev/null
      # The application hangs up: mod_proxy names the URL in its error.
      apache_get "${scheme}" "${LMS_HOST}" "${path}/${marker}-drop" -o /dev/null
    done
  done
  apache_get https "${LMS_HOST}" /log-probe -o /dev/null -H "Referer: https://${LMS_HOST}/verify/${marker}"
  kill "${BACKEND_PID}" 2>/dev/null || true
  wait "${BACKEND_PID}" 2>/dev/null || true
  BACKEND_PID=""
  for path in /verify /api/v1/certificates/verify; do
    expect "answers 503 on ${path} with the application down" "503" \
      "$(apache_get https "${LMS_HOST}" "${path}/${marker}" -o /dev/null -w '%{http_code}')"
  done
  apache_get https "${LMS_HOST}" /error-probe -o /dev/null -H "Referer: https://${LMS_HOST}/verify/${marker}"
  apache_stop
  if grep -rh "${marker}" "${TMP}/apache/logs" >"${TMP}/leaks.log"; then
    echo "FAIL - apache writes verification tokens to its logs:" >&2
    head -n 3 "${TMP}/leaks.log" >&2
    fail=1
  # Proves that logging itself works, so an empty result means something.
  elif ! grep -q log-probe "${TMP}/apache/logs/inpartner-lms-access_log" ||
    ! grep -q proxy "${TMP}/apache/logs/inpartner-lms-error_log"; then
    echo "FAIL - apache token log check did not exercise the site" >&2
    fail=1
  else
    echo "ok - no verification token in apache logs"
  fi
}

if command -v apache2 >/dev/null 2>&1 && command -v openssl >/dev/null 2>&1 &&
  command -v curl >/dev/null 2>&1 && command -v python3 >/dev/null 2>&1; then
  if [[ ! -s "${TMP}/certs/fullchain.pem" ]]; then
    mkdir -p "${TMP}/certs"
    openssl req -x509 -newkey rsa:2048 -nodes -days 1 \
      -keyout "${TMP}/certs/privkey.pem" -out "${TMP}/certs/fullchain.pem" \
      -subj "/CN=${LMS_HOST}" >/dev/null 2>&1
  fi
  check_apache
else
  echo "SKIP - apache2/openssl/curl/python3 not installed; Apache config not validated" >&2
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
