// Load scenarios for Marmot. PROFILE=smoke runs every scenario at once for about two minutes against scale S with an error-rate ceiling (the release gate); PROFILE=full runs one or more scenarios at the agreed scale-M rates for profiling, with no thresholds.
//
//   k6 run -e PROFILE=smoke -e CATALOG=../.results/catalog-S.json main.js
//   k6 run -e PROFILE=full -e SCENARIOS=search -e CATALOG=... -e RESULTS_DIR=... main.js
//
// The target is the e2e env file (MARMOT_E2E_TARGET or test/e2e/stack/.stack[-$E2E_STACK_NAME]/env); the catalog is the JSON the seeder writes with -out.
import { sleep, check } from 'k6';
import { Trend } from 'k6/metrics';
import exec from 'k6/execution';
import { get, post, del, mcp, pick, base, targetPath } from './lib.js';

const PROFILE = __ENV.PROFILE || 'smoke';
const catalog = JSON.parse(open(__ENV.CATALOG || '../.results/catalog-S.json'));
const RUN = __ENV.RUN_ID || String(Date.now());
const RESULTS_DIR = __ENV.RESULTS_DIR || '../.results';
const FIXTURE_HOST = __ENV.LOAD_FIXTURE_HOST || '127.0.0.1';
const FIXTURE_PORT = parseInt(__ENV.LOAD_FIXTURE_PORT || '55641', 10);
const TINY_PORT = parseInt(__ENV.LOAD_TINY_PORT || '55642', 10);

const ingestPerAsset = new Trend('ingest_ms_per_asset', true);
const pluginRunSeconds = new Trend('plugin_run_seconds', false);

// Request scenarios use arrival-rate executors so a slow server does not lower the offered load; batch ingest and plugin runs are fixed amounts of work.
function rate(exec, perSecond, duration, maxVUs) {
  return { executor: 'constant-arrival-rate', exec, rate: perSecond, timeUnit: '1s', duration, preAllocatedVUs: Math.min(maxVUs, perSecond * 2 + 2), maxVUs };
}

const profiles = {
  smoke: {
    search: rate('search', 5, '90s', 20),
    lineage: rate('lineage', 2, '90s', 20),
    glossary: rate('glossary', 3, '90s', 10),
    mcp: rate('mcpCalls', 2, '90s', 10),
    ui: rate('ui', 4, '90s', 20),
    ingest_100: { executor: 'per-vu-iterations', exec: 'ingest', vus: 1, iterations: 3, maxDuration: '90s', env: { BATCH: '100' } },
    plugin_runs: { executor: 'per-vu-iterations', exec: 'pluginRuns', vus: 2, iterations: 3, maxDuration: '100s' },
  },
  full: {
    search: rate('search', 20, '3m', 100),
    lineage: rate('lineage', 5, '3m', 100),
    glossary: rate('glossary', 10, '2m', 50),
    mcp: rate('mcpCalls', 5, '2m', 50),
    ui: rate('ui', 15, '2m', 100),
    ingest_100: { executor: 'per-vu-iterations', exec: 'ingest', vus: 1, iterations: 10, maxDuration: '10m', env: { BATCH: '100' } },
    ingest_1000: { executor: 'per-vu-iterations', exec: 'ingest', vus: 1, iterations: 10, maxDuration: '20m', env: { BATCH: '1000' } },
    plugin_runs: { executor: 'per-vu-iterations', exec: 'pluginRuns', vus: 4, iterations: 3, maxDuration: '30m' },
  },
};

function selected() {
  const all = profiles[PROFILE];
  if (!all) throw new Error(`unknown PROFILE ${PROFILE}`);
  if (!__ENV.SCENARIOS) return all;
  const out = {};
  for (const name of __ENV.SCENARIOS.split(',')) {
    if (!all[name]) throw new Error(`unknown scenario ${name}`);
    out[name] = all[name];
  }
  return out;
}

// DURATION and ITERATIONS shorten a run (a quick check of the tooling) without editing the profiles.
function shorten(all) {
  for (const s of Object.values(all)) {
    if (__ENV.DURATION && s.executor === 'constant-arrival-rate') s.duration = __ENV.DURATION;
    if (__ENV.ITERATIONS && s.executor === 'per-vu-iterations') s.iterations = parseInt(__ENV.ITERATIONS, 10);
  }
  return all;
}

const scenarios = shorten(selected());
for (const s of Object.values(scenarios)) s.tags = Object.assign({ profile: PROFILE }, s.tags);

// Request names, so the summary carries per-name latency: k6 only summarises sub-metrics that have a threshold entry, and an empty entry judges nothing.
const names = ['search', 'search type+provider', 'search tag', 'search metadata', 'assets search counts', 'lineage hub', 'lineage cycle', 'lineage chain',
  'glossary list', 'glossary get', 'glossary search', 'glossary children', 'term assets big', 'term assets',
  'mcp search', 'mcp discover_data', 'mcp fetch', 'mcp get_lineage', 'mcp trace_lineage', 'mcp lookup_term',
  'ui me', 'ui recent', 'ui summary', 'ui my assets', 'ui search page', 'ui asset', 'ui asset owners', 'ui asset terms', 'ui asset run history', 'ui asset histogram', 'ui asset knowledge', 'ui asset lineage preview', 'ui lineage view',
  'ingest run start', 'ingest batch 100', 'ingest batch 1000', 'ingest run complete', 'plugin run trigger', 'plugin run poll', 'plugin run list'];
for (const l of catalog.ladders) for (const d of [5, 10, 25]) names.push(`lineage ladder d${l.depth}w${l.width} depth${d}`);

const thresholds = {};
for (const n of names) thresholds[`http_req_duration{name:${n}}`] = [];
for (const b of ['100', '1000']) thresholds[`ingest_ms_per_asset{batch:${b}}`] = [];
// Only the smoke profile judges: an error-rate ceiling for the release gate. Full runs measure and never fail on latency.
if (PROFILE === 'smoke') {
  thresholds.http_req_failed = ['rate<0.01'];
  thresholds.checks = ['rate>0.99'];
}

export const options = {
  scenarios,
  thresholds,
  summaryTrendStats: ['avg', 'min', 'med', 'p(90)', 'p(95)', 'p(99)', 'max', 'count'],
  systemTags: ['scenario', 'name', 'method', 'status', 'expected_response', 'error_code'],
};

// Search terms: 30% highly selective (a full asset name), 50% medium (one domain word), 20% one character or very common.
function searchTerm() {
  const x = Math.random();
  if (x < 0.3) return pick(catalog.search.selective);
  if (x < 0.8) return pick(catalog.search.medium);
  return pick(catalog.search.common);
}

export function search() {
  const q = encodeURIComponent(searchTerm());
  const x = Math.random();
  if (x < 0.35) {
    get(`/api/v1/search?q=${q}&limit=20`, 'search');
  } else if (x < 0.55) {
    get(`/api/v1/search?q=${q}&types=asset&asset_types=${encodeURIComponent(pick(catalog.types))}&providers=${encodeURIComponent(pick(catalog.providers))}&limit=20`, 'search type+provider');
  } else if (x < 0.7) {
    get(`/api/v1/search?q=${q}&tags=${encodeURIComponent(pick(catalog.tags))}&limit=20`, 'search tag');
  } else if (x < 0.85) {
    // Structured metadata wildcard: ILIKE on metadata values that the GIN index cannot serve.
    const key = Math.random() < 0.8 ? pick(catalog.metadata_keys.common) : pick(catalog.metadata_keys.rare);
    get(`/api/v1/search?q=${encodeURIComponent(`@metadata.${key}: *${pick(catalog.search.medium)}*`)}&limit=20`, 'search metadata');
  } else {
    get(`/api/v1/assets/search?q=${q}&limit=20&offset=${pick([0, 0, 20, 100, 500])}&calculateCounts=true`, 'assets search counts');
  }
}

// Lineage mixes hubs, ordinary chains and every diamond ladder at depth 5, 10 and 25; ladders are the path-enumeration worst case.
export function lineage() {
  const x = Math.random();
  if (x < 0.4) {
    const l = pick(catalog.ladders);
    const depth = pick([5, 10, 25]);
    get(`/api/v1/lineage/assets/${l.source.id}?limit=${depth}&direction=downstream`, `lineage ladder d${l.depth}w${l.width} depth${depth}`, '60s');
  } else if (x < 0.55) {
    get(`/api/v1/lineage/assets/${pick(catalog.hubs).id}?limit=${pick([1, 3])}&direction=downstream`, 'lineage hub', '60s');
  } else if (x < 0.6) {
    get(`/api/v1/lineage/assets/${pick(catalog.cycles).id}?limit=25&direction=both`, 'lineage cycle', '60s');
  } else {
    get(`/api/v1/lineage/assets/${pick(catalog.chain_heads).id}?limit=${pick([3, 5, 10])}&direction=both`, 'lineage chain', '60s');
  }
}

export function glossary() {
  const x = Math.random();
  const t = pick(catalog.terms);
  if (x < 0.3) get(`/api/v1/glossary/list?limit=50&offset=${pick([0, 0, 50, 100])}`, 'glossary list');
  else if (x < 0.5) get(`/api/v1/glossary/${t.id}`, 'glossary get');
  else if (x < 0.65) get(`/api/v1/glossary/search?query=${encodeURIComponent(t.name.split(' ')[0])}&limit=20`, 'glossary search');
  else if (x < 0.75) get(`/api/v1/glossary/children/${t.id}`, 'glossary children');
  else if (x < 0.8) get(`/api/v1/assets/by-glossary-term/${catalog.big_term.id}?limit=50`, 'term assets big');
  else get(`/api/v1/assets/by-glossary-term/${t.id}?limit=50`, 'term assets');
}

// One MCP tool call per iteration; the arrival rate stands in for agents thinking between calls.
export function mcpCalls() {
  const x = Math.random();
  const a = pick(catalog.sample);
  if (x < 0.35) mcp('search', { query: searchTerm(), limit: 10 });
  else if (x < 0.5) mcp('discover_data', { query: pick(catalog.search.medium), types: [pick(catalog.types)], limit: 10 });
  else if (x < 0.65) mcp('fetch', { id: a.id });
  else if (x < 0.8) mcp('get_lineage', { id: pick(catalog.chain_heads).id, depth: pick([2, 5, 10]) });
  else if (x < 0.85) mcp('trace_lineage', { id: pick(catalog.ladders).source.id, depth: 10, direction: 'downstream' });
  else mcp('lookup_term', { query: pick(catalog.terms).name.split(' ')[0], limit: 10 });
}

// The calls the home page, search page, asset page and lineage view make.
export function ui() {
  const x = Math.random();
  const a = pick(catalog.sample);
  if (x < 0.15) {
    get('/api/v1/users/me', 'ui me');
    get('/api/v1/users/me/recent', 'ui recent');
    get('/api/v1/assets/summary', 'ui summary');
    get('/api/v1/assets/my-assets?limit=10', 'ui my assets');
  } else if (x < 0.35) {
    get(`/api/v1/assets/search?q=${encodeURIComponent(searchTerm())}&limit=20&offset=0&calculateCounts=true`, 'ui search page');
  } else if (x < 0.85) {
    get(`/api/v1/assets/${a.id}`, 'ui asset');
    get(`/api/v1/assets/owners/?asset_id=${a.id}`, 'ui asset owners');
    get(`/api/v1/assets/terms/${a.id}`, 'ui asset terms');
    get(`/api/v1/assets/run-history/${a.id}?limit=10`, 'ui asset run history');
    get(`/api/v1/assets/run-history-histogram/${a.id}?period=30d`, 'ui asset histogram');
    get(`/api/v1/knowledge/about/${a.id}`, 'ui asset knowledge');
    get(`/api/v1/lineage/assets/${a.id}?limit=1&direction=both`, 'ui asset lineage preview');
  } else {
    get(`/api/v1/lineage/assets/${pick(catalog.chain_heads).id}?limit=3&direction=both`, 'ui lineage view');
  }
}

// ingest sends one run of BATCH assets plus BATCH lineage edges among them, the shape a plugin sends, and records the cost per asset.
export function ingest() {
  const n = parseInt(__ENV.BATCH, 10);
  const it = exec.scenario.iterationInTest;
  const pipeline = `load-k6-ingest-${RUN}-${n}-${it}`;
  const start = post('/api/v1/runs/start', { pipeline_name: pipeline, source_name: 'load-k6', config: {} }, 'ingest run start');
  const runID = start.json('run_id');
  const assets = [];
  const lineage = [];
  const mrn = (i) => `mrn://asset/table/snowflake/k6_${RUN}_${n}_${it}_${i}`;
  for (let i = 0; i < n; i++) {
    const cols = [];
    for (let c = 0; c < 12; c++) cols.push({ column_name: `col_${c}`, data_type: 'text' });
    assets.push({ name: `k6_${RUN}_${n}_${it}_${i}`, type: 'Table', providers: ['Snowflake'], description: `load ingest asset ${i}`, tags: [`ingest-${i % 7}`], metadata: { team: `team-${i % 13}`, region: 'eu-west-1' }, schema: { columns: JSON.stringify(cols) } });
    if (i > 0) lineage.push({ source: mrn(Math.floor(Math.random() * i)), target: mrn(i), type: 'DIRECT' });
  }
  lineage.push({ source: mrn(n - 1), target: mrn(0), type: 'DIRECT' });
  const t0 = Date.now();
  const r = post('/api/v1/runs/assets/batch', { assets, lineage, pipeline_name: pipeline, source_name: 'load-k6', run_id: runID, config: {} }, `ingest batch ${n}`, '600s');
  ingestPerAsset.add((Date.now() - t0) / n, { batch: String(n) });
  check(r, { [`ingest batch ${n} all assets created`]: (x) => x.status === 200 && x.json('assets').length === n });
  post('/api/v1/runs/complete', { run_id: runID, status: 'completed' }, 'ingest run complete');
}

// pluginConfig points a pipeline at a fixture server. The full profile reads the 5,000-object server, where one run takes minutes; the smoke profile reads the two-table server so its runs finish inside the two-minute budget while still loading the scheduler and ingest path concurrently.
function pluginConfig(v) {
  const port = PROFILE === 'smoke' ? TINY_PORT : FIXTURE_PORT;
  return { host: FIXTURE_HOST, port, user: 'load', password: 'load', ssl_mode: 'disable', zone: `k6load${PROFILE}${v}` };
}

export function setup() {
  const data = { pipelines: [] };
  const sc = scenarios.plugin_runs;
  if (sc) {
    // One pipeline per VU, each in its own zone so their assets never collide; the zones are stable across runs so repeated runs update rather than add.
    for (let v = 0; v < sc.vus; v++) {
      const r = post('/api/v1/ingestion/schedules', {
        name: `load-k6-pg-${RUN}-${v}`, plugin_id: 'postgresql', cron_expression: '', enabled: false,
        config: pluginConfig(v),
      }, 'plugin pipeline create');
      if (r.status !== 201) throw new Error(`creating pipeline: ${r.status} ${r.body}`);
      data.pipelines.push(r.json('id'));
    }
  }
  console.log(`target ${base} (${targetPath()}), profile ${PROFILE}, scenarios ${Object.keys(scenarios).join(',')}, scale ${catalog.scale.name}`);
  return data;
}

// pluginRuns triggers this VU's postgresql pipeline over the 5,000-object fixture and waits for the job run to finish; VUs run at once, so their runs overlap.
// slot is this VU's pipeline: with per-vu-iterations every VU starts at once, so the first iteration numbers are 0 to vus-1, one per VU.
let slot = -1;

export function pluginRuns(data) {
  if (slot < 0) slot = exec.scenario.iterationInTest;
  const id = data.pipelines[slot];
  const t0 = Date.now();
  const r = post(`/api/v1/ingestion/schedules/${id}/trigger`, null, 'plugin run trigger');
  if (r.status !== 201) return;
  const runID = r.json('id');
  let status = r.json('status');
  while (!['succeeded', 'failed', 'cancelled'].includes(status)) {
    if (Date.now() - t0 > 20 * 60 * 1000) break;
    sleep(2);
    status = get(`/api/v1/ingestion/runs/${runID}`, 'plugin run poll').json('status');
  }
  if (['succeeded', 'failed', 'cancelled'].includes(status)) pluginRunSeconds.add((Date.now() - t0) / 1000);
  check(status, { 'plugin run succeeded': (s) => s === 'succeeded' });
}

// teardown waits for every job run of the test's pipelines to stop, checks each one succeeded (so a run cut off by maxDuration still fails the smoke gate) and only then deletes the pipelines, because deleting a pipeline does not stop its running job.
export function teardown(data) {
  const deadline = Date.now() + 25 * 60 * 1000;
  for (const id of data.pipelines) {
    let runs = [];
    for (;;) {
      runs = get(`/api/v1/ingestion/runs?schedule_id=${id}&limit=100`, 'plugin run list').json('runs') || [];
      if (!runs.some((r) => r.status === 'pending' || r.status === 'running' || r.status === 'claimed') || Date.now() > deadline) break;
      sleep(2);
    }
    for (const r of runs) check(r, { 'plugin job run succeeded': (x) => x.status === 'succeeded' });
    del(`/api/v1/ingestion/schedules/${id}`, 'plugin pipeline delete');
  }
}

// handleSummary writes the full k6 summary as JSON and prints a short per-request-name table.
export function handleSummary(data) {
  const label = __ENV.SCENARIOS ? __ENV.SCENARIOS.replace(/,/g, '+') : 'all';
  const path = `${RESULTS_DIR}/k6-${PROFILE}-${label}.json`;
  const rows = [];
  for (const [k, m] of Object.entries(data.metrics)) {
    const mm = k.match(/^http_req_duration\{.*name:([^,}]+)/);
    if (mm && m.values) rows.push(`${mm[1].padEnd(40)} n=${String(m.values.count).padStart(6)} p50=${m.values.med.toFixed(1).padStart(8)}ms p95=${m.values['p(95)'].toFixed(1).padStart(8)}ms max=${m.values.max.toFixed(1).padStart(9)}ms`);
  }
  const failed = data.metrics.http_req_failed ? data.metrics.http_req_failed.values.rate : 0;
  const reqs = data.metrics.http_reqs ? data.metrics.http_reqs.values.count : 0;
  const thresholdsOK = Object.values(data.metrics).every((m) => !m.thresholds || Object.values(m.thresholds).every((t) => t.ok));
  const text = `\nprofile ${PROFILE}, scenarios ${label}: ${reqs} requests, error rate ${(failed * 100).toFixed(2)}%, thresholds ${thresholdsOK ? 'ok' : 'FAILED'}\n${rows.sort().join('\n')}\nsummary: ${path}\n`;
  return { [path]: JSON.stringify(data, null, 1), stdout: text };
}
