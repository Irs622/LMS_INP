#!/usr/bin/env bash
set -euo pipefail

# Uji beban kuis serentak lewat jalur yang sama seperti produksi: HTTPS ->
# Nginx dengan deploy/nginx/inpartner-lms.conf -> aplikasi mode production ->
# PostgreSQL, termasuk pembuatan dan unduhan sertifikat PDF.
#
# Di komputer kerja (butuh Go, Docker, openssl): semua dijalankan di container
# sementara yang dibatasi seperti VPS target (2 CPU, RAM total di bawah 4 GB).
#
#   scripts/loadtest-quiz.sh                      # 100 peserta, 10 soal
#   scripts/loadtest-quiz.sh -users 200 -pass 1   # opsi lain: lihat -help
#   LOADTEST_CPUS=1 scripts/loadtest-quiz.sh      # simulasi server lebih lemah
#
# Di VPS (tanpa Docker dan Go): sediakan database kosong berakhiran _test dan
# binary Linux server, migrate, serta loadtest-quiz, lalu jalankan sebagai user
# biasa. Nginx kedua dijalankan sementara pada port sendiri.
#
#   LOADTEST_BIN_DIR=/path/bin TEST_DATABASE_URL=postgres://.../loadtest_test \
#     scripts/loadtest-quiz.sh -users 100
#
# Aplikasi yang sedang berjalan dan databasenya tidak disentuh, tetapi di VPS
# CPU dan RAM terpakai bersama: jalankan di luar jam kelas. Samakan DB_MAX_CONNS
# (default 10) dengan server sebenarnya.

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
HOST="lms.inpartner.co.id"
APP_PORT="${LOADTEST_APP_PORT:-18080}"
TLS_PORT="${LOADTEST_TLS_PORT:-18443}"
HTTP_PORT="${LOADTEST_HTTP_PORT:-18081}"
TMP="$(mktemp -d)"
NAME="inpartner-loadtest-$$"
SERVER_PID=""
CONTAINERS=()

cleanup() {
  if [[ -s "${TMP}/nginx.pid" ]]; then
    kill "$(cat "${TMP}/nginx.pid")" 2>/dev/null || true
  fi
  if [[ -n "${SERVER_PID}" ]]; then
    kill "${SERVER_PID}" 2>/dev/null || true
    wait "${SERVER_PID}" 2>/dev/null || true
  fi
  if [[ "${#CONTAINERS[@]}" -gt 0 ]]; then
    docker rm -f "${CONTAINERS[@]}" >/dev/null 2>&1 || true
  fi
  rm -rf "${TMP}"
}
trap cleanup EXIT

fail() {
  echo "GAGAL: $*" >&2
  exit 2
}

# wait_for <what> <command...>: up to 30 seconds.
wait_for() {
  local what="$1"
  shift
  for _ in $(seq 1 60); do
    if "$@" >/dev/null 2>&1; then
      return 0
    fi
    sleep 0.5
  done
  if [[ -s "${TMP}/server.log" ]]; then
    tail -n 5 "${TMP}/server.log" >&2
  fi
  fail "${what} tidak siap"
}

for arg in "$@"; do
  case "${arg}" in
    -url|--url|-url=*|--url=*|-connect*|--connect*|-ca|--ca|-ca=*|--ca=*)
      fail "${arg%%=*} diatur oleh skrip ini" ;;
  esac
done
command -v openssl >/dev/null 2>&1 || fail "openssl tidak ada"

BIN="${LOADTEST_BIN_DIR:-}"
if [[ -z "${BIN}" ]]; then
  command -v go >/dev/null 2>&1 || fail "Go tidak ada; sediakan binary lewat LOADTEST_BIN_DIR"
  BIN="${TMP}/bin"
  mkdir -p "${BIN}"
  (cd "${ROOT}" && go build -o "${BIN}/" ./cmd/server ./cmd/migrate ./cmd/loadtest-quiz)
else
  BIN="$(cd "${BIN}" && pwd)" || fail "LOADTEST_BIN_DIR tidak ditemukan"
fi
for name in server migrate loadtest-quiz; do
  [[ -x "${BIN}/${name}" ]] || fail "binary ${BIN}/${name} tidak ada"
done
for arg in "$@"; do
  case "${arg}" in
    -h|-help|--help) "${BIN}/loadtest-quiz" -help; exit 0 ;;
  esac
done

mkdir -p "${TMP}/certs" "${TMP}/www" "${TMP}/logs" "${TMP}/tmp" "${TMP}/storage"
openssl req -x509 -newkey rsa:2048 -nodes -days 1 \
  -keyout "${TMP}/certs/privkey.pem" -out "${TMP}/certs/fullchain.pem" \
  -subj "/CN=${HOST}" -addext "subjectAltName=DNS:${HOST}" >/dev/null 2>&1 || fail "sertifikat uji tidak bisa dibuat"
cp "${TMP}/certs/fullchain.pem" "${TMP}/certs/chain.pem"

APP_ENV_VARS=(
  APP_ENV=production "APP_BASE_URL=https://${HOST}" TRUSTED_PROXIES=127.0.0.1
  SESSION_COOKIE_NAME=inpartner_session LOG_LEVEL=info "DB_MAX_CONNS=${DB_MAX_CONNS:-10}"
)

if [[ -n "${TEST_DATABASE_URL:-}" ]]; then
  # ---------- langsung di mesin ini (VPS) ----------
  MODE=native
  # Checked before anything is written: only databases named *_test are allowed.
  "${BIN}/loadtest-quiz" -check
  NGINX="$(command -v nginx || true)"
  [[ -n "${NGINX}" ]] || NGINX=/usr/sbin/nginx
  [[ -x "${NGINX}" ]] || fail "nginx tidak ada"
  if curl -s -o /dev/null --max-time 2 "http://127.0.0.1:${APP_PORT}/"; then
    fail "port ${APP_PORT} sudah dipakai program lain; atur LOADTEST_APP_PORT"
  fi

  # From an empty directory, so no .env is ever read.
  cd "${TMP}"
  APP_ENV_VARS+=("APP_ADDR=127.0.0.1:${APP_PORT}" "DATABASE_URL=${TEST_DATABASE_URL}" "STORAGE_DIR=${TMP}/storage")
  env "${APP_ENV_VARS[@]}" "${BIN}/migrate" up >"${TMP}/migrate.log" 2>&1 \
    || { tail -n 5 "${TMP}/migrate.log" >&2; fail "migrasi database uji gagal"; }
  env "${APP_ENV_VARS[@]}" "${BIN}/server" >"${TMP}/server.log" 2>&1 &
  SERVER_PID=$!
  wait_for "server uji" curl -sf --max-time 2 "http://127.0.0.1:${APP_PORT}/healthz"
  kill -0 "${SERVER_PID}" 2>/dev/null || { tail -n 5 "${TMP}/server.log" >&2; fail "server uji berhenti"; }

  sed -e "s|/etc/letsencrypt/live/${HOST}|${TMP}/certs|g" -e "s|/var/www/certbot|${TMP}/www|g" \
      -e "s|server 127.0.0.1:8080;|server 127.0.0.1:${APP_PORT};|" \
      -e "s|listen 80;|listen 127.0.0.1:${HTTP_PORT};|" -e "s|listen 443 |listen 127.0.0.1:${TLS_PORT} |" \
      -e '/listen \[::\]:/d' "${ROOT}/deploy/nginx/inpartner-lms.conf" >"${TMP}/site.conf"
  cat >"${TMP}/nginx.conf" <<CONF
worker_processes auto;
pid ${TMP}/nginx.pid;
error_log ${TMP}/logs/error.log;
events { worker_connections 768; }
http {
    include /etc/nginx/mime.types;
    access_log ${TMP}/logs/access.log;
    client_body_temp_path ${TMP}/tmp/body;
    proxy_temp_path ${TMP}/tmp/proxy;
    fastcgi_temp_path ${TMP}/tmp/fastcgi;
    uwsgi_temp_path ${TMP}/tmp/uwsgi;
    scgi_temp_path ${TMP}/tmp/scgi;
    include ${TMP}/site.conf;
}
CONF
  "${NGINX}" -c "${TMP}/nginx.conf" -p "${TMP}" 2>"${TMP}/nginx-start.log" \
    || { cat "${TMP}/nginx-start.log" >&2; fail "nginx uji tidak bisa dijalankan"; }
  CONNECT="127.0.0.1:${TLS_PORT}"
  echo "Lingkungan: mesin ini, $(getconf _NPROCESSORS_ONLN) CPU"
else
  # ---------- container yang dibatasi seperti VPS ----------
  MODE=docker
  command -v docker >/dev/null 2>&1 || fail "Docker tidak ada; atur TEST_DATABASE_URL ke database berakhiran _test"
  CPUS="${LOADTEST_CPUS:-2}"
  [[ "${CPUS}" =~ ^[1-9][0-9]*$ && "${CPUS}" -le "$(docker info -f '{{.NCPU}}')" ]] || fail "LOADTEST_CPUS harus 1 sampai jumlah CPU Docker"
  if [[ "${CPUS}" == "1" ]]; then CPUSET=0; else CPUSET="0-$((CPUS - 1))"; fi
  mkdir -p "${TMP}/linux"
  (cd "${ROOT}" && CGO_ENABLED=0 GOOS=linux GOARCH="$(docker version -f '{{.Server.Arch}}')" \
    go build -o "${TMP}/linux/" ./cmd/server ./cmd/migrate)

  # One network namespace, so the app and PostgreSQL are on 127.0.0.1 exactly
  # as on the VPS and the site configuration is used unchanged.
  CONTAINERS+=("${NAME}-pg")
  docker run -d --name "${NAME}-pg" --cpuset-cpus "${CPUSET}" --memory 2g \
    -e POSTGRES_HOST_AUTH_METHOD=trust -e POSTGRES_DB=loadtest_test \
    -p 127.0.0.1::5432 -p 127.0.0.1::443 postgres:16-alpine >/dev/null
  # -h: the image's first start listens on the socket only.
  wait_for "PostgreSQL uji" docker exec "${NAME}-pg" pg_isready -q -h 127.0.0.1 -U postgres -d loadtest_test
  TEST_DATABASE_URL="postgres://postgres@$(docker port "${NAME}-pg" 5432/tcp | head -n 1)/loadtest_test?sslmode=disable"
  export TEST_DATABASE_URL

  APP_ENV_VARS+=("APP_ADDR=127.0.0.1:8080" STORAGE_DIR=/tmp/storage
    "DATABASE_URL=postgres://postgres@127.0.0.1:5432/loadtest_test?sslmode=disable")
  env_args=()
  for pair in "${APP_ENV_VARS[@]}"; do
    env_args+=(-e "${pair}")
  done
  CONTAINERS+=("${NAME}-app")
  docker run -d --name "${NAME}-app" --network "container:${NAME}-pg" --cpuset-cpus "${CPUSET}" --memory 1g \
    --user 1000:1000 -w /tmp -v "${TMP}/linux:/app:ro" "${env_args[@]}" --entrypoint sh postgres:16-alpine \
    -c 'mkdir -p /tmp/storage && /app/migrate up >/tmp/migrate.log 2>&1 || { cat /tmp/migrate.log; exit 1; }; exec /app/server' >/dev/null
  wait_for "server uji (docker logs ${NAME}-app)" docker exec "${NAME}-app" wget -q -O /dev/null http://127.0.0.1:8080/healthz
  CONTAINERS+=("${NAME}-nginx")
  docker run -d --name "${NAME}-nginx" --network "container:${NAME}-pg" --cpuset-cpus "${CPUSET}" --memory 256m \
    -v "${ROOT}/deploy/nginx/inpartner-lms.conf:/etc/nginx/conf.d/default.conf:ro" \
    -v "${TMP}/certs:/etc/letsencrypt/live/${HOST}:ro" nginx:alpine >/dev/null
  CONNECT="$(docker port "${NAME}-pg" 443/tcp | head -n 1)"
  echo "Lingkungan: container ${CPUS} CPU, RAM maksimal 3,25 GB"
fi
wait_for "HTTPS uji" curl -sf --max-time 2 --cacert "${TMP}/certs/fullchain.pem" \
  --connect-to "${HOST}:443:${CONNECT}" "https://${HOST}/login"

if [[ "${MODE}" == "native" ]]; then
  (
    while rss="$(ps -o rss= -p "${SERVER_PID}")"; do
      echo "${rss}" >>"${TMP}/rss"
      sleep 1
    done
  ) &
fi

result=0
"${BIN}/loadtest-quiz" -url "https://${HOST}" -connect "${CONNECT}" -ca "${TMP}/certs/fullchain.pem" "$@" || result=$?

echo
if [[ "${MODE}" == "native" ]]; then
  peak="$(sort -n "${TMP}/rss" 2>/dev/null | tail -n 1)"
  echo "Aplikasi    : waktu CPU $(ps -o time= -p "${SERVER_PID}" | tr -d ' '), RAM tertinggi $(( ${peak:-0} / 1024 )) MB"
else
  docker logs "${NAME}-app" >"${TMP}/server.log" 2>&1
  docker logs "${NAME}-nginx" >/dev/null 2>"${TMP}/logs/error.log"
  for part in app:Aplikasi pg:PostgreSQL nginx:Nginx; do
    used="$(docker exec "${NAME}-${part%%:*}" cat /sys/fs/cgroup/cpu.stat /sys/fs/cgroup/memory.peak 2>/dev/null || true)"
    printf '%-12s: waktu CPU %s dtk, RAM tertinggi %s MB\n' "${part#*:}" \
      "$(awk '/^usage_usec/ {printf "%.1f", $2/1000000}' <<<"${used}")" \
      "$(awk 'NF==1 {printf "%d", $1/1048576}' <<<"${used}")"
  done
fi
limited="$(grep -c 'limiting requests' "${TMP}/logs/error.log" || true)"
echo "Nginx       : ${limited} permintaan ditolak batas per IP"
errors="$(grep -cE 'level=ERROR|"level":"ERROR"' "${TMP}/server.log" || true)"
if [[ "${errors}" != "0" ]]; then
  echo "Log aplikasi memuat ${errors} ERROR, contoh:" >&2
  grep -E 'level=ERROR|"level":"ERROR"' "${TMP}/server.log" | head -n 3 | cut -c1-300 >&2
  if [[ "${result}" == "0" ]]; then
    result=1
  fi
fi
exit "${result}"
