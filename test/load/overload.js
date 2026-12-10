// 50 users read cargo lists back to back with five keys, on a stack started with HTTP_MAX_IN_FLIGHT=1
// (HTTP_MAX_IN_FLIGHT=1 make bench-up). nginx lets through what the per-key and per-IP limits allow (the rest
// is 429); requests that reach a replica together find it full, and it sheds them with 503 and Retry-After: 1
// instead of queueing. nginx does not retry a 503 and keeps both replicas in rotation.
import http from 'k6/http';
import { check } from 'k6';
import exec from 'k6/execution';
import { baseURL, keys, count, headers } from './lib.js';

const readers = ['DEMO_VIEWER_API_KEY', 'DEMO_TRACKER_API_KEY', 'DEMO_OPERATOR_API_KEY',
  'DEMO_FLEET_ADMIN_API_KEY', 'DEMO_ADMIN_API_KEY'];

export const options = {
  scenarios: {
    overload: { executor: 'constant-vus', vus: 50, duration: '10s' },
  },
  thresholds: {
    'answers{status:503}': ['count>0'],
    checks: ['rate==1'],
  },
};

export default function () {
  const key = keys[readers[exec.scenario.iterationInTest % readers.length]];
  const res = count(http.get(`${baseURL}/api/v1/cargoes?limit=100`, headers(key)));
  check(res, {
    'answered 200, 429 or a shed 503': (r) => [200, 429, 503].includes(r.status),
    '503 says Retry-After: 1': (r) => r.status !== 503 || r.headers['Retry-After'] === '1',
    '503 is server.overloaded': (r) => r.status !== 503 || r.json('code') === 'server.overloaded',
  });
}
