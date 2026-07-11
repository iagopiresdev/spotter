// Canonical event contract for spotter.
//
// This file is the ONLY source of truth for event shapes across the whole
// service. Go structs in pkg/events/ are generated from this file via
// scripts/codegen-events.ts; hand-edits to the Go side are drift and will be
// overwritten on the next codegen run.
//
// Every event on the durable outbox (`event_log` table) is one of these
// shapes. `type` is the routing discriminator; consumers subscribe by type.
//
// Invariants (also enforced at the DB layer):
//   - `idempotency_key` is REQUIRED on any event that could cause a
//     non-idempotent downstream action (checkout attempts, purchases).
//   - `trace_id` is REQUIRED on every event; it lets us stitch together a
//     Go tracker -> outbox -> Node checkout -> Python vision timeline.
//   - `ts_ms` is Unix epoch milliseconds; the DB stores TIMESTAMPTZ but the
//     wire format is numeric to keep cross-language rounding predictable.

import { z } from "zod";

// ---------------------------------------------------------------------------
// Enums
// ---------------------------------------------------------------------------

export const RetailerSlug = z.enum([
  "target",
  // Monitor-only targets. Added here so the tracker can publish events for
  // retailers without a checkout worker. New entries require a corresponding
  // docs/retailers/<slug>.md posture doc per AGENTS.md.
  "walmart",
  "bestbuy",
  "gamestop",
  "samsclub",
  "amazon",
  "pokemoncenter_us",
  "pokemoncenter_jp",
  "rakuten",
  "yodobashi",
]);
export type RetailerSlug = z.infer<typeof RetailerSlug>;

export const StockStatus = z.enum(["in_stock", "out_of_stock", "preorder", "unknown"]);
export type StockStatus = z.infer<typeof StockStatus>;

export const SignalSource = z.enum(["twitter", "discord", "reddit", "manual"]);
export type SignalSource = z.infer<typeof SignalSource>;

const HTTPProductURLPattern =
  /^[Hh][Tt][Tt][Pp][Ss]?:\/\/((?:[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?\.)*[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?)(?::([0-9]{1,5}))?(?:[/?#](?:[\x21-\x24\x26-\x5b\x5d-\x7e]|%[0-9A-Fa-f]{2})*)?$/;

function hasValidHTTPProductAuthority(value: string): boolean {
  const match = HTTPProductURLPattern.exec(value);
  const hostname = match?.[1];
  const port = match?.[2];
  if (hostname === undefined) {
    return false;
  }

  if (
    hostname.length > 253 ||
    (hostname.toLowerCase() !== "localhost" && !hostname.includes("."))
  ) {
    return false;
  }

  const terminalLabel = hostname.slice(hostname.lastIndexOf(".") + 1);
  if (!/[a-z]/i.test(terminalLabel)) {
    return false;
  }
  if (port === undefined) {
    return true;
  }
  const portNumber = Number.parseInt(port, 10);
  return portNumber >= 1 && portNumber <= 65_535;
}

const HTTPProductURL = z
  .string()
  .regex(HTTPProductURLPattern)
  .refine(hasValidHTTPProductAuthority, "URL hostname or port is invalid");

export const EventType = z.enum([
  "drop-detected",
  "stock-transition",
  "price-drop",
  "price-available",
  "checkout-attempt-started",
  "checkout-attempt-succeeded",
  "checkout-attempt-failed",
  "retailer-auto-disabled",
  "captcha-kill-switch-tripped",
  "retry-scheduled",
]);
export type EventType = z.infer<typeof EventType>;

// ---------------------------------------------------------------------------
// Common envelope
// ---------------------------------------------------------------------------

const Envelope = z
  .object({
    event_id: z.string().uuid(),
    ts_ms: z.number().int().nonnegative(),
    trace_id: z.string().min(1),
    idempotency_key: z.string().min(1).nullable(),
  })
  .strict();

const RequiredIdempotencyKey = z.string().min(1);

// ---------------------------------------------------------------------------
// Payloads
// ---------------------------------------------------------------------------

const DropDetected = Envelope.extend({
  type: z.literal("drop-detected"),
  retailer: RetailerSlug,
  external_sku: z.string().min(1).nullable(),
  url: HTTPProductURL,
  price_usd: z.number().nonnegative().nullable(),
  source: SignalSource,
  source_confidence: z.number().min(0).max(1),
});

const StockTransition = Envelope.extend({
  type: z.literal("stock-transition"),
  retailer: RetailerSlug,
  external_sku: z.string().min(1),
  from: StockStatus,
  to: StockStatus,
  price_usd: z.number().nonnegative().nullable(),
  proxy_id: z.number().int().positive().nullable(),
  observation_id: z.number().int().positive(),
});

const PriceDrop = Envelope.extend({
  type: z.literal("price-drop"),
  retailer: RetailerSlug,
  external_sku: z.string().min(1),
  from_price_usd: z.number().nonnegative(),
  to_price_usd: z.number().nonnegative(),
  observation_id: z.number().int().positive(),
});

const PriceAvailable = Envelope.extend({
  type: z.literal("price-available"),
  retailer: RetailerSlug,
  external_sku: z.string().min(1),
  price_usd: z.number().nonnegative(),
  observation_id: z.number().int().positive(),
});

const CheckoutAttemptStarted = Envelope.extend({
  idempotency_key: RequiredIdempotencyKey,
  type: z.literal("checkout-attempt-started"),
  attempt_id: z.number().int().positive(),
  retailer: RetailerSlug,
  external_sku: z.string().min(1),
  profile_id: z.number().int().positive(),
  proxy_id: z.number().int().positive(),
  dry_run: z.boolean(),
});

const CheckoutAttemptSucceeded = Envelope.extend({
  idempotency_key: RequiredIdempotencyKey,
  type: z.literal("checkout-attempt-succeeded"),
  attempt_id: z.number().int().positive(),
  order_id: z.number().int().positive(),
  retailer: RetailerSlug,
  external_sku: z.string().min(1),
  qty: z.number().int().positive(),
  total_usd: z.number().nonnegative(),
  payment_method: z.enum(["gift_card", "prepaid_debit", "real_card"]),
});

const CheckoutAttemptFailed = Envelope.extend({
  idempotency_key: RequiredIdempotencyKey,
  type: z.literal("checkout-attempt-failed"),
  attempt_id: z.number().int().positive(),
  retailer: RetailerSlug,
  external_sku: z.string().min(1),
  bucket_slug: z.string().min(1),
  classifier_version: z.string().min(1),
  classifier_confidence: z.number().min(0).max(1),
  remediation_action: z
    .enum([
      "rotate_proxy",
      "rotate_profile",
      "switch_provider_zone",
      "disable_sku_temp",
      "page_operator",
      "none",
    ])
    .nullable(),
});

const RetailerAutoDisabled = Envelope.extend({
  type: z.literal("retailer-auto-disabled"),
  retailer: RetailerSlug,
  reason: z.string().min(1),
  cooldown_s: z.number().int().nonnegative(),
});

const CaptchaKillSwitchTripped = Envelope.extend({
  type: z.literal("captcha-kill-switch-tripped"),
  retailer: RetailerSlug,
  success_rate_pct: z.number().min(0).max(100),
  window_hours: z.number().int().positive(),
});

const RetryScheduled = Envelope.extend({
  idempotency_key: RequiredIdempotencyKey,
  type: z.literal("retry-scheduled"),
  attempt_id: z.number().int().positive(),
  bucket_slug: z.string().min(1),
  next_attempt_at_ms: z.number().int().positive(),
  escalation_action: z
    .enum([
      "rotate_proxy",
      "rotate_profile",
      "switch_provider_zone",
      "disable_sku_temp",
      "page_operator",
      "none",
    ])
    .nullable(),
});

// ---------------------------------------------------------------------------
// Discriminated union
// ---------------------------------------------------------------------------

export const SpotterEvent = z.discriminatedUnion("type", [
  DropDetected,
  StockTransition,
  PriceDrop,
  PriceAvailable,
  CheckoutAttemptStarted,
  CheckoutAttemptSucceeded,
  CheckoutAttemptFailed,
  RetailerAutoDisabled,
  CaptchaKillSwitchTripped,
  RetryScheduled,
]);
export type SpotterEvent = z.infer<typeof SpotterEvent>;

export const EVENT_SCHEMAS = {
  "drop-detected": DropDetected,
  "stock-transition": StockTransition,
  "price-drop": PriceDrop,
  "price-available": PriceAvailable,
  "checkout-attempt-started": CheckoutAttemptStarted,
  "checkout-attempt-succeeded": CheckoutAttemptSucceeded,
  "checkout-attempt-failed": CheckoutAttemptFailed,
  "retailer-auto-disabled": RetailerAutoDisabled,
  "captcha-kill-switch-tripped": CaptchaKillSwitchTripped,
  "retry-scheduled": RetryScheduled,
} as const;
