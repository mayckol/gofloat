// One key sends 100 requests/s for 10 s. nginx allows 20 r/s with a burst of 40 per key, so most answers
// are 429 with Retry-After: 1, and no request reaches the api past the limit.
import http from 'k6/http';
import { check } from 'k6';
import { baseURL, keys, count, headers } from './lib.js';

export const options = {
  scenarios: {
    burst: { executor: 'constant-arrival-rate', rate: 100, timeUnit: '1s', duration: '10s', preAllocatedVUs: 50 },
  },
  thresholds: {
    'answers{status:429}': ['count>500'],
    'answers{status:200}': ['count<300'],
    checks: ['rate==1'],
  },
};

export default function () {
  const res = count(http.get(`${baseURL}/api/v1/vessels?limit=1`, headers(keys.DEMO_VIEWER_API_KEY)));
  check(res, {
    'answered 200 or 429': (r) => r.status === 200 || r.status === 429,
    '429 says Retry-After: 1': (r) => r.status !== 429 || r.headers['Retry-After'] === '1',
  });
}
