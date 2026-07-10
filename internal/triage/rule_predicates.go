package triage

import "strings"

func hasAkamaiSignature(ev Evidence) bool {
	text := evidenceText(ev)
	if containsAny(text, "x-akamai", "/_sec/cp_challenge", "ak_bmsc", "ak_js_challenge", "sec-cpt") {
		return true
	}
	return strings.Contains(text, "redsky") &&
		strings.Contains(text, "text/html") &&
		strings.Contains(text, "access denied")
}

func hasShapeSignature(ev Evidence) bool {
	text := evidenceText(ev)
	return containsAny(text,
		"shape_challenge_required",
		"shape_sensor_data",
		"f5 shape",
		"[shape] sdk",
		"_bazadebezolkohpepadr",
	)
}

func hasUnsupportedDefenseSignature(ev Evidence) bool {
	return containsAny(evidenceText(ev),
		"datadome",
		"perimeterx",
		"px-captcha",
		"recaptcha",
		"hcaptcha",
		"kpsdk",
		"kasada",
		"arkose",
		"funcaptcha",
	)
}

func isAkamaiProvider(provider string) bool {
	return strings.Contains(normalize(provider), "akamai")
}

func isShapeProvider(provider string) bool {
	provider = normalize(provider)
	return strings.Contains(provider, "shape") || strings.Contains(provider, "f5")
}

func isProxyFailure(ev Evidence) bool {
	text := evidenceText(ev)
	proxyContext := containsAny(text,
		"proxy:",
		"proxy=",
		"proxyerror",
		"proxy tunnel",
		"proxy endpoint",
		"proxy provider",
		"proxy pool",
		"configured proxy",
		"webshare",
		"bright data",
		"ip reputation",
		"ip range",
		"exit node",
		"statuscode=407",
	)
	proxyFailure := containsAny(text,
		"blocked",
		"blacklisted",
		"banned",
		"asn=",
		"asn:",
		"asn flagged",
		"econnrefused",
		"econnreset",
		"enotfound",
		"403 forbidden",
		"statuscode=407",
		"status 407",
		"http 407",
		"407 proxy authentication required",
	)
	return proxyContext && proxyFailure
}

func isNetworkFailure(ev Evidence) bool {
	return containsAny(evidenceText(ev),
		"etimedout",
		"econnreset",
		"unexpected eof",
		"eof while reading response",
		"socket hang up",
		"write epipe",
		"eproto",
		"tls handshake",
		"getaddrinfo enotfound",
		"connection reset",
		"no route to host",
		"connection refused",
		"network unreachable",
	)
}

func isAccountFlagged(ev Evidence) bool {
	text := evidenceText(ev)
	return containsAny(text,
		"account flagged",
		"account is on hold",
		"account has been flagged",
		"account has been temporarily locked",
		"account session has been flagged",
		"restricted checkout on this account",
		"unable to verify your account",
		"unable to proceed with your order at this time",
		"contact guest services",
	)
}

func isShippingAddressRejected(ev Evidence) bool {
	if hasShippingFieldError(ev) {
		return true
	}
	text := evidenceText(ev)
	return containsAny(text,
		"shipping address",
		"delivery address",
		"address validation",
		"address_unconfirmed",
		"address restricted",
		"cannot be shipped to apo/fpo",
		"outside the delivery area",
		"po box",
		"avs mismatch",
	)
}

func hasShippingFieldError(ev Evidence) bool {
	for key := range ev.FieldErrors {
		if containsAny(normalize(key), "address", "zip", "postal") {
			return true
		}
	}
	return false
}

func isSessionExpired(ev Evidence) bool {
	text := evidenceText(ev)
	return normalize(ev.ErrorMessage) == "authentication required" || containsAny(text,
		"session expired",
		"session has expired",
		"session has timed out",
		"session timed out",
		"auth token expired",
		"please sign in again",
		"please log in again",
		"/account/signin",
	)
}

func isThreeDSChallenge(ev Evidence) bool {
	text := evidenceText(ev)
	return containsAny(text,
		"3ds",
		"3d-secure",
		"3d secure",
		"acs challenge",
		"stripe-challenge-frame",
	)
}

func isOTPGate(ev Evidence) bool {
	text := evidenceText(ev)
	return containsAny(text,
		"enter your otp",
		"one-time password",
		"verification code",
		"verification-code",
		"otp-code",
		"otpcodeinput",
		"6-digit code",
		"code we texted",
	)
}

func isIframeFailure(ev Evidence) bool {
	if ev.DOMSnapshotContainsCaptcha || hasUnsupportedDefenseSignature(ev) {
		return false
	}
	text := evidenceText(ev)
	frameContext := containsAny(normalize(ev.PlaywrightStep), "frame.", "iframe") ||
		containsAny(text, "iframe", "frame[")
	frameFailure := containsAny(text,
		"target closed",
		"frame was detached",
		"iframe detached from document",
		"iframe failed to load",
		"failed to load resource",
		"timeout",
		"timed out",
		"did not resolve",
	)
	return frameContext && frameFailure
}

func isDOMHydrationRace(ev Evidence) bool {
	if ev.DOMSnapshotContainsCaptcha {
		return false
	}
	text := evidenceText(ev)
	return containsAny(text,
		"react hydration mismatch",
		"element is not attached to the dom",
		"element was detached from the dom",
		"node is detached from document",
		"target element is not attached",
		"element is not stable",
		"aria-busy=\"true\"",
		"strict mode violation",
	)
}

func isAmbiguousStaleStockObservation(ev Evidence) bool {
	text := evidenceText(ev)
	return containsAny(text, "control fetch", "x-cache: hit", "stale proxy cache") &&
		containsAny(text, "out of stock", "sold out", "unavailable")
}

func isStockFlip(ev Evidence) bool {
	text := evidenceText(ev)
	if containsAny(text, "purchase limit", "unavailable for legal reasons") {
		return false
	}
	return containsAny(text,
		"out of stock",
		"sold out",
		"sold_out_during_checkout",
		"item is no longer available",
		"item is currently sold out",
		"variant unavailable",
		"selected variant unavailable",
		"no longer available in the quantity",
		"no longer available for shipping",
	)
}

func isParserRegression(ev Evidence) bool {
	text := evidenceText(ev)
	return containsAny(text,
		"cannot unmarshal",
		"unmarshal",
		"unexpected content-type",
		"unexpected shape",
		"missing data.product",
		"no \"data.product\" key",
		"data.product=null",
		"parsing redsky response",
		"locator resolved to 0 elements",
	)
}

func evidenceText(ev Evidence) string {
	return normalize(ev.ErrorMessage + "\n" + ev.PlaywrightStep)
}

func normalize(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}

func containsAny(value string, needles ...string) bool {
	for _, needle := range needles {
		if strings.Contains(value, needle) {
			return true
		}
	}
	return false
}

func isOneOf(value string, candidates ...string) bool {
	for _, candidate := range candidates {
		if value == candidate {
			return true
		}
	}
	return false
}
