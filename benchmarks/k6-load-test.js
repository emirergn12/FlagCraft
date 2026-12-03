import http from "k6/http";
import { check, sleep } from "k6";
import { Trend } from "k6/metrics";

const BASE_URL = __ENV.FLAGCRAFT_URL || "http://localhost:8080";
const TENANT_ID = __ENV.TENANT_ID || "default-tenant";
const ENV_ID = __ENV.ENV_ID || "production";

const evalEngineDurationNs = new Trend("flagcraft_eval_engine_ns", false);

export const options = {
  stages: [
    { duration: "10s", target: 25 },  // Ramp up
    { duration: "30s", target: 100 }, // Sustained load
    { duration: "10s", target: 0 },   // Ramp down
  ],
  thresholds: {
    http_req_failed: ["rate<0.01"],
    http_req_duration: ["p(95)<10", "p(99)<25"],
  },
};

export function setup() {
  const flagPayload = JSON.stringify({
    tenant_id: TENANT_ID,
    environment_id: ENV_ID,
    key: "k6-checkout-v2",
    name: "K6 Benchmark Flag",
    type: "BOOLEAN",
    enabled: true,
    rollout_percentage: 25,
    rollout_attribute: "userId",
    default_value: false,
    rules: [
      {
        id: "vip-rule",
        order: 1,
        attribute: "role",
        operator: "IN",
        values: ["vip", "admin"],
        serve_value: true,
        enabled: true,
      },
    ],
  });

  const params = { headers: { "Content-Type": "application/json" } };
  const res = http.post(
    `${BASE_URL}/api/v1/flags?tenant_id=${TENANT_ID}&env=${ENV_ID}`,
    flagPayload,
    params
  );

  // 201 Created or 409 Conflict (already exists) are both valid
  check(res, {
    "setup flag ready": (r) => r.status === 201 || r.status === 409,
  });
}

const countries = ["TR", "US", "DE", "GB", "FR"];
const roles = ["member", "member", "member", "vip"];

export default function () {
  const userIdx = Math.floor(Math.random() * 100000);
  const payload = JSON.stringify({
    user_id: `user-${userIdx}`,
    country: countries[userIdx % countries.length],
    role: roles[userIdx % roles.length],
    ip: `10.0.${userIdx % 255}.${(userIdx * 7) % 255}`,
  });

  const res = http.post(
    `${BASE_URL}/api/v1/evaluate/k6-checkout-v2?tenant_id=${TENANT_ID}&env=${ENV_ID}`,
    payload,
    { headers: { "Content-Type": "application/json" } }
  );

  const ok = check(res, {
    "status is 200": (r) => r.status === 200,
    "has flag_key": (r) => r.json("flag_key") === "k6-checkout-v2",
  });

  if (ok) {
    const ns = res.json("evaluation_duration_ns");
    if (typeof ns === "number") {
      evalEngineDurationNs.add(ns);
    }
  }

  sleep(0.01);
}
