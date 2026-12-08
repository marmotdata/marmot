// Shared helpers for the load scenarios: the target (the e2e suite's env file), the seeded catalog and tagged requests.
import http from 'k6/http';
import { check } from 'k6';

function parseEnv(text) {
  const env = {};
  for (const line of text.split('\n')) {
    const t = line.trim();
    if (!t || t.startsWith('#')) continue;
    const i = t.indexOf('=');
    if (i > 0) env[t.slice(0, i)] = t.slice(i + 1);
  }
  return env;
}

// The target is the env file the e2e suite reads: MARMOT_E2E_TARGET, else test/e2e/stack/.stack[-$E2E_STACK_NAME]/env.
export function targetPath() {
  if (__ENV.MARMOT_E2E_TARGET) return __ENV.MARMOT_E2E_TARGET;
  const name = __ENV.E2E_STACK_NAME ? `.stack-${__ENV.E2E_STACK_NAME}` : '.stack';
  return `../../e2e/stack/${name}/env`;
}

export const target = parseEnv(open(targetPath()));
export const base = target.MARMOT_URL;
const headers = { 'X-API-Key': target.MARMOT_API_KEY, 'Content-Type': 'application/json' };

export function pick(xs) {
  return xs[Math.floor(Math.random() * xs.length)];
}

// get and post tag every request with a route-template name so ids never become metric series.
export function get(path, name, timeout = '60s') {
  const r = http.get(base + path, { headers, tags: { name }, timeout });
  check(r, { [`${name} 2xx`]: (x) => x.status >= 200 && x.status < 300 });
  return r;
}

export function post(path, body, name, timeout = '120s') {
  const r = http.post(base + path, body === null ? null : JSON.stringify(body), { headers, tags: { name }, timeout });
  check(r, { [`${name} 2xx`]: (x) => x.status >= 200 && x.status < 300 });
  return r;
}

export function del(path, name) {
  return http.del(base + path, null, { headers, tags: { name } });
}

let rpcID = 0;

// mcp makes one stateless Streamable HTTP JSON-RPC call; the answer is JSON or a short event stream whose last data line is the result.
export function mcp(tool, args) {
  rpcID++;
  const r = http.post(`${base}/api/v1/mcp`, JSON.stringify({ jsonrpc: '2.0', id: rpcID, method: 'tools/call', params: { name: tool, arguments: args } }), {
    headers: Object.assign({ Accept: 'application/json, text/event-stream', 'MCP-Protocol-Version': '2025-06-18' }, headers),
    tags: { name: `mcp ${tool}` },
    timeout: '60s',
  });
  let payload = null;
  if (r.status === 200 && r.body) {
    let text = r.body;
    if ((r.headers['Content-Type'] || '').startsWith('text/event-stream')) {
      const lines = text.split('\n').filter((l) => l.startsWith('data: '));
      text = lines.length ? lines[lines.length - 1].slice(6) : '';
    }
    try { payload = JSON.parse(text); } catch (_) { payload = null; }
  }
  check(r, {
    [`mcp ${tool} ok`]: () => r.status === 200 && payload !== null && !payload.error && !(payload.result && payload.result.isError),
  });
  return payload;
}
