#!/bin/sh
# Runs in a busybox container (so nothing is needed on the host). Reduces the raw samples of one run to
# summary.md: the k6 per-step table and verification, the service series per step (from metrics.txt)
# and the container CPU and memory per step (from docker-stats.csv).
# usage: sh summarize.sh /results/<run id>
set -eu
dir=$1
out="$dir/summary.md"
{
  echo "# Run $(basename "$dir")"
  echo
  if [ -f "$dir/config.txt" ]; then
    echo '## Configuration'; echo; echo '```'; cat "$dir/config.txt"; echo '```'; echo
  fi
  echo '## k6'
  echo
  cat "$dir/k6-report.md" 2>/dev/null || echo 'missing: k6 wrote no report (it crashed or did not start)'
  echo
  echo '## Stored-count check in SQL'
  echo
  echo '```'
  cat "$dir/verify-sql.txt" 2>/dev/null || echo 'missing'
  echo '```'
  echo
  echo '## Service and containers per step'
  echo
  echo 'Window of a step: its hold phase (outage: the phase), seconds from the first ingested event. Service values come from `metrics.txt` (scrape every 2 s), container values from `docker-stats.csv`.'
  echo 'CPU is in percent of one core (200 = two cores, the limit of app and postgres). queue = requests in the ingest queue (max/avg of the samples, capacity in brackets).'
  echo
  awk '
  function unit(s,   v, u) {
    v = s + 0; u = s; gsub(/[0-9.]/, "", u)
    if (u == "GiB") return v * 1024
    if (u == "KiB" || u == "kB") return v / 1024
    if (u == "B") return v / 1048576
    return v
  }
  FILENAME ~ /steps.tsv$/ { ns++; split($0, a, "\t"); lab[ns] = a[1]; mode[ns] = a[2]; fr[ns] = a[3]; to[ns] = a[4]; next }
  FILENAME ~ /metrics.txt$/ {
    if ($1 != lastts) { n++; T[n] = $1; lastts = $1 }
    s = $2; v = $3 + 0
    if (s == "metering_events_received_total") ev[n] = v
    else if (s == "metering_ingest_queue_depth") qd[n] = v
    else if (s == "metering_ingest_queue_capacity") qc[n] = v
    else if (s == "metering_ingest_batch_events_sum") bes[n] = v
    else if (s == "metering_ingest_batch_events_count") bec[n] = v
    else if (s == "metering_ingest_flush_duration_seconds_sum") fds[n] = v
    else if (s == "metering_ingest_flush_duration_seconds_count") fdc[n] = v
    else if (s == "metering_ingest_batches_total{result=\"failed\"}") bf[n] = v
    else if (s == "metering_requests_rejected_total{code=\"overloaded\"}") r1[n] = v
    else if (s == "metering_requests_rejected_total{code=\"commit_timeout\"}") r2[n] = v
    else if (s == "metering_requests_rejected_total{code=\"store_unavailable\"}") r3[n] = v
    else if (s == "process_cpu_seconds_total") cpu[n] = v
    else if (s == "process_resident_memory_bytes") rss[n] = v
    else if (s == "go_goroutines") gr[n] = v
    else if (index(s, "metering_http_requests_total{") == 1 && index(s, "route=\"/v1/events\"") > 0) hr[n] += v
    next
  }
  FILENAME ~ /docker-stats.csv$/ {
    split($0, a, ","); t = a[1]; nm = a[2]
    k = (nm ~ /postgres/) ? "postgres" : (nm ~ /k6/) ? "k6" : (nm ~ /app/) ? "app" : ""
    if (k == "") next
    c = a[3]; sub(/%/, "", c); c += 0
    split(a[4], mm, " "); m = unit(mm[1])
    ds++; DT[ds] = t; DK[ds] = k; DC[ds] = c; DM[ds] = m
    next
  }
  END {
    t0 = T[1]
    for (i = 2; i <= n; i++) if (ev[i] > ev[1]) { t0 = T[i - 1]; break }
    printf "| step | window s | requests/s (server) | events/s | queue max/avg (cap) | events per batch | flush avg ms | failed batches | overloaded | commit_timeout | store_unavailable | app CPU %% (process, avg) | goroutines max | app RSS MiB max |\n"
    printf "|---|---|---|---|---|---|---|---|---|---|---|---|---|---|\n"
    for (s = 1; s <= ns; s++) {
      a = (mode[s] == "rel") ? t0 + fr[s] : fr[s]; b = (mode[s] == "rel") ? t0 + to[s] : to[s]
      if (b > T[n]) b = T[n]
      f = 0; l = 0; qm = 0; qs = 0; qn = 0; gm = 0; rm = 0
      for (i = 1; i <= n; i++) if (T[i] >= a && T[i] <= b) {
        if (!f) f = i
        l = i; if (qd[i] > qm) qm = qd[i]; qs += qd[i]; qn++
        if (gr[i] > gm) gm = gr[i]
        if (rss[i] / 1048576 > rm) rm = rss[i] / 1048576
      }
      if (!f || l == f) { printf "| %s | %d-%d | no samples |\n", lab[s], a - t0, b - t0; continue }
      dt = T[l] - T[f]
      bb = bec[l] - bec[f]; fb = fdc[l] - fdc[f]
      printf "| %s | %d-%d | %.0f | %.0f | %d/%.1f (%d) | %s | %s | %d | %d | %d | %d | %.0f | %d | %.0f |\n", lab[s], a - t0, b - t0,
        (hr[l] - hr[f]) / dt, (ev[l] - ev[f]) / dt, qm, qs / qn, qc[l],
        (bb > 0 ? sprintf("%.0f", (bes[l] - bes[f]) / bb) : "-"), (fb > 0 ? sprintf("%.1f", 1000 * (fds[l] - fds[f]) / fb) : "-"),
        bf[l] - bf[f], r1[l] - r1[f], r2[l] - r2[f], r3[l] - r3[f], 100 * (cpu[l] - cpu[f]) / dt, gm, rm
    }
    print ""
    printf "| step | app CPU avg/max | postgres CPU avg/max | k6 CPU avg/max | app MiB max | postgres MiB max | k6 MiB max |\n|---|---|---|---|---|---|---|\n"
    for (s = 1; s <= ns; s++) {
      a = (mode[s] == "rel") ? t0 + fr[s] : fr[s]; b = (mode[s] == "rel") ? t0 + to[s] : to[s]
      delete sum; delete cn; delete mx; delete mem
      for (i = 1; i <= ds; i++) if (DT[i] >= a && DT[i] <= b) {
        k = DK[i]; sum[k] += DC[i]; cn[k]++
        if (DC[i] > mx[k]) mx[k] = DC[i]
        if (DM[i] > mem[k]) mem[k] = DM[i]
      }
      printf "| %s", lab[s]
      split("app postgres k6", ks, " ")
      for (j = 1; j <= 3; j++) { k = ks[j]; if (cn[k]) printf " | %.0f/%.0f", sum[k] / cn[k], mx[k]; else printf " | -" }
      for (j = 1; j <= 3; j++) { k = ks[j]; if (cn[k]) printf " | %.0f", mem[k]; else printf " | -" }
      print " |"
    }
  }' "$dir/steps.tsv" "$dir/metrics.txt" "$dir/docker-stats.csv"
} > "$out"
cat "$out"
