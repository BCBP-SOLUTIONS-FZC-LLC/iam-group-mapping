// k6 load test for group-mapping-jit-config.
//
// Exercises the two paths that carry real traffic: GM-I1 (login-time group
// resolution — the hot path, one call per SSO login) and the GM-1 admin
// read, with a trickle of GM-2 full-replacement writes to keep the cache
// invalidation and advisory-lock paths busy. Thresholds encode SLO-1
// (GM-I1 p99 < 100 ms) and a < 1% error budget.
//
// Run against a local stack (see test/load/README.md):
//   docker run --rm -i -e BASE_URL=http://host.docker.internal:8085 \
//     grafana/k6 run - < test/load/k6-group-mapping.js
//
// Knobs: BASE_URL, TENANTS (distinct tenants seeded), GROUPS_PER_TENANT,
// RATE (GM-I1 requests/s at plateau), DURATION.

import http from 'k6/http';
import { check } from 'k6';
import { uuidv4 } from 'https://jslib.k6.io/k6-utils/1.4.0/index.js';

const BASE_URL = __ENV.BASE_URL || 'http://localhost:8085';
const TENANTS = parseInt(__ENV.TENANTS || '20', 10);
const GROUPS_PER_TENANT = parseInt(__ENV.GROUPS_PER_TENANT || '50', 10);
const RATE = parseInt(__ENV.RATE || '200', 10);
const DURATION = __ENV.DURATION || '2m';

export const options = {
  scenarios: {
    login_resolution: {
      executor: 'ramping-arrival-rate',
      exec: 'resolve',
      startRate: Math.ceil(RATE / 10),
      timeUnit: '1s',
      preAllocatedVUs: 50,
      maxVUs: 400,
      stages: [
        { target: RATE, duration: '30s' },
        { target: RATE, duration: DURATION },
        { target: 0, duration: '10s' },
      ],
    },
    admin_reads: {
      executor: 'constant-arrival-rate',
      exec: 'adminRead',
      rate: Math.max(1, Math.ceil(RATE / 20)),
      timeUnit: '1s',
      duration: DURATION,
      startTime: '30s',
      preAllocatedVUs: 10,
    },
    admin_writes: {
      executor: 'constant-arrival-rate',
      exec: 'adminWrite',
      rate: 1,
      timeUnit: '1s',
      duration: DURATION,
      startTime: '30s',
      preAllocatedVUs: 5,
    },
  },
  thresholds: {
    'http_req_duration{scenario:login_resolution}': ['p(95)<50', 'p(99)<100'],
    'http_req_failed{scenario:login_resolution}': ['rate<0.01'],
    'http_req_failed{scenario:admin_reads}': ['rate<0.01'],
    // 409 mapping_conflict is an expected outcome under concurrent writes.
    'checks{scenario:admin_writes}': ['rate>0.99'],
  },
};

function adminHeaders(tenantID) {
  return {
    'Content-Type': 'application/json',
    'X-Tenant-Id': tenantID,
    'X-User-Id': uuidv4(),
    'X-Tenant-Roles': 'tenant_owner',
  };
}

function mappingsFor(i) {
  const mappings = [];
  for (let g = 0; g < GROUPS_PER_TENANT; g++) {
    mappings.push({ keycloak_group_name: `group-${i}-${g}`, role_code: g % 3 === 0 ? 'approver' : 'reviewer' });
  }
  return mappings;
}

export function setup() {
  const tenants = [];
  for (let i = 0; i < TENANTS; i++) {
    const id = uuidv4();
    const res = http.put(`${BASE_URL}/api/v1/tenants/${id}/group-mappings/department-roles`,
      JSON.stringify({ mappings: mappingsFor(i) }), { headers: adminHeaders(id) });
    if (res.status !== 200) {
      throw new Error(`seeding tenant ${id} failed: ${res.status} ${res.body}`);
    }
    tenants.push(id);
  }
  return { tenants };
}

function pick(arr) {
  return arr[Math.floor(Math.random() * arr.length)];
}

export function resolve(data) {
  const i = Math.floor(Math.random() * data.tenants.length);
  const tenant = data.tenants[i];
  // A realistic token: a handful of mapped groups plus unmapped noise.
  const groups = [];
  for (let k = 0; k < 8; k++) {
    groups.push(`group-${i}-${Math.floor(Math.random() * GROUPS_PER_TENANT)}`);
  }
  groups.push('everyone', 'offline_access', 'uma_authorization');
  const res = http.post(`${BASE_URL}/internal/tenants/${tenant}/group-resolution`,
    JSON.stringify({ groups }), { headers: { 'Content-Type': 'application/json' } });
  check(res, {
    'GM-I1 200': (r) => r.status === 200,
    'GM-I1 resolved roles': (r) => r.status === 200 && r.json('dept_role_mappings').length > 0,
  });
}

export function adminRead(data) {
  const tenant = pick(data.tenants);
  const res = http.get(`${BASE_URL}/api/v1/tenants/${tenant}/group-mappings/department-roles`,
    { headers: adminHeaders(tenant) });
  check(res, { 'GM-1 200': (r) => r.status === 200 });
}

export function adminWrite(data) {
  const i = Math.floor(Math.random() * data.tenants.length);
  const tenant = data.tenants[i];
  const res = http.put(`${BASE_URL}/api/v1/tenants/${tenant}/group-mappings/department-roles`,
    JSON.stringify({ mappings: mappingsFor(i) }), { headers: adminHeaders(tenant) });
  check(res, { 'GM-2 200 or 409': (r) => r.status === 200 || r.status === 409 });
}
