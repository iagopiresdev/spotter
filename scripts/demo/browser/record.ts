// record: Playwright-driven capture of the Spotter attempt lifecycle. Opens a
// headed Chromium at a fixed viewport, loads the overlay page (which contains
// the split-screen layout), and posts a scripted sequence of events. The
// fixture server plays the "Target PDP" role: banned proxy → 403 Akamai, then
// rotated proxy → 200 product + Redsky-shaped JSON. Video output goes to
// dist/spotter-demo.webm which we then transcode to gif + mp4.
//
// Reuses the portfolio checkout's Playwright install so we don't drag another
// Chromium into this repo.

import { spawn } from "node:child_process";
import { existsSync, mkdirSync } from "node:fs";
import { readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import { setTimeout as sleep } from "node:timers/promises";

const HERE = dirname(fileURLToPath(import.meta.url));
const OUT_DIR = resolve(HERE, "../../../docs/assets/readme");
const OUT_WEBM = join(OUT_DIR, "spotter-demo.webm");
const OUT_GIF = join(OUT_DIR, "spotter-demo.gif");
const OUT_MP4 = join(OUT_DIR, "spotter-demo.mp4");
const OUT_PNG = join(OUT_DIR, "spotter-demo.png");
const FIXTURE_PORT = Number(process.env.SPOTTER_FIXTURE_PORT ?? 4712);

// Reuse a sibling checkout's Playwright install so this repo stays dep-free.
// Points at any project directory that already has `playwright` in its
// node_modules; override via SPOTTER_PLAYWRIGHT_ROOT if your checkout layout
// differs.
const PLAYWRIGHT_ROOT =
  process.env.SPOTTER_PLAYWRIGHT_ROOT ?? resolve(HERE, "../../../..", "portfolio");
const playwrightResolve = createRequire(
  pathToFileURL(PLAYWRIGHT_ROOT + "/").href + "package.json",
);
const playwright: typeof import("playwright") = playwrightResolve("playwright");

async function waitForFixture(): Promise<void> {
  const url = `http://127.0.0.1:${FIXTURE_PORT}/__health`;
  for (let i = 0; i < 60; i++) {
    try {
      const res = await fetch(url);
      if (res.ok) return;
    } catch {
      // not up yet
    }
    await sleep(300);
  }
  throw new Error(`fixture server never became ready on ${url}`);
}

type Emit = (type: string, payload?: unknown) => Promise<void>;

async function drive(emit: Emit): Promise<void> {
  await emit("reset");
  await sleep(500);

  // 1. Attempt fires against the banned proxy → 403 Akamai.
  await emit("navigate", {
    url: `http://127.0.0.1:${FIXTURE_PORT}/p/pokemon-tcg-ascended-heroes-booster-bundle?proxy=isp-us-e2a4c1`,
  });
  await sleep(1500);
  await emit("netStatus", { status: 403 });
  await sleep(700);

  // 2. Evidence bundle captured.
  await emit("evidence", {
    retailer: "target",
    http_status: 403,
    playwright_step: "pdp:load",
    dom_snapshot_contains_captcha: true,
    captcha_provider: "akamai",
    akamai_reference: "18.abc123.1728504712",
    trace_id: "demo-4712",
  });
  await sleep(2000);

  // 3. Authority ladder walks tier-by-tier.
  const misses = ["profile", "payment", "checkoutState", "browser"];
  for (const tier of misses) {
    await emit("ladderStep", { tier, verdict: "active" });
    await sleep(280);
    await emit("ladderStep", { tier, verdict: "miss" });
    await sleep(150);
  }

  // 4. Captcha tier fires.
  await emit("ladderStep", { tier: "captcha", verdict: "active" });
  await sleep(700);
  await emit("ladderStep", { tier: "captcha", verdict: "hit" });
  await sleep(900);

  // 5. Verdict.
  await emit("verdict", {
    bucket: "captcha_wall_akamai",
    confidence: 0.97,
    rule: "captcha_wall_akamai",
    rationale: "evidence identifies an Akamai challenge",
  });
  await sleep(2400);

  // 6. Retry policy engages.
  await emit("retryPolicy", {
    backoff: "exponential · 30s → 8m · jitter 250ms",
    maxAttempts: 6,
    escalation: "rotate_proxy",
    cooldown: "900s if escalation still fails",
  });
  await sleep(2000);

  // 7. Proxy pool: current banned, next selected.
  await emit("proxyState", { "isp-us-e2a4c1": "healthy" });
  await sleep(400);
  await emit("rotate", { from: "isp-us-e2a4c1", to: "isp-us-3a8e12" });
  await sleep(1800);

  // 8. Re-attempt through the rotation. Fixture returns 200 product.
  await emit("navigate", {
    url: `http://127.0.0.1:${FIXTURE_PORT}/p/pokemon-tcg-ascended-heroes-booster-bundle?proxy=isp-us-3a8e12`,
  });
  await sleep(1500);
  await emit("netStatus", { status: 200 });
  await sleep(700);

  // 9. Stock parsed, outbox event fires.
  await emit("event", {
    type: "stock-transition",
    retailer: "target",
    sku: "89012345",
    transition: "OUT_OF_STOCK → IN_STOCK",
    idempotency_key: "target/89012345/2026-07-11T03:14:22Z",
  });
  await sleep(3200);
}

async function main(): Promise<void> {
  if (!existsSync(OUT_DIR)) mkdirSync(OUT_DIR, { recursive: true });

  await waitForFixture();

  // Serve the overlay via the fixture server so ES-module imports work under
  // Chromium's file-URL CORS policy.
  const overlayUrl = `http://127.0.0.1:${FIXTURE_PORT}/__overlay/index.html`;

  const browser = await playwright.chromium.launch({
    headless: process.env.SPOTTER_HEADFUL ? false : true,
    args: ["--disable-gpu-vsync", "--font-render-hinting=none"],
  });
  const context = await browser.newContext({
    viewport: { width: 1440, height: 900 },
    deviceScaleFactor: 2,
    recordVideo: {
      dir: OUT_DIR,
      size: { width: 1440, height: 900 },
    },
  });
  const page = await context.newPage();

  // Set the fixture's proxy header so the iframe requests pick the right identity.
  await page.route("**/*", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const proxy = url.searchParams.get("proxy");
    const headers = { ...req.headers() };
    if (proxy) headers["x-spotter-proxy"] = proxy;
    await route.continue({ headers });
  });

  await page.goto(overlayUrl, { waitUntil: "load" });
  await page.waitForFunction(
    () => Boolean(document.getElementById("ladder")?.children?.length),
    { timeout: 5000 },
  );

  const emit: Emit = async (type, payload) => {
    await page.evaluate(
      ({ type, payload }) => {
        const iframe = document.getElementById("page") as HTMLIFrameElement | null;
        // Post to self; overlay.js listens on window.
        window.postMessage({ type, payload }, "*");
        if (type === "navigate" && iframe && payload && typeof payload === "object" && "url" in payload) {
          iframe.src = (payload as { url: string }).url;
        }
      },
      { type, payload: payload ?? {} },
    );
  };

  await drive(emit);

  // Screenshot for the poster.
  await page.screenshot({ path: OUT_PNG, type: "png" });

  const video = page.video();
  await context.close();
  await browser.close();

  if (video) {
    const path = await video.path();
    // Move it to the deterministic name.
    if (path !== OUT_WEBM) {
      const { copyFile, unlink } = await import("node:fs/promises");
      await copyFile(path, OUT_WEBM);
      await unlink(path).catch(() => {});
    }
  }

  console.log(`[record] webm → ${OUT_WEBM}`);
  console.log(`[record] png  → ${OUT_PNG}`);
  console.log(`[record] next: run ffmpeg to produce gif + mp4`);
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
