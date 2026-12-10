// Bookings at 35 per second for 20 s from the two keys that may book. MODE=spread books across 100 vessels;
// MODE=hot books every cargo on one vessel, so each booking waits for the vessel's row lock in turn.
// Compare write p95 and the time for the last requests to finish between the two runs (docs/benchmarks.md).
import http from 'k6/http';
import { check } from 'k6';
import exec from 'k6/execution';
import { baseURL, keys, count, headers } from './lib.js';

const mode = __ENV.MODE || 'spread';
const bookers = ['DEMO_OPERATOR_API_KEY', 'DEMO_ADMIN_API_KEY'];

export const options = {
  scenarios: {
    bookings: { executor: 'constant-arrival-rate', rate: 35, timeUnit: '1s', duration: '20s', preAllocatedVUs: 100 },
  },
  thresholds: { checks: ['rate>0.99'] },
};

export function setup() {
  const res = http.get(`${baseURL}/api/v1/vessels?limit=100`, headers(keys.DEMO_FLEET_ADMIN_API_KEY));
  const vessels = res.json('data').map((v) => v.id);
  return { vessels: mode === 'hot' ? vessels.slice(0, 1) : vessels };
}

export default function (data) {
  const vessel = data.vessels[exec.scenario.iterationInTest % data.vessels.length];
  const body = JSON.stringify({
    description: 'Load test', weight_tonnes: 1, vessel_id: vessel,
    origin: { facility_code: 'NLRTM' }, destination: { facility_code: 'SGSIN' },
  });
  const res = count(http.post(`${baseURL}/api/v1/cargoes`, body, headers(keys[bookers[exec.scenario.iterationInTest % bookers.length]])));
  check(res, { 'booked 201': (r) => r.status === 201 });
}
