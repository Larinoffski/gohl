#!/bin/sh
# End-to-end check (ADR 0050). Called by `make e2e`; needs only sh and the docker CLI.
#
# Builds the prod image, starts the stack from deploy/compose.include.yaml with it (its own Postgres,
# migrations; the fragment itself never builds, ADR 0051), sends one
# event from each client of examples/clients/ in its official image, and asserts that GET /v1/usage returns
# their sum. On exit, success or not, the stack and its data volume are removed.
set -u
cd "$(dirname "$0")/.."

PROJECT=metering-e2e
NETWORK=${PROJECT}_default
RUBY_IMAGE=ruby:4.0.10-alpine3.24
PHP_IMAGE=php:8.6.0-alpine3.24
PYTHON_IMAGE=python:3.15.2-alpine3.24

# Fake values for this run only; the stack is private to the project network and removed afterwards.
export METERING_IMAGE=metering-app:e2e
export METERING_POSTGRES_PASSWORD=e2e-password-not-a-secret
export METERING_API_TOKENS=e2e-token-not-a-secret-00000000000001
COMPOSE="docker compose -p $PROJECT -f deploy/compose.include.yaml"
TENANT=e2e
METER=e2e_requests

teardown() { $COMPOSE down --volumes --remove-orphans >/dev/null 2>&1; return 0; }
trap teardown EXIT
trap 'exit 130' INT TERM
fail() { echo "e2e: $*" >&2; exit 1; }

teardown
echo "e2e: building the prod image and starting the stack"
# -q prints only the image id on success and the whole build log on failure; the id is dropped, errors stay.
docker build -q --target prod -t "$METERING_IMAGE" . >/dev/null || fail "the prod image did not build"
$COMPOSE up -d --wait metering-app >/dev/null || { $COMPOSE logs --no-color >&2; fail "the stack did not become healthy"; }

# run_client <image> <command...>: one event of quantity <N> in a throwaway container on the stack's network.
run_client() {
  image=$1; shift
  docker run --rm --network "$NETWORK" -v "$PWD/examples/clients:/clients:ro" \
    -e METERING_URL=http://metering-app:8080 -e METERING_TOKEN="$METERING_API_TOKENS" \
    "$image" "$@" || fail "client failed: $*"
}
run_client "$RUBY_IMAGE" ruby /clients/client.rb "$TENANT" "$METER" 1
run_client "$PHP_IMAGE" php /clients/client.php "$TENANT" "$METER" 2
run_client "$PYTHON_IMAGE" python /clients/client.py "$TENANT" "$METER" 4

# Usage over a wide hourly range (the events are within the current hour; the range covers a boundary).
echo "e2e: reading usage"
docker run --rm --network "$NETWORK" -e METERING_TOKEN="$METERING_API_TOKENS" -e TENANT="$TENANT" -e METER="$METER" \
  "$PYTHON_IMAGE" python -c '
import json, os, urllib.parse, urllib.request
from datetime import datetime, timedelta, timezone
hour = datetime.now(timezone.utc).replace(minute=0, second=0, microsecond=0)
fmt = lambda t: t.strftime("%Y-%m-%dT%H:%M:%SZ")
query = urllib.parse.urlencode({"tenant_id": os.environ["TENANT"], "meter": os.environ["METER"],
    "from": fmt(hour - timedelta(hours=1)), "to": fmt(hour + timedelta(hours=2)), "granularity": "hour"})
req = urllib.request.Request("http://metering-app:8080/v1/usage?" + query,
    headers={"Authorization": "Bearer " + os.environ["METERING_TOKEN"]})
buckets = json.load(urllib.request.urlopen(req, timeout=5))["buckets"]
quantity, events = sum(int(b["quantity"]) for b in buckets), sum(b["events"] for b in buckets)
print("usage: quantity=%d events=%d" % (quantity, events))
raise SystemExit(0 if (quantity, events) == (7, 3) else "expected quantity=7 events=3")
' || fail "usage does not match the events sent"
echo "e2e: PASS"
