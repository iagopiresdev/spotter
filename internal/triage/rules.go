package triage

import "strings"

// DefaultRules returns the shipped rule table. Rules are ordered by evidence
// authority: typed integration signals first, contextual text matches next,
// and generic HTTP or timeout fallbacks last.
func DefaultRules() []Rule {
	rules := profileRules()
	rules = append(rules, paymentRules()...)
	rules = append(rules, checkoutStateRules()...)
	rules = append(rules, browserRules()...)
	rules = append(rules, captchaRules()...)
	rules = append(rules, transportRules()...)
	rules = append(rules, stockAndParserRules()...)
	rules = append(rules, fallbackRules()...)
	return rules
}

func paymentRules() []Rule {
	return []Rule{
		{
			Name:       "payment_gift_card_zero_balance",
			Bucket:     "payment_gift_card_zero_balance",
			Confidence: 0.99,
			Match: func(ev Evidence) bool {
				return isOneOf(normalize(ev.PaymentDeclineCode),
					"gift_card_zero",
					"insufficient_gift_card_balance",
					"gift_card_insufficient_funds",
				)
			},
			Rationale: "gift-card balance was zero or insufficient",
		},
		{
			Name:       "three_ds_payment_code",
			Bucket:     "three_ds_challenge",
			Confidence: 0.99,
			Match: func(ev Evidence) bool {
				return normalize(ev.PaymentDeclineCode) == "authentication_required"
			},
			Rationale: "payment processor requires 3DS authentication",
		},
		{
			Name:       "payment_declined_known_code",
			Bucket:     "payment_declined",
			Confidence: 0.97,
			Match: func(ev Evidence) bool {
				return isOneOf(normalize(ev.PaymentDeclineCode),
					"card_declined",
					"card_velocity_exceeded",
					"insufficient_funds",
					"do_not_honor",
					"card_not_supported",
					"avs_failure",
					"expired_card",
					"fraudulent",
					"incorrect_address",
					"incorrect_cvc",
					"incorrect_number",
					"incorrect_zip",
					"invalid_account",
					"invalid_cvc",
					"invalid_expiry_month",
					"invalid_expiry_year",
					"invalid_number",
					"lost_card",
					"not_permitted",
					"pickup_card",
					"restricted_card",
					"stolen_card",
					"transaction_not_allowed",
					"generic_decline",
				)
			},
			Rationale: "payment processor returned a recognized decline code",
		},
		{
			Name:       "payment_code_requires_distinct_policy",
			Bucket:     "unclassified",
			Confidence: 0,
			Match: func(ev Evidence) bool {
				return isOneOf(normalize(ev.PaymentDeclineCode),
					"duplicate_transaction",
					"issuer_not_available",
					"processing_error",
					"reenter_transaction",
					"try_again_later",
				)
			},
			Rationale: "payment failure needs a retry or idempotency policy before automatic classification",
		},
		{
			Name:       "payment_code_unrecognized",
			Bucket:     "unclassified",
			Confidence: 0,
			Match: func(ev Evidence) bool {
				return strings.TrimSpace(ev.PaymentDeclineCode) != ""
			},
			Rationale: "payment processor returned an unrecognized code",
		},
	}
}

func captchaRules() []Rule {
	return []Rule{
		{
			Name:       "captcha_wall_akamai",
			Bucket:     "captcha_wall_akamai",
			Confidence: 0.97,
			Match: func(ev Evidence) bool {
				return (ev.DOMSnapshotContainsCaptcha && isAkamaiProvider(ev.CaptchaProvider)) ||
					hasAkamaiSignature(ev)
			},
			Rationale: "evidence identifies an Akamai challenge",
		},
		{
			Name:       "captcha_wall_shape",
			Bucket:     "captcha_wall_shape",
			Confidence: 0.97,
			Match: func(ev Evidence) bool {
				return (ev.DOMSnapshotContainsCaptcha && isShapeProvider(ev.CaptchaProvider)) ||
					hasShapeSignature(ev)
			},
			Rationale: "evidence identifies an F5 Shape challenge",
		},
		{
			Name:       "captcha_provider_unsupported",
			Bucket:     "unclassified",
			Confidence: 0,
			Match: func(ev Evidence) bool {
				provider := normalize(ev.CaptchaProvider)
				return (ev.DOMSnapshotContainsCaptcha && provider != "") ||
					hasUnsupportedDefenseSignature(ev)
			},
			Rationale: "challenge vendor is outside the supported taxonomy",
		},
		{
			Name:       "captcha_vendor_unknown",
			Bucket:     "unclassified",
			Confidence: 0,
			Match: func(ev Evidence) bool {
				return ev.DOMSnapshotContainsCaptcha
			},
			Rationale: "challenge evidence does not identify a supported vendor",
		},
	}
}

func transportRules() []Rule {
	return []Rule{
		{
			Name:       "proxy_ban_subnet",
			Bucket:     "proxy_ban_subnet",
			Confidence: 0.9,
			Match:      isProxyFailure,
			Rationale:  "proxy-specific evidence identifies a failed or blocked exit",
		},
		{
			Name:       "network_partition",
			Bucket:     "network_partition",
			Confidence: 0.9,
			Match:      isNetworkFailure,
			Rationale:  "transport evidence identifies a network path failure",
		},
	}
}

func checkoutStateRules() []Rule {
	return []Rule{
		{
			Name:       "account_flagged",
			Bucket:     "account_flagged",
			Confidence: 0.92,
			Match:      isAccountFlagged,
			Rationale:  "retailer restricted the checkout account",
		},
		{
			Name:       "shipping_address_rejected",
			Bucket:     "shipping_address_rejected",
			Confidence: 0.92,
			Match:      isShippingAddressRejected,
			Rationale:  "retailer or address service rejected the shipping payload",
		},
		{
			Name:       "session_expired",
			Bucket:     "session_expired",
			Confidence: 0.9,
			Match:      isSessionExpired,
			Rationale:  "browser session is no longer authenticated",
		},
		{
			Name:       "three_ds_challenge",
			Bucket:     "three_ds_challenge",
			Confidence: 0.92,
			Match:      isThreeDSChallenge,
			Rationale:  "payment stack raised a 3DS challenge",
		},
		{
			Name:       "otp_gate",
			Bucket:     "otp_gate",
			Confidence: 0.9,
			Match:      isOTPGate,
			Rationale:  "retailer prompted for a one-time verification code",
		},
	}
}

func browserRules() []Rule {
	return []Rule{
		{
			Name:       "iframe_load_failed",
			Bucket:     "iframe_load_failed",
			Confidence: 0.9,
			Match:      isIframeFailure,
			Rationale:  "required iframe failed to load or detached",
		},
		{
			Name:       "dom_hydration_race",
			Bucket:     "dom_hydration_race",
			Confidence: 0.88,
			Match:      isDOMHydrationRace,
			Rationale:  "browser action collided with a DOM replacement",
		},
	}
}

func stockAndParserRules() []Rule {
	return []Rule{
		{
			Name:       "ambiguous_stale_stock_observation",
			Bucket:     "unclassified",
			Confidence: 0,
			Match:      isAmbiguousStaleStockObservation,
			Rationale:  "conflicting cache and control observations require triage",
		},
		{
			Name:       "stock_flip_lost_race",
			Bucket:     "stock_flip_lost_race",
			Confidence: 0.9,
			Match:      isStockFlip,
			Rationale:  "cart or product page reported lost availability",
		},
		{
			Name:       "parser_regression",
			Bucket:     "parser_regression",
			Confidence: 0.85,
			Match:      isParserRegression,
			Rationale:  "validated parser evidence indicates an upstream shape change",
		},
	}
}

func profileRules() []Rule {
	return []Rule{
		{
			Name:       "profile_velocity",
			Bucket:     "profile_velocity_hit",
			Confidence: 1,
			Match: func(ev Evidence) bool {
				return ev.ProfileVelocityHit
			},
			Rationale: "profile hit the checkout velocity constraint",
		},
	}
}

func fallbackRules() []Rule {
	return []Rule{
		{
			Name:       "retailer_403",
			Bucket:     "retailer_403",
			Confidence: 0.95,
			Match: func(ev Evidence) bool {
				return ev.HTTPStatus == 403
			},
			Rationale: "retailer returned 403 without stronger evidence",
		},
		{
			Name:       "retailer_418",
			Bucket:     "retailer_418",
			Confidence: 0.95,
			Match: func(ev Evidence) bool {
				return ev.HTTPStatus == 418
			},
			Rationale: "retailer returned its 418 automation sentinel",
		},
		{
			Name:       "retailer_429",
			Bucket:     "retailer_429",
			Confidence: 0.98,
			Match: func(ev Evidence) bool {
				return ev.HTTPStatus == 429
			},
			Rationale: "retailer rate-limited the request",
		},
		{
			Name:       "retailer_5xx",
			Bucket:     "retailer_5xx",
			Confidence: 0.9,
			Match: func(ev Evidence) bool {
				return ev.HTTPStatus >= 500 && ev.HTTPStatus < 600
			},
			Rationale: "retailer returned a server-side error",
		},
		{
			Name:       "playwright_timeout",
			Bucket:     "playwright_timeout",
			Confidence: 0.85,
			Match: func(ev Evidence) bool {
				return containsAny(normalize(ev.ErrorMessage), "timeout", "timed out") &&
					strings.TrimSpace(ev.PlaywrightStep) != ""
			},
			Rationale: "Playwright operation exceeded its timeout",
		},
	}
}
