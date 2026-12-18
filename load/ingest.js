// k6 load test for the ingest HTTP path (POST /v1/payments). See docs/performance.md.
//
// Run it with `make load` (a pinned grafana/k6 container on the Compose network).
// A ramping-arrival-rate scenario steps through RATES; each step ramps for RAMP
// seconds, then holds for STEP seconds. Only the hold is tagged with the step
// number, so the per-step p50/p95/p99 and error rate exclude the ramp.
//
// Settings (environment variables, defaults in brackets):
//   BASE_URL      ingest base URL [http://ingest:8080]
//   RATES         comma-separated arrival rates in requests/s [100,200,400,800,1200,1600]
//   STEP          hold seconds per rate [60]
//   RAMP          ramp seconds before each hold [10]
//   SLO_P99_MS    per-step p99 latency threshold in ms [250]
//   MAX_ERR_RATE  per-step error rate threshold [0.001]
//   ABORT         stop the run at the first step that breaks a threshold; evaluated only
//                 after 30 s of a step, and on by default only with more than one rate
//                 [true for several rates, false for one]
//   ACCOUNTS      normal account population [5000]
//   SUSPECT_FRAC  fraction of requests that come from the suspect pool [0.02]
//   SUSPECT_POOL  suspect accounts [100]
//   SUSPECT_DEVICES  devices each suspect account rotates through [5]
//   PRE_VUS / MAX_VUS  arrival-rate VU pool [300 / 3000]
//   SUMMARY_FILE  where handleSummary writes the JSON summary [/results/summary.json]
//
// Traffic mix (synthetic): (1 - SUSPECT_FRAC) of requests are "normal": one of
// ACCOUNTS accounts picked uniformly, an amount of 10.00 to 500.00 (1000 to
// 50000 minor units, above the card-testing ceiling of 5.00), and the account's
// one stable device. SUSPECT_FRAC of requests are "suspect": one of SUSPECT_POOL
// accounts, an amount of 0.50 to 5.00 (50 to 500 minor), and a device picked from
// SUSPECT_DEVICES per account. With the default rule thresholds suspect accounts
// fire card_testing (5 small payments in 10 minutes) and device_sharing (more than
// 3 devices in an hour) soon after the run starts, so rules and case writes are
// exercised, but most payments still fire nothing.
import http from 'k6/http';
import { check } from 'k6';
import { Trend } from 'k6/metrics';
import exec from 'k6/execution';

const env = (name, dflt) => (__ENV[name] !== undefined && __ENV[name] !== '' ? __ENV[name] : dflt);

const BASE_URL = env('BASE_URL', 'http://ingest:8080');
const RATES = env('RATES', '100,200,400,800,1200,1600').split(',').map((s) => parseInt(s, 10));
const STEP = parseInt(env('STEP', '60'), 10);
const RAMP = parseInt(env('RAMP', '10'), 10);
const SLO_P99_MS = parseFloat(env('SLO_P99_MS', '250'));
const MAX_ERR_RATE = parseFloat(env('MAX_ERR_RATE', '0.001'));
const ABORT = env('ABORT', RATES.length > 1 ? 'true' : 'false') === 'true';
const ACCOUNTS = parseInt(env('ACCOUNTS', '5000'), 10);
const SUSPECT_FRAC = parseFloat(env('SUSPECT_FRAC', '0.02'));
const SUSPECT_POOL = parseInt(env('SUSPECT_POOL', '100'), 10);
const SUSPECT_DEVICES = parseInt(env('SUSPECT_DEVICES', '5'), 10);
const SUMMARY_FILE = env('SUMMARY_FILE', '/results/summary.json');

// Keys must be unique across runs: a reused key replays instead of publishing.
const RUN_ID = `${Date.now().toString(36)}${Math.floor(Math.random() * 1e6).toString(36)}`;
// Seconds into the scenario of every request in a step's hold; its min and max give
// the time the step actually held, which is shorter than STEP when the run aborts.
const stepTime = new Trend('step_time');
const STAGE_MS = (RAMP + STEP) * 1000;

const stages = [];
RATES.forEach((rate) => {
  stages.push({ target: rate, duration: `${RAMP}s` });
  stages.push({ target: rate, duration: `${STEP}s` });
});

const thresholds = {};
RATES.forEach((_, i) => {
  const abort = ABORT ? { abortOnFail: true, delayAbortEval: '30s' } : {};
  thresholds[`http_req_duration{step:${i}}`] = [{ threshold: `p(99)<${SLO_P99_MS}`, ...abort }];
  thresholds[`http_req_failed{step:${i}}`] = [{ threshold: `rate<${MAX_ERR_RATE}`, ...abort }];
  thresholds[`http_reqs{step:${i}}`] = ['count>=0']; // creates the submetric for the summary
  thresholds[`step_time{step:${i}}`] = ['max>=0'];
});

export const options = {
  scenarios: {
    ingest: {
      executor: 'ramping-arrival-rate',
      startRate: RATES[0],
      timeUnit: '1s',
      preAllocatedVUs: parseInt(env('PRE_VUS', '300'), 10),
      maxVUs: parseInt(env('MAX_VUS', '3000'), 10),
      stages,
    },
  },
  thresholds,
  summaryTrendStats: ['min', 'avg', 'med', 'p(90)', 'p(95)', 'p(99)', 'max'],
  discardResponseBodies: true,
};

function pick(n) {
  return Math.floor(Math.random() * n);
}

function payment() {
  if (Math.random() < SUSPECT_FRAC) {
    const a = pick(SUSPECT_POOL);
    return {
      account_id: `load-sus-${a}`,
      amount_minor: 50 + pick(451),
      currency: 'USD',
      device_id: `load-sus-${a}-dev-${pick(SUSPECT_DEVICES)}`,
    };
  }
  const a = pick(ACCOUNTS);
  return {
    account_id: `load-acct-${a}`,
    amount_minor: 1000 + pick(49001),
    currency: ['USD', 'EUR', 'GBP'][pick(3)],
    device_id: `load-acct-${a}-dev`,
  };
}

export default function () {
  const elapsed = Date.now() - exec.scenario.startTime;
  const stage = Math.floor(elapsed / STAGE_MS);
  const inHold = elapsed - stage * STAGE_MS >= RAMP * 1000;
  const tags = { step: inHold ? String(Math.min(stage, RATES.length - 1)) : 'ramp' };

  const res = http.post(`${BASE_URL}/v1/payments`, JSON.stringify(payment()), {
    headers: {
      'Content-Type': 'application/json',
      'Idempotency-Key': `k6-${RUN_ID}-${exec.vu.idInTest}-${exec.vu.iterationInScenario}`,
    },
    tags,
  });
  if (inHold) stepTime.add(elapsed / 1000, tags);
  check(res, { 'status is 202': (r) => r.status === 202 }, tags);
}

function fmt(v) {
  return v === undefined ? '-' : v.toFixed(1);
}

export function handleSummary(data) {
  const lines = [
    `run ${RUN_ID}  SLO p99 < ${SLO_P99_MS} ms, error rate < ${MAX_ERR_RATE}`,
    '',
    '| step | target/s | achieved/s | p50 ms | p95 ms | p99 ms | max ms | error rate | SLO |',
    '|---|---|---|---|---|---|---|---|---|',
  ];
  RATES.forEach((rate, i) => {
    const d = data.metrics[`http_req_duration{step:${i}}`];
    const f = data.metrics[`http_req_failed{step:${i}}`];
    const n = data.metrics[`http_reqs{step:${i}}`];
    const t = data.metrics[`step_time{step:${i}}`];
    if (!d || !n || n.values.count === 0 || !t) {
      lines.push(`| ${i} | ${rate} | not reached | | | | | | |`);
      return;
    }
    // Rate over the time the hold actually ran; a step cut short by an abort is marked.
    const held = Math.max(t.values.max - t.values.min, 1);
    const partial = held < STEP * 0.9;
    const ok = !d.thresholds || Object.values(d.thresholds).every((t) => t.ok);
    const okF = !f || !f.thresholds || Object.values(f.thresholds).every((t) => t.ok);
    lines.push(
      `| ${i} | ${rate} | ${(n.values.count / (partial ? held : STEP)).toFixed(0)}${partial ? ` (aborted after ${held.toFixed(0)}s)` : ''} | ${fmt(d.values.med)} | ${fmt(d.values['p(95)'])} | ` +
        `${fmt(d.values['p(99)'])} | ${fmt(d.values.max)} | ${f ? f.values.rate.toFixed(4) : '-'} | ${ok && okF ? 'pass' : 'FAIL'} |`,
    );
  });
  const dropped = data.metrics.dropped_iterations;
  lines.push('', `dropped iterations (k6 could not start them in time): ${dropped ? dropped.values.count : 0}`);
  return {
    stdout: `\n${lines.join('\n')}\n`,
    [SUMMARY_FILE]: JSON.stringify(data, null, 2),
    [SUMMARY_FILE.replace(/\.json$/, '.md')]: lines.join('\n') + '\n',
  };
}
