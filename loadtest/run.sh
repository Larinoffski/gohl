#!/bin/sh
# Orchestrates one or more load scenarios (ADR 0048). Called by `make load`, which sets COMPOSE (the compose
# command of ENV=load, project metering-load) and SCENARIO (single, batch, duplicates, outage or all).
# Everything happens in Docker; the host only needs sh and the docker CLI.
#
# Per scenario: fresh database volume -> prod image built -> postgres up -> migrations -> app up ->
# samplers (docker stats on the host, /metrics scraper in a container) -> k6 -> verification in SQL ->
# summary.md. Results: loadtest/results/<scenario>-<timestamp>/. On exit, success or not, everything is
# stopped and removed, the data volume included.
set -u
: "${COMPOSE:?run through make load}"
SCENARIO=${SCENARIO:-single}
cd "$(dirname "$0")/.."
VOLUME=metering-load_postgres-data
mkdir -p loadtest/results

case "$SCENARIO" in
  all) SCENARIOS="single batch duplicates outage" ;;
  single | batch | duplicates | outage) SCENARIOS=$SCENARIO ;;
  *) echo "unknown SCENARIO '$SCENARIO': single, batch, duplicates, outage or all" >&2; exit 2 ;;
esac

# One run at a time: every run uses the project metering-load and tears the whole project down when it
# starts and when it exits, so a second run would destroy the first one's database mid-flight (and then be
# destroyed by the first one's exit). Checked before the EXIT trap is set, so that refusing changes nothing.
if [ -n "$(docker ps -q --filter label=com.docker.compose.project=metering-load)" ]; then
  echo "load: another load run is in progress (containers of the project metering-load are running)." >&2
  echo "load: wait for it to finish. If it is a leftover of a crashed run, remove it: make down ENV=load" >&2
  exit 1
fi

STATS_PID=""
PAUSE_PID=""
stop_samplers() {
  [ -n "$STATS_PID" ] && kill "$STATS_PID" 2>/dev/null
  [ -n "$PAUSE_PID" ] && kill "$PAUSE_PID" 2>/dev/null
  STATS_PID=""
  PAUSE_PID=""
  docker rm -f metering-load-scraper metering-load-k6 >/dev/null 2>&1
  return 0
}
teardown_stack() {
  stop_samplers
  $COMPOSE unpause postgres >/dev/null 2>&1
  $COMPOSE --profile load down --remove-orphans >/dev/null 2>&1
  docker volume rm -f "$VOLUME" >/dev/null 2>&1
  return 0
}
trap 'teardown_stack' EXIT
trap 'exit 130' INT TERM

fail() { echo "load: $*" >&2; exit 1; }

start_stack() {
  teardown_stack
  echo "load: building the prod image and starting the stack"
  $COMPOSE build app >/dev/null || fail "build failed"
  $COMPOSE up -d --wait postgres >/dev/null || fail "postgres did not start"
  $COMPOSE run --rm app migrate >/dev/null || fail "migrations failed"
  $COMPOSE up -d --wait app >/dev/null || fail "app did not become healthy"
}

# docker stats every ~2 s for the containers of the project: epoch,name,cpu,mem,pids
sample_stats() {
  while :; do
    ids=$(docker ps -q --filter label=com.docker.compose.project=metering-load)
    if [ -n "$ids" ]; then
      ts=$(date +%s)
      docker stats --no-stream --format '{{.Name}},{{.CPUPerc}},{{.MemUsage}},{{.PIDs}}' $ids 2>/dev/null | sed "s/^/$ts,/" ||
        sleep 1
    else
      sleep 1
    fi
  done
}

run_scenario() {
  sc=$1
  # Local time, so the directory name matches the clock of whoever ran it and the file dates.
  stamp=$(date +%Y%m%d-%H%M%S)
  RUN_ID="$sc-$stamp"
  dir="loadtest/results/$RUN_ID"
  mkdir -p "$dir"
  start_stack

  {
    echo "date (UTC): $(date -u +%FT%TZ)"
    echo "docker: $(docker info --format 'CPUs={{.NCPU}} memory={{.MemTotal}}B server={{.ServerVersion}} os={{.OperatingSystem}} arch={{.Architecture}}')"
    echo "k6: $(grep -h 'image: grafana/k6' compose.load.yaml | sed 's/^ *image: //')"
    echo "postgres: $(grep -h 'image: postgres' compose.yaml | sed 's/^ *image: //')"
    echo "limits (compose config):"
    $COMPOSE --profile load config | grep -E '^  [a-z0-9]+:$|^    (cpus|mem_limit):' | sed 's/^/  /'
    echo "service settings:"
    grep -h -E '^APP_(INGEST|STORE|MAX|OCCURRED)' envs/load.env | sed 's/^/  /'
    echo "scenario parameters (LT_*):"
    env | grep '^LT_' | sed 's/^/  /'
  } > "$dir/config.txt"

  RUN_START_MS=$(($(date +%s) * 1000))
  PAUSE_AT=${LT_OUTAGE_PAUSE_AT:-40}
  PAUSE_FOR=${LT_OUTAGE_PAUSE_FOR:-30}
  EXTRA=""
  if [ "$sc" = outage ]; then
    EXTRA="-e LT_OUTAGE_PAUSE_START_MS=$((RUN_START_MS + PAUSE_AT * 1000)) -e LT_OUTAGE_PAUSE_END_MS=$((RUN_START_MS + (PAUSE_AT + PAUSE_FOR) * 1000))"
  fi

  $COMPOSE run -d --name metering-load-scraper -e RUN_ID="$RUN_ID" scraper >/dev/null || fail "scraper did not start"
  sample_stats > "$dir/docker-stats.csv" &
  STATS_PID=$!
  if [ "$sc" = outage ]; then
    (
      sleep "$PAUSE_AT"
      $COMPOSE pause postgres >/dev/null
      echo "$(date +%s) postgres paused" >> "$dir/events.log"
      sleep "$PAUSE_FOR"
      $COMPOSE unpause postgres >/dev/null
      echo "$(date +%s) postgres resumed" >> "$dir/events.log"
    ) &
    PAUSE_PID=$!
  fi

  LT_ARGS=$(env | sed -n 's/^\(LT_[A-Za-z0-9_]*\)=.*/-e \1/p')
  echo "load: running k6 scenario $sc ($RUN_ID)"
  # A failed threshold is a finding (saturation), not an error of the rig: the exit code is only recorded.
  # shellcheck disable=SC2086
  $COMPOSE run --rm --name metering-load-k6 -e RUN_ID="$RUN_ID" -e RUN_START_MS="$RUN_START_MS" $EXTRA $LT_ARGS \
    k6 run --quiet "/loadtest/$sc.js"
  k6_status=$?
  echo "k6 exit code: $k6_status (0 = all thresholds passed, 99 = a threshold failed)" >> "$dir/config.txt"
  sleep 3
  stop_samplers

  # Independent check in SQL: the rows of the run's tenants, and that the aggregate agrees with the events.
  psql_run() {
    $COMPOSE exec -T postgres sh -c "psql -U \"\$POSTGRES_USER\" -d \"\$POSTGRES_DB\" -Atc \"$1\""
  }
  like="'$RUN_ID-%'"
  stored=$(psql_run "select count(*) from events where tenant_id like $like")
  agg_events=$(psql_run "select coalesce(sum(events),0) from usage_hourly where tenant_id like $like")
  same_qty=$(psql_run "select (select coalesce(sum(quantity),0) from events where tenant_id like $like) = (select coalesce(sum(quantity),0) from usage_hourly where tenant_id like $like)")
  # `.` of a missing file exits a non-interactive shell, so the file is tested first. It is written by
  # k6's handleSummary; without it (k6 crashed or did not start) the verdict is FAIL with a reason.
  verdict=FAIL
  if [ -f "$dir/verify.env" ]; then
    # shellcheck disable=SC1091
    . "$dir/verify.env"
  else
    LT_ACKED=0 LT_UPPER=0
    verdict="FAIL (k6 wrote no verify.env)"
  fi
  if [ -f "$dir/verify.env" ] && [ "$stored" -ge "$LT_ACKED" ] && [ "$stored" -le "$LT_UPPER" ] && [ "$agg_events" = "$stored" ] && [ "$same_qty" = t ]; then
    if [ "$stored" = "$LT_ACKED" ]; then verdict="PASS (exact)"; else verdict="PASS (within ambiguity)"; fi
  fi
  {
    echo "verdict: $verdict"
    echo "events rows stored: $stored"
    echo "unique events acknowledged (lower bound): $LT_ACKED"
    echo "upper bound: $LT_UPPER"
    echo "usage_hourly events for the run tenants: $agg_events (must equal rows stored)"
    echo "usage_hourly quantity equals events quantity: $same_qty"
  } > "$dir/verify-sql.txt"

  docker run --rm --user "$(id -u):$(id -g)" -v "$PWD/loadtest:/loadtest:ro" -v "$PWD/loadtest/results:/results" \
    --entrypoint sh busybox:1.37@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec \
    /loadtest/summarize.sh "/results/$RUN_ID" > /dev/null
  echo "load: $RUN_ID: SQL check $verdict; full summary: $dir/summary.md"
  teardown_stack
}

for sc in $SCENARIOS; do
  run_scenario "$sc"
done
