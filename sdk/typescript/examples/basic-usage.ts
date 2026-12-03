import { FlagCraftClient } from "../src";

async function main() {
  const client = new FlagCraftClient({
    baseUrl: process.env.FLAGCRAFT_URL ?? "http://localhost:8080",
    tenantId: process.env.FLAGCRAFT_TENANT ?? "default-tenant",
    environmentId: process.env.FLAGCRAFT_ENV ?? "production",
    // Offline-first fallback flags in case control plane is temporarily unreachable
    bootstrapFlags: [
      {
        key: "new-checkout-v2",
        type: "BOOLEAN",
        enabled: true,
        rollout_percentage: 25,
        rollout_attribute: "userId",
        default_value: false,
        rules: [
          {
            id: "vip-users",
            order: 1,
            attribute: "role",
            operator: "IN",
            values: ["vip", "admin"],
            serve_value: true,
            enabled: true,
          },
        ],
      },
    ],
    defaultValues: {
      "new-checkout-v2": false,
      "search-rerank": false,
    },
    onError: (err) => {
      console.warn("[FlagCraft SDK] Non-fatal sync warning:", err.message);
    },
  });

  // Listen for live SSE updates and autonomous rollbacks
  client.onFlagChange((event) => {
    console.log(`[FlagCraft Event] ${event.type} -> ${event.flag_key ?? "ALL"} (${event.reason ?? ""})`);
  });

  // Connect to /api/v1/stream and sync initial state (never throws when offline)
  await client.init();

  const userContext = {
    userId: "user-1029",
    country: "TR",
    role: "vip",
    ip: "10.0.1.25",
  };

  // Microsecond in-memory evaluation (0 network overhead)
  if (client.isFeatureEnabled("new-checkout-v2", userContext)) {
    console.log("Serving New Checkout V2 flow for user:", userContext.userId);
  } else {
    console.log("Serving Legacy Checkout flow for user:", userContext.userId);
  }

  client.close();
}

if (require.main === module) {
  void main();
}
