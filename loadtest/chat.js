// k6 load test for the chat pool, through the gateway (auth, limits, budgets, metering
// all in the path). Open workload: requests arrive at RATE per second whatever the
// response time, like real API traffic. A closed loop (N virtual users waiting on each
// other) would slow down with the server and hide queueing.
//
//   k6 run -e KEY=... -e RATE=3 -e HOLD=3m loadtest/chat.js
//
// Env: KEY (API key, required), URL (default http://localhost:8080), MODEL,
//      RATE (req/s at plateau, default 3), HOLD (plateau length, default 3m),
//      MAX_TOKENS (default 64), OUT (summary JSON path).
import http from 'k6/http';
import { check } from 'k6';
import { Trend, Rate } from 'k6/metrics';

const URL = __ENV.URL || 'http://localhost:8080';
const MODEL = __ENV.MODEL || 'qwen2.5-0.5b-instruct';
const RATE = Number(__ENV.RATE || 3);
const HOLD = __ENV.HOLD || '3m';
const MAX_TOKENS = Number(__ENV.MAX_TOKENS || 64);

export const options = {
  discardResponseBodies: false,
  scenarios: {
    chat: {
      executor: 'ramping-arrival-rate',
      startRate: 1,
      timeUnit: '1s',
      preAllocatedVUs: 30,
      maxVUs: 120, // concurrency cap: if exceeded, k6 reports dropped_iterations
      stages: [
        { target: RATE, duration: '30s' }, // ramp
        { target: RATE, duration: HOLD },  // plateau
        { target: 0, duration: '10s' },
      ],
    },
  },
  thresholds: {
    http_req_failed: ['rate<0.01'],
    'http_req_duration{expected_response:true}': ['p(95)<20000'],
  },
};

// Varied prompts so llama.cpp's prompt cache doesn't make every request a near-repeat.
const topics = ['Kubernetes HPA', 'TCP slow start', 'B-trees', 'Bloom filters', 'consistent hashing',
  'Raft leader election', 'TLS handshakes', 'garbage collection', 'CPU caches', 'DNS resolution',
  'idempotency keys', 'circuit breakers', 'backpressure', 'vector clocks', 'write-ahead logs'];
const asks = ['Explain %s in two sentences.', 'Give one common pitfall of %s.',
  'How would you monitor %s in production?', 'Summarise %s for a new engineer.'];

const completionTokens = new Trend('completion_tokens');
const budgetRefused = new Rate('budget_refused');

export default function () {
  const topic = topics[Math.floor(Math.random() * topics.length)];
  const ask = asks[Math.floor(Math.random() * asks.length)].replace('%s', topic);
  const res = http.post(`${URL}/v1/chat/completions`, JSON.stringify({
    model: MODEL,
    temperature: 0.7, // non-zero: the gateway cache is bypassed, every request hits the model
    max_tokens: MAX_TOKENS,
    messages: [{ role: 'user', content: ask }],
  }), {
    headers: { Authorization: `Bearer ${__ENV.KEY}`, 'Content-Type': 'application/json' },
    timeout: '180s',
    tags: { name: 'chat_completions' },
  });
  budgetRefused.add(res.status === 429);
  const ok = check(res, { 'status 200': (r) => r.status === 200 });
  if (ok) {
    const usage = res.json('usage');
    if (usage) completionTokens.add(usage.completion_tokens);
  }
}

export function handleSummary(data) {
  const m = data.metrics;
  const d = m['http_req_duration{expected_response:true}'] || m.http_req_duration;
  const v = (x, k) => (x && x.values && x.values[k] !== undefined ? x.values[k] : NaN);
  const line = [
    `requests=${v(m.http_reqs, 'count')}`,
    `rate=${v(m.http_reqs, 'rate').toFixed(2)}/s`,
    `failed=${(v(m.http_req_failed, 'rate') * 100).toFixed(2)}%`,
    `dropped=${v(m.dropped_iterations, 'count') || 0}`,
    `p50=${(v(d, 'med') / 1000).toFixed(2)}s`,
    `p95=${(v(d, 'p(95)') / 1000).toFixed(2)}s`,
    `max=${(v(d, 'max') / 1000).toFixed(2)}s`,
    `avg_completion_tokens=${v(m.completion_tokens, 'avg').toFixed(1)}`,
  ].join(' ');
  const out = { stdout: `\n[k6] ${line}\n` };
  if (__ENV.OUT) out[__ENV.OUT] = JSON.stringify({ rate_target: RATE, hold: HOLD, model: MODEL, metrics: m }, null, 1);
  return out;
}
