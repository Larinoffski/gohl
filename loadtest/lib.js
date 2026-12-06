// Shared helper of the k6 scenarios (ADR 0048). A scenario file calls define() and re-exports the result.
//
// Parameters (environment variables; defaults in brackets). make load passes every LT_* variable through.
//   LT_TENANTS [10]        number of tenants; tenant ids are <run id>-t<k>, unique per run
//   LT_METERS [5]          number of meters per tenant (meter_0 .. meter_N-1)
//   LT_SPREAD_HOURS [6]    occurred_at is spread uniformly over this many hours before the start of the run
//                          (the accepted window is 31 days back and 5 minutes forward)
//   LT_RATES [per scenario] requests per second of each step, comma separated, e.g. 200,500,1000
//   LT_RAMP [5]            seconds to ramp to a step's rate
//   LT_HOLD [20]           seconds a step holds its rate (the step is measured over this part)
//   LT_BATCH [per scenario] events per request (1, 100, 100)
//   LT_DUP_SHARE [0.2]     share of events in a duplicates request that repeat an earlier event_id
//   LT_DUP_LAG [2000]      a repeat refers to an event at least this many slots older
//   LT_VUS [200] / LT_MAX_VUS [3000]  pre-allocated and maximum virtual users of the open model
//   LT_P95_MS [200] / LT_P99_MS [500]  thresholds of the latency of 200 responses
//   LT_MAX_ERROR_RATE [0.001]          threshold of the share of non-200 answers
//   LT_SETTLE [3]          seconds to wait after the run before the stored-count check
//   LT_OUTAGE_RATE [200], LT_OUTAGE_DURATION [120]  outage scenario: steady requests/s and seconds
// Set by loadtest/run.sh: RUN_ID, RUN_START_MS, LT_BASE_URL, METERING_API_TOKENS (the first token is used),
// LT_OUTAGE_PAUSE_START_MS / LT_OUTAGE_PAUSE_END_MS (epoch ms of the pause of postgres).
//
// Data. Event n is a pure function of its slot number n: its tenant, meter, quantity, occurred_at and
// event_id never depend on which VU builds it. A duplicate is therefore the same event again.
// event_id is a UUID v7 (48-bit millisecond timestamp = occurred_at, version 7, then hash bits) whose last
// 48 bits are the slot number, so ids are unique and generation costs no random-number state.
import http from 'k6/http';
import exec from 'k6/execution';
import { sleep } from 'k6';
import { Counter, Rate } from 'k6/metrics';

const env = (k, d) => (__ENV[k] !== undefined && __ENV[k] !== '' ? __ENV[k] : d);
const num = (k, d) => Number(env(k, d));

const CODES = ['overloaded', 'commit_timeout', 'store_unavailable', 'shutting_down'];
const OUTCOMES = ['ok'].concat(CODES, ['other_error', 'transport']);
// Events of a request whose outcome leaves them possibly stored: the commit may land after the 503.
const AMBIGUOUS = ['commit_timeout', 'store_unavailable', 'other_error', 'transport'];

const outcomes = new Counter('outcomes'); // tags: step, oc
const eventsAccepted = new Counter('events_accepted'); // tag: step; the "accepted" of 200 responses
const eventsFresh = new Counter('events_fresh'); // tag: cls = acked | ambiguous | rejected
const unexpected = new Rate('unexpected'); // not a 200 and not a contract 503
const retryAfterMissing = new Counter('retry_after_missing');

function mix(x) {
  x = Math.imul(x ^ (x >>> 16), 0x85ebca6b);
  x = Math.imul(x ^ (x >>> 13), 0xc2b2ae35);
  return (x ^ (x >>> 16)) >>> 0;
}
function h(n, salt) {
  let x = mix(Math.imul(salt, 0x9e3779b1) ^ (n >>> 0));
  return mix(x ^ Math.floor(n / 4294967296));
}
const hex = (v, w) => v.toString(16).padStart(w, '0');
const pad2 = (i) => String(i).padStart(2, '0');

export function define(spec) {
  const startMs = num('RUN_START_MS', 0);
  if (!startMs) throw new Error('RUN_START_MS is required; run through make load');
  const runId = env('RUN_ID', 'lt');
  const tenants = num('LT_TENANTS', 10);
  const meters = num('LT_METERS', 5);
  const spreadMs = num('LT_SPREAD_HOURS', 6) * 3600000;
  const batch = num('LT_BATCH', spec.batch);
  const dupShare = spec.dup ? num('LT_DUP_SHARE', 0.2) : 0;
  const dupLag = num('LT_DUP_LAG', 2000);
  const p95 = num('LT_P95_MS', 200);
  const p99 = num('LT_P99_MS', 500);
  const maxErr = num('LT_MAX_ERROR_RATE', 0.001);
  const url = env('LT_BASE_URL', 'http://app:8080') + '/v1/events';
  const token = env('LT_TOKEN', env('METERING_API_TOKENS', '').split(',')[0]);
  const headers = { Authorization: 'Bearer ' + token, 'Content-Type': 'application/json' };
  const tenantIds = [];
  for (let k = 0; k < tenants; k++) tenantIds.push(runId + '-t' + k);

  // Steps: ramped-rate scenarios have one step per rate; outage has time phases.
  const outage = !!spec.outage;
  const ramp = num('LT_RAMP', 5);
  const hold = num('LT_HOLD', 20);
  const rates = env('LT_RATES', spec.rates.join(',')).split(',').map(Number);
  const pauseStart = num('LT_OUTAGE_PAUSE_START_MS', 0);
  const pauseEnd = num('LT_OUTAGE_PAUSE_END_MS', 0);
  const outageRate = num('LT_OUTAGE_RATE', 200);
  const outageDuration = num('LT_OUTAGE_DURATION', 120);
  const RECOVERY_S = 10;
  const labels = outage ? ['before', 'during', 'recovery', 'after'] : rates.map((_, i) => 's' + pad2(i));
  const tailLabels = outage ? [] : rates.map((_, i) => 'r' + pad2(i));

  function stepTag() {
    const now = Date.now();
    if (outage) {
      if (now < pauseStart) return 'before';
      if (now < pauseEnd) return 'during';
      if (now < pauseEnd + RECOVERY_S * 1000) return 'recovery';
      return 'after';
    }
    const e = (now - exec.scenario.startTime) / 1000;
    const cyc = ramp + hold;
    let i = Math.floor(e / cyc);
    if (i >= rates.length) return 's' + pad2(rates.length - 1);
    return (e - i * cyc < ramp ? 'r' : 's') + pad2(i);
  }

  function eventJson(n) {
    const ts = startMs - (h(n, 1) % spreadMs);
    const id =
      hex(Math.floor(ts / 65536), 8) + '-' + hex(ts % 65536, 4) +
      '-7' + hex(h(n, 4) & 0xfff, 3) +
      '-' + '89ab'[h(n, 5) & 3] + hex(h(n, 6) & 0xfff, 3) +
      '-' + hex(Math.floor(n / 4294967296), 4) + hex(n >>> 0, 8);
    return '{"event_id":"' + id + '","tenant_id":"' + tenantIds[n % tenants] +
      '","meter":"meter_' + (h(n, 2) % meters) + '","quantity":' + (1 + (h(n, 3) % 10)) +
      ',"occurred_at":"' + new Date(ts).toISOString() + '"}';
  }
  const isDup = (s) => dupShare > 0 && s > dupLag && h(s, 7) % 10000 < dupShare * 10000;
  function dupTarget(s) {
    let t = h(s, 8) % (s - dupLag);
    while (isDup(t)) t--;
    return t;
  }
  function buildRequest(it) {
    const parts = [];
    let fresh = 0;
    for (let j = 0; j < batch; j++) {
      const s = it * batch + j;
      if (isDup(s)) parts.push(eventJson(dupTarget(s)));
      else { parts.push(eventJson(s)); fresh++; }
    }
    return { body: '{"events":[' + parts.join(',') + ']}', fresh };
  }

  function run() {
    const { body, fresh } = buildRequest(exec.scenario.iterationInTest);
    const step = stepTag();
    const res = http.post(url, body, {
      headers, tags: { step }, timeout: '10s', responseCallback: http.expectedStatuses(200),
    });
    let oc = 'other_error';
    if (res.status === 200) {
      let acc = -1;
      try { acc = res.json('accepted'); } catch (e) { /* stays -1 */ }
      if (acc === batch) { oc = 'ok'; eventsAccepted.add(acc, { step }); }
    } else if (res.status === 503) {
      let code = '';
      try { code = res.json('error.code'); } catch (e) { /* not a contract body */ }
      if (CODES.indexOf(code) >= 0) oc = code;
      if (!res.headers['Retry-After']) retryAfterMissing.add(1);
    } else if (res.status === 0) {
      oc = 'transport';
    }
    outcomes.add(1, { step, oc });
    unexpected.add(!(oc === 'ok' || CODES.indexOf(oc) >= 0));
    const cls = oc === 'ok' ? 'acked' : AMBIGUOUS.indexOf(oc) >= 0 ? 'ambiguous' : 'rejected';
    eventsFresh.add(fresh, { cls });
  }

  // Options ------------------------------------------------------------------------------------------
  const scenario = outage
    ? { executor: 'constant-arrival-rate', rate: outageRate, timeUnit: '1s', duration: outageDuration + 's',
        preAllocatedVUs: num('LT_VUS', 200), maxVUs: num('LT_MAX_VUS', 3000) }
    : (() => {
        const stages = [];
        rates.forEach((r) => { stages.push({ target: r, duration: ramp + 's' }); stages.push({ target: r, duration: hold + 's' }); });
        return { executor: 'ramping-arrival-rate', startRate: rates[0], timeUnit: '1s', stages,
          preAllocatedVUs: num('LT_VUS', 200), maxVUs: num('LT_MAX_VUS', 3000) };
      })();
  const thresholds = {
    'http_req_duration{expected_response:true}': ['p(95)<' + p95, 'p(99)<' + p99],
    http_req_failed: ['rate<' + maxErr],
    unexpected: ['rate==0'],
    dropped_iterations: ['count<1'],
  };
  if (outage) { // an outage is expected to produce 503s: only the contract is judged
    delete thresholds['http_req_duration{expected_response:true}'];
    delete thresholds.http_req_failed;
    delete thresholds.dropped_iterations;
  }
  const any = ['count>=0'];
  OUTCOMES.forEach((oc) => { thresholds['outcomes{oc:' + oc + '}'] = any; });
  ['acked', 'ambiguous', 'rejected'].forEach((c) => { thresholds['events_fresh{cls:' + c + '}'] = any; });
  labels.concat(tailLabels).forEach((l) => {
    thresholds['http_reqs{step:' + l + '}'] = any;
    thresholds['http_req_duration{step:' + l + '}'] = ['max>=0'];
    thresholds['http_req_duration{step:' + l + ',expected_response:true}'] = ['max>=0'];
    thresholds['events_accepted{step:' + l + '}'] = any;
    OUTCOMES.forEach((oc) => { thresholds['outcomes{step:' + l + ',oc:' + oc + '}'] = any; });
  });
  const options = {
    scenarios: { [spec.name]: scenario },
    thresholds,
    summaryTrendStats: ['avg', 'med', 'p(90)', 'p(95)', 'p(99)', 'max'],
  };

  function teardown() { sleep(num('LT_SETTLE', 3)); }

  // Summary -------------------------------------------------------------------------------------------
  const val = (data, name, key, d) => {
    const m = data.metrics[name];
    return m && m.values && m.values[key] !== undefined ? m.values[key] : d;
  };
  const cnt = (data, name) => val(data, name, 'count', 0);

  function stepRows(data) {
    return labels.map((l, i) => {
      const hs = outage ? (l === 'before' ? 0 : null) : hold;
      const oc = {};
      OUTCOMES.forEach((o) => { oc[o] = cnt(data, 'outcomes{step:' + l + ',oc:' + o + '}'); });
      const reqs = cnt(data, 'http_reqs{step:' + l + '}');
      const d = 'http_req_duration{step:' + l + ',expected_response:true}';
      const dAll = 'http_req_duration{step:' + l + '}';
      return {
        label: l, offered: outage ? outageRate : rates[i], reqs, events: cnt(data, 'events_accepted{step:' + l + '}'),
        oc, p50: val(data, d, 'med', null), p95: val(data, d, 'p(95)', null), p99: val(data, d, 'p(99)', null),
        p99All: val(data, dAll, 'p(99)', null), maxAll: val(data, dAll, 'max', null), hs,
      };
    });
  }
  // Seconds of each step, used for rates; relative to the start of the scenario (outage: epoch seconds).
  function stepWindows() {
    if (!outage) return labels.map((l, i) => [l, 'rel', i * (ramp + hold) + ramp, (i + 1) * (ramp + hold)]);
    const s = Math.floor(pauseStart / 1000), e = Math.floor(pauseEnd / 1000);
    return [['before', 'abs', Math.floor(startMs / 1000), s], ['during', 'abs', s, e],
      ['recovery', 'abs', e, e + RECOVERY_S], ['after', 'abs', e + RECOVERY_S, 1e12]];
  }
  const f = (v, d) => (v === null || v === undefined ? '-' : v.toFixed(d));

  function report(data, ver) {
    const rows = stepRows(data);
    const secs = outage ? [Math.floor((pauseStart - startMs) / 1000), Math.floor((pauseEnd - pauseStart) / 1000), RECOVERY_S,
      Math.max(1, outageDuration - Math.floor((pauseEnd - startMs) / 1000) - RECOVERY_S)] : labels.map(() => hold);
    let lines = [];
    lines.push('| step | offered req/s | achieved req/s | events/s | ok % | ' + CODES.join(' % | ') + ' % | other % | p50 ms | p95 ms | p99 ms | p99 all ms |');
    lines.push('|---|---|---|---|---|' + '---|'.repeat(CODES.length + 5));
    rows.forEach((r, i) => {
      const t = Math.max(1, secs[i] || 1);
      const pc = (n) => (r.reqs ? (100 * n / r.reqs).toFixed(2) : '-');
      lines.push('| ' + [r.label, r.offered, (r.reqs / t).toFixed(0), (r.events / t).toFixed(0), pc(r.oc.ok)]
        .concat(CODES.map((c) => pc(r.oc[c])), [pc(r.oc.other_error + r.oc.transport), f(r.p50, 1), f(r.p95, 1), f(r.p99, 1), f(r.p99All, 1)]).join(' | ') + ' |');
    });
    let sat = '';
    if (!outage) {
      for (let i = 0; i < rows.length; i++) {
        const r = rows[i], reasons = [];
        if (r.reqs / hold < 0.97 * r.offered) reasons.push('achieved < 97% of offered');
        if (r.reqs - r.oc.ok > r.reqs * maxErr) reasons.push('non-200 share > ' + maxErr);
        if (r.p99 !== null && r.p99 > p99) reasons.push('p99 > ' + p99 + ' ms');
        if (reasons.length) { sat = 'first saturated step: ' + r.label + ' (offered ' + r.offered + ' req/s): ' + reasons.join(', '); break; }
      }
      if (!sat) sat = 'no step saturated: raise LT_RATES';
    }
    const dropped = cnt(data, 'dropped_iterations');
    const head = ['scenario ' + spec.name + ', run ' + runId + ', batch ' + batch + (dupShare ? ', duplicate share ' + dupShare : ''),
      'dropped iterations (k6 could not keep the rate): ' + dropped, sat, ''];
    return head.concat(lines, ['', ver.text]).join('\n') + '\n';
  }

  function verify(data) {
    const acked = cnt(data, 'events_fresh{cls:acked}');
    const amb = cnt(data, 'events_fresh{cls:ambiguous}');
    const rej = cnt(data, 'events_fresh{cls:rejected}');
    const upper = acked + amb + (dupShare > 0 ? rej : 0);
    const day = 86400000;
    const from = Math.floor((startMs - spreadMs) / day) * day;
    const to = Math.floor(startMs / day) * day + day;
    const iso = (ms) => new Date(ms).toISOString().replace('.000Z', 'Z');
    let stored = 0, failed = 0;
    tenantIds.forEach((t) => {
      for (let m = 0; m < meters; m++) {
        const r = http.get(env('LT_BASE_URL', 'http://app:8080') + '/v1/usage?tenant_id=' + t + '&meter=meter_' + m +
          '&from=' + iso(from) + '&to=' + iso(to) + '&granularity=day', { headers, timeout: '30s' });
        if (r.status !== 200) { failed++; continue; }
        r.json('buckets').forEach((b) => { stored += b.events; });
      }
    });
    let verdict;
    if (failed > 0) verdict = 'FAIL: ' + failed + ' usage reads failed';
    else if (stored === acked && amb === 0) verdict = 'PASS (exact)';
    else if (stored >= acked && stored <= upper) verdict = 'PASS (within ambiguity)';
    else verdict = 'FAIL';
    const text = 'verification (GET /v1/usage over the run tenants): ' + verdict + '\n' +
      '  unique events acknowledged (lower bound): ' + acked + '\n' +
      '  stored according to usage:               ' + stored + '\n' +
      '  upper bound (acknowledged + ambiguous' + (dupShare > 0 ? ' + rejected, repeats may revive them' : '') + '): ' + upper + '\n' +
      '  events of requests with an ambiguous outcome (commit_timeout, store_unavailable, other): ' + amb;
    return { text, acked, upper, stored, verdict };
  }

  function handleSummary(data) {
    const ver = verify(data);
    const dir = '/results/' + runId + '/';
    const rep = report(data, ver);
    const win = stepWindows().map((w) => w.join('\t')).join('\n') + '\n';
    return {
      stdout: rep,
      [dir + 'summary.json']: JSON.stringify(data),
      [dir + 'k6-report.md']: rep,
      [dir + 'steps.tsv']: win,
      [dir + 'verify.env']: 'LT_ACKED=' + ver.acked + '\nLT_UPPER=' + ver.upper + '\nLT_STORED_API=' + ver.stored + '\nLT_VERDICT_API="' + ver.verdict + '"\n',
    };
  }

  return { options, run, teardown, handleSummary };
}
