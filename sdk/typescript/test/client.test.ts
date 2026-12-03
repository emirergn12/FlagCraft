import test from "node:test";
import assert from "node:assert/strict";
import {
  FlagCraftClient,
  computeBucket,
  isInRollout,
  murmur3_32,
  Flag,
} from "../src";

test("Murmur3 hash is deterministic and uniformly distributed", () => {
  const h1 = murmur3_32("test-feature-flag:user-12345", 0);
  const h2 = murmur3_32("test-feature-flag:user-12345", 0);
  assert.equal(h1, h2);

  const b1 = computeBucket("test-feature-flag", "user-12345");
  assert.ok(b1 >= 0 && b1 < 100);

  let inBucket = 0;
  const total = 10000;
  for (let i = 0; i < total; i++) {
    const uid = `user-${String(i).padStart(6, "0")}`;
    if (isInRollout("search-algorithm-v2", uid, 25)) {
      inBucket++;
    }
  }
  const actualPct = (inBucket / total) * 100;
  assert.ok(
    Math.abs(actualPct - 25) <= 2.0,
    `Expected ~25% rollout distribution, got ${actualPct.toFixed(2)}%`
  );
});

test("Offline-first mode serves bootstrap flags and defaults when server is unreachable", async () => {
  const warnings: string[] = [];
  const failingFetch: typeof fetch = async () => {
    throw new Error("ECONNREFUSED: FlagCraft server offline");
  };

  const client = new FlagCraftClient({
    baseUrl: "http://127.0.0.1:9999",
    tenantId: "t-offline",
    environmentId: "production",
    streaming: false,
    fetchFn: failingFetch,
    bootstrapFlags: [
      {
        key: "dark-mode",
        type: "BOOLEAN",
        enabled: true,
        rollout_percentage: 0,
        default_value: false,
        rules: [
          {
            id: "r-vip",
            order: 1,
            attribute: "role",
            operator: "IN",
            values: ["vip", "staff"],
            serve_value: true,
            enabled: true,
          },
        ],
      },
    ],
    defaultValues: {
      "fallback-only-flag": true,
    },
    onError: (err) => warnings.push(err.message),
  });

  // init() must resolve cleanly without throwing even when offline
  await client.init();

  assert.equal(warnings.length > 0, true);
  assert.equal(client.isFeatureEnabled("dark-mode", { userId: "u1", role: "vip" }), true);
  assert.equal(client.isFeatureEnabled("dark-mode", { userId: "u2", role: "guest" }), false);
  assert.equal(client.isFeatureEnabled("fallback-only-flag", { userId: "u2" }), true);
  assert.equal(client.isFeatureEnabled("unknown-flag", { userId: "u2" }, false), false);

  // Verify microsecond local evaluation speed (< 1ms per call)
  const start = performance.now();
  for (let i = 0; i < 1000; i++) {
    client.isFeatureEnabled("dark-mode", { userId: `u-${i}`, role: "guest" });
  }
  const elapsedMs = performance.now() - start;
  assert.ok(elapsedMs < 100, `1000 evaluations took too long: ${elapsedMs.toFixed(2)}ms`);

  client.close();
});

test("SSE stream syncs initial flags and applies real-time auto-rollback updates", async () => {
  const encoder = new TextEncoder();
  let controllerRef: ReadableStreamDefaultController<Uint8Array> | null = null;

  const initialFlag: Flag = {
    key: "ai-recommendations",
    type: "BOOLEAN",
    enabled: true,
    rollout_percentage: 100,
    default_value: false,
  };

  const mockFetch: typeof fetch = async (input) => {
    const url = String(input);
    assert.ok(url.includes("/api/v1/stream?tenant_id=t-live&env=production"));

    const stream = new ReadableStream<Uint8Array>({
      start(controller) {
        controllerRef = controller;
        const syncPayload = JSON.stringify({
          type: "INITIAL_SYNC",
          flags: [initialFlag],
          timestamp: new Date().toISOString(),
        });
        controller.enqueue(encoder.encode(`event: sync\ndata: ${syncPayload}\n\n`));
        // Send heartbeat ping comment to ensure parser ignores it cleanly
        controller.enqueue(encoder.encode(`: ping\n\n`));
      },
    });

    return new Response(stream, {
      status: 200,
      headers: { "Content-Type": "text/event-stream" },
    });
  };

  const client = new FlagCraftClient({
    baseUrl: "http://flagcraft.local",
    tenantId: "t-live",
    environmentId: "production",
    fetchFn: mockFetch,
  });

  const receivedEvents: string[] = [];
  client.onFlagChange((ev) => {
    receivedEvents.push(ev.type);
  });

  await client.init(1000);
  assert.equal(client.isReady(), true);
  assert.equal(client.isConnected(), true);
  assert.equal(client.isFeatureEnabled("ai-recommendations", { userId: "user-1" }), true);

  // Push real-time AUTO_ROLLBACK event over the open SSE stream
  assert.ok(controllerRef);
  const rollbackEvent = JSON.stringify({
    type: "AUTO_ROLLBACK",
    tenant_id: "t-live",
    environment_id: "production",
    flag_key: "ai-recommendations",
    reason: "Auto-rolled back due to metric spike",
    flag: {
      ...initialFlag,
      enabled: false,
      rollout_percentage: 0,
    },
    timestamp: new Date().toISOString(),
  });
  (controllerRef as ReadableStreamDefaultController<Uint8Array>).enqueue(
    encoder.encode(`event: flag_update\ndata: ${rollbackEvent}\n\n`)
  );

  // Allow microtask queue to process stream chunk
  await new Promise((r) => setTimeout(r, 30));

  assert.equal(client.isFeatureEnabled("ai-recommendations", { userId: "user-1" }), false);
  assert.deepEqual(receivedEvents, ["INITIAL_SYNC", "AUTO_ROLLBACK"]);

  // Verify snapshot export/import
  const snapshot = client.exportOfflineSnapshot();
  const offlineClient = new FlagCraftClient({
    baseUrl: "http://flagcraft.local",
    tenantId: "t-live",
    environmentId: "production",
    streaming: false,
  });
  offlineClient.importOfflineSnapshot(snapshot);
  assert.equal(offlineClient.isFeatureEnabled("ai-recommendations", { userId: "user-1" }), false);

  client.close();
  offlineClient.close();
});

test("SSE listener automatically reconnects after stream drop", async () => {
  const encoder = new TextEncoder();
  let connectionAttempts = 0;

  const mockFetch: typeof fetch = async () => {
    connectionAttempts++;
    if (connectionAttempts === 1) {
      throw new Error("Temporary network glitch");
    }

    const stream = new ReadableStream<Uint8Array>({
      start(controller) {
        const syncPayload = JSON.stringify({
          type: "INITIAL_SYNC",
          flags: [
            {
              key: "reconnected-flag",
              type: "BOOLEAN",
              enabled: true,
              rollout_percentage: 100,
              default_value: false,
            },
          ],
          timestamp: new Date().toISOString(),
        });
        controller.enqueue(encoder.encode(`event: sync\ndata: ${syncPayload}\n\n`));
      },
    });

    return new Response(stream, {
      status: 200,
      headers: { "Content-Type": "text/event-stream" },
    });
  };

  const client = new FlagCraftClient({
    baseUrl: "http://flagcraft.local",
    tenantId: "t-reconn",
    environmentId: "prod",
    fetchFn: mockFetch,
    reconnectBaseDelayMs: 30,
    reconnectMaxDelayMs: 100,
  });

  await client.init(1000);
  assert.equal(connectionAttempts, 2);
  assert.equal(client.isFeatureEnabled("reconnected-flag", { userId: "u1" }), true);

  client.close();
});
