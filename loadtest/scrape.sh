#!/bin/sh
# Runs in the scraper container (busybox) while a scenario is running. Every SCRAPE_INTERVAL seconds it
# fetches the internal /metrics of app and appends the series that matter to /results/$RUN_ID/metrics.txt,
# one "<epoch> <series> <value>" line each. The bulky per-route HTTP duration buckets are dropped.
set -u
: "${RUN_ID:?}" "${SCRAPE_URL:?}"
out="/results/$RUN_ID/metrics.txt"
mkdir -p "/results/$RUN_ID"
while :; do
  ts=$(date +%s)
  wget -q -T 2 -O - "$SCRAPE_URL" 2>/dev/null \
    | grep -E '^(metering_|process_cpu_seconds_total|process_resident_memory_bytes|go_goroutines|go_memstats_heap_alloc_bytes)' \
    | grep -v '^metering_http_request_duration_seconds_bucket' \
    | sed "s/^/$ts /" >> "$out"
  sleep "$SCRAPE_INTERVAL"
done
