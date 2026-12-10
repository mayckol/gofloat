// Every read endpoint, mixed, at 90 requests/s for 60 s from all five demo keys (under the per-key and
// per-IP limits). Each request is tagged with its route, so the summary gives p50/p95/p99 per endpoint, and
// the index usage that follows (pg_stat_user_indexes) reflects real reads (docs/benchmarks.md).
import http from 'k6/http';
import { check } from 'k6';
import exec from 'k6/execution';
import { baseURL, keys, count, headers } from './lib.js';

const readers = ['DEMO_VIEWER_API_KEY', 'DEMO_TRACKER_API_KEY', 'DEMO_OPERATOR_API_KEY',
  'DEMO_FLEET_ADMIN_API_KEY', 'DEMO_ADMIN_API_KEY'];
const internal = { DEMO_TRACKER_API_KEY: true, DEMO_FLEET_ADMIN_API_KEY: true, DEMO_ADMIN_API_KEY: true };

const routes = ['GET /vessels', 'GET /vessels/{id}', 'GET /cargoes', 'GET /cargoes?status', 'GET /cargoes?vessel_id',
  'GET /cargoes/{id}', 'GET /cargoes/{id}/tracking', 'GET /facilities'];
const p = ['p(50)', 'p(95)', 'p(99)'];
const thresholds = { checks: ['rate>0.99'] };
for (const r of routes) {
  thresholds[`http_req_duration{route:${r}}`] = p.map((stat) => `${stat}<1000`);
}

export const options = {
  scenarios: {
    reads: { executor: 'constant-arrival-rate', rate: 90, timeUnit: '1s', duration: '60s', preAllocatedVUs: 50 },
  },
  summaryTrendStats: ['p(50)', 'p(95)', 'p(99)', 'max'],
  thresholds,
};

export function setup() {
  const vessels = http.get(`${baseURL}/api/v1/vessels?limit=100`, headers(keys.DEMO_FLEET_ADMIN_API_KEY)).json('data');
  // Each key's own cargo, so a customer key reads its own history.
  const cargoes = {};
  for (const name of readers) {
    cargoes[name] = http.get(`${baseURL}/api/v1/cargoes?limit=100`, headers(keys[name])).json('data').map((c) => c.id);
  }
  return { vessels: vessels.map((v) => v.id), cargoes };
}

export default function (data) {
  const i = exec.scenario.iterationInTest;
  const name = readers[i % readers.length];
  const h = headers(keys[name]);
  const vessel = data.vessels[i % data.vessels.length];
  const own = data.cargoes[name];
  const cargo = own.length > 0 ? own[i % own.length] : null;
  const pick = routes[Math.floor(i / readers.length) % routes.length];
  let path;
  switch (pick) {
    case 'GET /vessels': path = '/vessels?limit=20'; break;
    case 'GET /vessels/{id}': path = `/vessels/${vessel}`; break;
    case 'GET /cargoes': path = '/cargoes?limit=20'; break;
    case 'GET /cargoes?status': path = '/cargoes?limit=20&status=in_transit'; break;
    case 'GET /cargoes?vessel_id': path = `/cargoes?limit=20&vessel_id=${vessel}`; break;
    case 'GET /cargoes/{id}': path = cargo ? `/cargoes/${cargo}` : '/cargoes?limit=1'; break;
    case 'GET /cargoes/{id}/tracking': path = cargo ? `/cargoes/${cargo}/tracking?limit=50` : '/cargoes?limit=1'; break;
    default: path = '/facilities?limit=50';
  }
  const res = count(http.get(`${baseURL}/api/v1${path}`, Object.assign(h, { tags: { route: pick, internal: String(!!internal[name]) } })));
  check(res, { 'answered 200': (r) => r.status === 200 });
}
