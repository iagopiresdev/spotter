import { strict as assert } from "node:assert";
import { readFileSync } from "node:fs";
import test from "node:test";

import { SpotterEvent } from "../../ts/events/schema.js";

const httpProductURLCases = JSON.parse(
  readFileSync(new URL("./http-product-url-cases.json", import.meta.url), "utf8"),
) as { valid: string[]; invalid: string[] };

const envelope = {
  event_id: "550e8400-e29b-41d4-a716-446655440000",
  ts_ms: 1,
  trace_id: "trace-schema-test",
};

test("action events require a nonempty idempotency key", () => {
  const events = [
    {
      ...envelope,
      idempotency_key: null,
      type: "checkout-attempt-started",
      attempt_id: 1,
      retailer: "target",
      external_sku: "sku",
      profile_id: 1,
      proxy_id: 1,
      dry_run: true,
    },
    {
      ...envelope,
      idempotency_key: null,
      type: "checkout-attempt-succeeded",
      attempt_id: 1,
      order_id: 1,
      retailer: "target",
      external_sku: "sku",
      qty: 1,
      total_usd: 24.99,
      payment_method: "gift_card",
    },
    {
      ...envelope,
      idempotency_key: null,
      type: "checkout-attempt-failed",
      attempt_id: 1,
      retailer: "target",
      external_sku: "sku",
      bucket_slug: "retailer_429",
      classifier_version: "v1",
      classifier_confidence: 1,
      remediation_action: "rotate_proxy",
    },
    {
      ...envelope,
      idempotency_key: null,
      type: "retry-scheduled",
      attempt_id: 1,
      bucket_slug: "retailer_429",
      next_attempt_at_ms: 2,
      escalation_action: "none",
    },
  ];

  for (const event of events) {
    assert.equal(SpotterEvent.safeParse(event).success, false, event.type);
  }
});

test("drop URLs use the constrained HTTP product URL contract", () => {
  const event = {
    ...envelope,
    idempotency_key: null,
    type: "drop-detected",
    retailer: "target",
    external_sku: null,
    url: "https://example.com/products/item?id=1",
    price_usd: null,
    source: "manual",
    source_confidence: 1,
  };
  for (const validURL of httpProductURLCases.valid) {
    assert.equal(SpotterEvent.safeParse({ ...event, url: validURL }).success, true, validURL);
  }

  for (const invalidURL of httpProductURLCases.invalid) {
    assert.equal(SpotterEvent.safeParse({ ...event, url: invalidURL }).success, false, invalidURL);
  }
});

test("Pokemon Center US is a canonical retailer", () => {
  const event = {
    ...envelope,
    idempotency_key: "pokemoncenter-transition-1",
    type: "stock-transition",
    retailer: "pokemoncenter_us",
    external_sku: "10-10377-109",
    from: "out_of_stock",
    to: "in_stock",
    price_usd: 26.94,
    proxy_id: null,
    observation_id: 1,
  };
  assert.equal(SpotterEvent.safeParse(event).success, true);
});

test("price availability is a canonical actionable event", () => {
  const event = {
    ...envelope,
    idempotency_key: "pokemoncenter-price-available-1",
    type: "price-available",
    retailer: "pokemoncenter_us",
    external_sku: "10-10377-109",
    price_usd: 26.94,
    observation_id: 2,
  };
  assert.equal(SpotterEvent.safeParse(event).success, true);
  assert.equal(SpotterEvent.safeParse({ ...event, price_usd: -1 }).success, false);
});
