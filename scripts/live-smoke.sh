#!/usr/bin/env bash
# Read-only production smoke check after a rollout. Changes nothing: it
# reads rollout status, probes /healthz and /readyz through a port-forward,
# and reads the latest sync job's log line. Not part of `make verify`.
#   EXPECT_IMAGE=<repo>@sha256:... scripts/live-smoke.sh
set -euo pipefail
NS=commerce-intel; PORT=${PORT:-18081}; fail=0
kubectl -n "$NS" rollout status deploy/shop-product-portfolio --timeout=120s
img=$(kubectl -n "$NS" get deploy shop-product-portfolio -o jsonpath='{.spec.template.spec.containers[0].image}')
echo "image: $img"
if [[ -n "${EXPECT_IMAGE:-}" && "$img" != "$EXPECT_IMAGE" ]]; then echo "FAIL image is not $EXPECT_IMAGE"; fail=1; fi
kubectl -n "$NS" port-forward svc/shop-product-portfolio "$PORT:80" >/dev/null 2>&1 & pf=$!
trap 'kill $pf 2>/dev/null || true' EXIT
for _ in $(seq 1 20); do curl -sf "http://localhost:$PORT/healthz" >/dev/null && break; sleep 1; done
for p in /healthz /readyz; do
  code=$(curl -s -o /dev/null -w '%{http_code}' "http://localhost:$PORT$p")
  [[ "$code" == 200 ]] && echo "ok   $p" || { echo "FAIL $p -> $code"; fail=1; }
done
# Operator pages answer only to an allowed Host: localhost in single-operator
# and operators mode, the public hostname (ALLOWED_HOSTS) in OIDC mode.
host=$(kubectl -n "$NS" get deploy shop-product-portfolio -o jsonpath='{.spec.template.spec.containers[0].env[?(@.name=="ALLOWED_HOSTS")].value}')
host=${SMOKE_HOST:-${host%%,*}}
host=${host:-localhost}
code=$(curl -s -o /dev/null -w '%{http_code} %{redirect_url}' -H "Host: $host" "http://localhost:$PORT/catalog")
case "$code" in
  200*) echo "ok   /catalog (single-operator mode, Host $host)";;
  "303 "*/auth/login*) echo "ok   /catalog redirects to OIDC sign-in (Host $host)";;
  "303 "*/login*) echo "ok   /catalog redirects to sign-in (operators mode, Host $host)";;
  *)   echo "FAIL /catalog (Host $host) -> $code"; fail=1;;
esac
code=$(curl -s -o /dev/null -w '%{http_code}' -H 'Host: rebind.example' "http://localhost:$PORT/catalog")
[[ "$code" == 421 ]] && echo "ok   foreign Host refused" || { echo "FAIL foreign Host -> $code (want 421)"; fail=1; }
job=$(kubectl -n "$NS" get jobs -l app.kubernetes.io/component=sync --sort-by=.metadata.creationTimestamp -o name | tail -1)
if [[ -n "$job" ]]; then
  kubectl -n "$NS" logs "$job" --tail=5 | grep -q '"sync succeeded"' && echo "ok   last sync ($job) succeeded" || { echo "FAIL last sync ($job) did not succeed"; fail=1; }
else
  echo "WARN no sync job has run yet"
fi
exit $fail
