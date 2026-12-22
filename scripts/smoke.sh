#!/bin/sh
set -eu
base=${BASE_URL:-http://127.0.0.1:8080}
curl -fsS "$base/healthz" | grep -q '"status":"ok"'
curl -fsS "$base/openapi.json" | grep -q '"openapi"'
curl -fsS "$base/docs" | grep -q SwaggerUIBundle
curl -fsS "$base/metrics" | grep '^go_goroutines ' >/dev/null
curl -fsS --retry 10 --retry-connrefused "$base/readyz" | grep -q '"status":"ready"'
echo "Foundation smoke checks passed"
