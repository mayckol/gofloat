// Shared pieces of the k6 scenarios: the demo keys of .env.example and a counter of answers by status.
import { Counter } from 'k6/metrics';

export const baseURL = __ENV.BASE_URL || 'http://127.0.0.1:8080';

// The commented "# DEMO_<ROLE>_API_KEY=<key>" lines of .env.example, which `make load` mounts.
const keyLine = /^# (DEMO_[A-Z_]+_API_KEY)=(\S+)$/gm;
export const keys = {};
for (const m of open('/env.example').matchAll(keyLine)) {
  keys[m[1]] = m[2];
}

// answers counts every response by status, so the summary shows how many 2xx, 429 and 5xx a run got.
export const answers = new Counter('answers');

export function count(res) {
  answers.add(1, { status: String(res.status) });
  return res;
}

export function headers(key, extra) {
  return { headers: Object.assign({ 'X-API-Key': key, 'Content-Type': 'application/json' }, extra || {}) };
}
