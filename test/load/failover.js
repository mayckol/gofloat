// Reads at 50 requests/s for 40 s while one replica is stopped about 10 s in:
//   make load SCENARIO=failover & sleep 10; docker compose -p gofloat-bench stop api-1
// nginx retries a refused connection or a timeout on the other replica, so the only errors allowed are the
// few requests api-1 was serving when it went away.
import http from 'k6/http';
import { check } from 'k6';
import exec from 'k6/execution';
import { baseURL, keys, count, headers } from './lib.js';

const readers = ['DEMO_VIEWER_API_KEY', 'DEMO_TRACKER_API_KEY', 'DEMO_OPERATOR_API_KEY',
  'DEMO_FLEET_ADMIN_API_KEY', 'DEMO_ADMIN_API_KEY'];

export const options = {
  scenarios: {
    reads: { executor: 'constant-arrival-rate', rate: 50, timeUnit: '1s', duration: '40s', preAllocatedVUs: 50 },
  },
  thresholds: { 'answers{status:200}': ['count>1900'] },
};

export default function () {
  const key = keys[readers[exec.scenario.iterationInTest % readers.length]];
  const res = count(http.get(`${baseURL}/api/v1/vessels?limit=20`, headers(key)));
  check(res, { 'answered 200': (r) => r.status === 200 });
}
