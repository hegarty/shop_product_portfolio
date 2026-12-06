#!/usr/bin/env bash
# Container release check (needs Docker; not part of `make verify`).
# Builds the image and exercises it the way the cluster runs it:
#   1. /app/migrate as the init step against a fresh Postgres 16
#   2. /app/portfolio: /healthz and /readyz pass, sign-in works
#   3. rollback path: migrate down one step -> /readyz fails (schema behind
#      binary) -> migrate up -> /readyz passes again
# Uses throwaway credentials and a private Docker network; removes everything.
set -euo pipefail
cd "$(dirname "$0")/.."

IMG=shop-product-portfolio:smoke
NET=pp-smoke-$$
PG=pp-smoke-pg-$$
APP=pp-smoke-app-$$
PORT=${PORT:-18080}
cleanup() { docker rm -f "$APP" "$PG" >/dev/null 2>&1 || true; docker network rm "$NET" >/dev/null 2>&1 || true; }
trap cleanup EXIT

docker build -q --build-arg VERSION="$(git rev-parse --short=12 HEAD)" -t "$IMG" . >/dev/null
docker network create "$NET" >/dev/null
docker run -d --name "$PG" --network "$NET" -e POSTGRES_PASSWORD=smoke -e POSTGRES_DB=commerce_intel postgres:16 >/dev/null
for _ in $(seq 1 60); do docker exec "$PG" pg_isready -U postgres >/dev/null 2>&1 && break; sleep 1; done

HASH=$(go run ./cmd/hashpw <<<'smoke-test-password' 2>/dev/null)
KEY=$(head -c 32 /dev/urandom | base64)
OPS="{\"session_key\":\"$KEY\",\"operators\":[{\"id\":\"smoke\",\"name\":\"Smoke\",\"password_hash\":\"$HASH\",\"roles\":[\"viewer\"]}]}"
ENV=(-e TENANT_ID=smoke -e DATABASE_HOST="$PG" -e DATABASE_NAME=commerce_intel -e DATABASE_USER=postgres
     -e DATABASE_PASSWORD=smoke -e DATABASE_SSLMODE=disable)

migrate() { docker run --rm --network "$NET" "${ENV[@]}" --entrypoint /app/migrate "$IMG" "$@"; }
probe() { curl -s -o /dev/null -w '%{http_code}' "http://localhost:$PORT$1"; }

echo "== init container: migrate up"; migrate --direction up
docker run -d --name "$APP" --network "$NET" -p "$PORT:8080" "${ENV[@]}" -e OPERATORS_JSON="$OPS" -e SESSION_COOKIE_INSECURE=1 "$IMG" >/dev/null
for _ in $(seq 1 30); do [[ "$(probe /healthz)" == 200 ]] && break; sleep 1; done
fail=0
check() { local got; got=$(probe "$1"); if [[ "$got" == "$2" ]]; then echo "ok   $1 -> $got"; else echo "FAIL $1 -> $got (want $2)"; fail=1; fi; }
check /healthz 200
check /readyz 200
check /catalog 303
code=$(curl -s -o /dev/null -w '%{http_code}' -d operator=smoke -d password=smoke-test-password "http://localhost:$PORT/login")
[[ "$code" == 303 ]] && echo "ok   POST /login -> 303" || { echo "FAIL POST /login -> $code"; fail=1; }

echo "== rollback path: migrate down 1"; migrate --direction down --steps 1
check /readyz 503
echo "== migrate up again"; migrate --direction up
check /readyz 200
docker logs "$APP" 2>&1 | head -3
exit $fail
