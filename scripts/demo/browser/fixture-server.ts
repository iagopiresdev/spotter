// fixture-server: local HTTP server that plays the "Target PDP" role for the
// spotter demo video. Two identities served on the same origin, keyed by a
// header the recorder sets when it rotates the proxy in the demo:
//
//   x-spotter-proxy: isp-us-e2a4c1  → Akamai challenge (403 + sensor script)
//   x-spotter-proxy: isp-us-3a8e12  → real product HTML + Redsky JSON block
//
// The server is intentionally boring: static file responses, no network egress,
// no external deps. Real Spotter code (the tracker, classifier, retry engine)
// runs against this fixture end-to-end so the recorder captures true evidence.

import { createServer, type IncomingMessage, type ServerResponse } from "node:http";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { dirname, join } from "node:path";

const HERE = dirname(fileURLToPath(import.meta.url));

const PORT = Number(process.env.SPOTTER_FIXTURE_PORT ?? 4712);
const BANNED_PROXY = "isp-us-e2a4c1";
const HEALTHY_PROXY = "isp-us-3a8e12";
const SKU = "10-10377-109";
const PRODUCT_NAME = "Pokemon TCG · Ascended Heroes Booster Bundle";

const AKAMAI_CHALLENGE_HTML = readFileSync(
  join(HERE, "fixtures", "akamai-challenge.html"),
  "utf8",
);
const PRODUCT_HTML = readFileSync(join(HERE, "fixtures", "product.html"), "utf8");
const REDSKY_JSON = readFileSync(join(HERE, "fixtures", "redsky.json"), "utf8");

function readProxyHeader(req: IncomingMessage): string {
  const raw = req.headers["x-spotter-proxy"];
  if (Array.isArray(raw)) return raw[0] ?? "";
  return typeof raw === "string" ? raw : "";
}

function send(
  res: ServerResponse,
  status: number,
  body: string,
  extraHeaders: Record<string, string> = {},
): void {
  res.writeHead(status, {
    "content-type": "text/html; charset=utf-8",
    "cache-control": "no-store",
    ...extraHeaders,
  });
  res.end(body);
}

const server = createServer((req, res) => {
  const url = new URL(req.url ?? "/", `http://localhost:${PORT}`);
  const proxy = readProxyHeader(req);

  // Product PDP: gated by proxy identity.
  if (url.pathname === "/p/pokemon-tcg-ascended-heroes-booster-bundle" || url.pathname === "/") {
    if (proxy === BANNED_PROXY || proxy === "") {
      // Akamai challenge posture: 403, HTML shell that mentions "Access Denied",
      // and a "sensor_data" endpoint reference so the DOM snapshot contains
      // enough signal for the classifier to fire captcha_wall_akamai.
      send(res, 403, AKAMAI_CHALLENGE_HTML, {
        "x-akamai-reference": "18.abc123.1728504712",
        "server": "AkamaiGHost",
      });
      return;
    }
    if (proxy === HEALTHY_PROXY) {
      send(res, 200, PRODUCT_HTML, {
        "x-spotter-served-by": HEALTHY_PROXY,
      });
      return;
    }
    send(res, 403, AKAMAI_CHALLENGE_HTML);
    return;
  }

  // Redsky-like JSON endpoint: only returns real stock data after rotation.
  if (url.pathname === "/redsky/v3/pdp/tcin/89012345") {
    if (proxy === HEALTHY_PROXY) {
      res.writeHead(200, {
        "content-type": "application/json",
        "cache-control": "no-store",
      });
      res.end(REDSKY_JSON);
      return;
    }
    res.writeHead(403, { "content-type": "application/json" });
    res.end(JSON.stringify({ errors: [{ code: "akamai-block" }] }));
    return;
  }

  // Static /health for the recorder's readiness probe.
  if (url.pathname === "/__health") {
    res.writeHead(200, { "content-type": "application/json" });
    res.end(JSON.stringify({ ok: true, sku: SKU, product: PRODUCT_NAME }));
    return;
  }

  // Static assets used by the overlay page (served over HTTP so ES-module
  // imports work under Chromium's file-URL CORS policy).
  const overlayAssets: Record<string, string> = {
    "/__overlay/index.html": join(HERE, "overlay.html"),
    "/__overlay/overlay.js": join(HERE, "overlay.js"),
  };
  const assetPath = overlayAssets[url.pathname];
  if (assetPath) {
    const contentType = url.pathname.endsWith(".js")
      ? "text/javascript"
      : "text/html; charset=utf-8";
    res.writeHead(200, { "content-type": contentType, "cache-control": "no-store" });
    res.end(readFileSync(assetPath, "utf8"));
    return;
  }

  res.writeHead(404, { "content-type": "text/plain" });
  res.end("not a demo route\n");
});

server.listen(PORT, "127.0.0.1", () => {
  console.log(`[fixture] listening on http://127.0.0.1:${PORT}`);
  console.log(`[fixture]   banned:  x-spotter-proxy: ${BANNED_PROXY}  → 403 Akamai`);
  console.log(`[fixture]   healthy: x-spotter-proxy: ${HEALTHY_PROXY}  → 200 product`);
});
