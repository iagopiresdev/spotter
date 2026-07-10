# Failure Taxonomy

This document records the offline quality of Spotter's deterministic failure classifier. It does not claim production checkout accuracy. Spotter has not yet collected a real Target checkout-failure corpus.

## Current Version

Classifier: `v1.1.0`

The classifier applies evidence in authority order:

1. Typed profile-velocity rejection state.
2. Known payment-processor decline codes.
3. Account, address, session, authentication, and browser-lifecycle evidence.
4. Active supported challenge evidence, with unsupported vendors left unclassified.
5. Proxy and network transport signatures.
6. Stock and parser evidence.
7. Generic HTTP-status and Playwright-timeout fallbacks.

Unknown payment codes, known retryable processor errors without a dedicated policy, unsupported challenge vendors, and conflicting observations remain `unclassified`. They are not forced into a nearby known bucket.

## Evaluation Status

| Set | Evaluated cases | Purpose | v1.0.0 | v1.1.0 |
|---|---:|---|---:|---:|
| `eval.json` | 45 | Co-authored specification cases | 1.000 | 1.000 |
| `eval-heldout.json` | 134 | Frozen synthetic adversarial regression cases | 0.664 | 1.000 |

The 134-case set was independent of `v1.0.0`, then used to diagnose and develop `v1.1.0`. Its `v1.1.0` result is therefore a frozen regression result, not fresh out-of-sample evidence. A future classifier release needs a new unseen set or, preferably, redacted real attempt evidence before making a generalization claim.

The release gate reports exact primary-label accuracy separately from known-bucket micro precision and recall. A forced known label for an `unclassified` case lowers precision; dropping a known failure into `unclassified` lowers recall. Explicitly recorded alternate labels are reported separately and do not inflate those metrics. Buckets with at least five expected or predicted cases must meet precision `>= 0.90`; buckets with at least five expected cases must meet recall `>= 0.80`.

## v1.1.0 Regression Results

All 134 cases match their primary labels. Exact primary-label accuracy and accepted-label accuracy are both `1.000`, with zero known failures incorrectly dropped into `unclassified`.

| Bucket | Support | Predicted | Precision | Recall |
|---|---:|---:|---:|---:|
| `account_flagged` | 3 | 3 | 1.00 | 1.00 |
| `captcha_wall_akamai` | 10 | 10 | 1.00 | 1.00 |
| `captcha_wall_shape` | 6 | 6 | 1.00 | 1.00 |
| `dom_hydration_race` | 6 | 6 | 1.00 | 1.00 |
| `iframe_load_failed` | 4 | 4 | 1.00 | 1.00 |
| `network_partition` | 5 | 5 | 1.00 | 1.00 |
| `otp_gate` | 3 | 3 | 1.00 | 1.00 |
| `parser_regression` | 4 | 4 | 1.00 | 1.00 |
| `payment_declined` | 11 | 11 | 1.00 | 1.00 |
| `payment_gift_card_zero_balance` | 2 | 2 | 1.00 | 1.00 |
| `playwright_timeout` | 2 | 2 | 1.00 | 1.00 |
| `profile_velocity_hit` | 9 | 9 | 1.00 | 1.00 |
| `proxy_ban_subnet` | 5 | 5 | 1.00 | 1.00 |
| `retailer_403` | 6 | 6 | 1.00 | 1.00 |
| `retailer_418` | 1 | 1 | 1.00 | 1.00 |
| `retailer_429` | 3 | 3 | 1.00 | 1.00 |
| `retailer_5xx` | 3 | 3 | 1.00 | 1.00 |
| `session_expired` | 5 | 5 | 1.00 | 1.00 |
| `shipping_address_rejected` | 9 | 9 | 1.00 | 1.00 |
| `stock_flip_lost_race` | 5 | 5 | 1.00 | 1.00 |
| `three_ds_challenge` | 5 | 5 | 1.00 | 1.00 |
| `unclassified` | 27 | 27 | 1.00 | 1.00 |

These results measure only the frozen synthetic corpus. They do not close the real-signature or production-accuracy criteria below.

## Unclassified Promotion

The intended promotion flow is deliberately human-controlled:

1. A failure with no supported deterministic rule is stored with bucket `unclassified` and complete redacted evidence.
2. An advisory classifier may write a proposed bucket to `classifier_suggestions`. That suggestion cannot drive retry policy.
3. The operator reviews the evidence and decides whether the signature belongs to an existing bucket or requires a new one.
4. Promotion is audit-logged, then a deterministic rule and regression case are added in a later classifier version.

The database tables for this flow exist. The `spotter-cli triage promote` command is not implemented yet, so no production promotion walkthrough can be claimed.

## Open Criteria

- The implementation-plan requirement for at least 100 real failure signatures remains open. Current cases are synthetic.
- Daily `unclassified` share and week-over-week shrinkage cannot be measured before checkout attempts exist.
- Per-bucket results below five cases are descriptive only.
- Every new classifier version needs an evaluation set that its rule author has not inspected.
