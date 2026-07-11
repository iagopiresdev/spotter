// overlay.js — drives the Spotter Console panel next to the browser frame.
// Events come from the Playwright recorder over window.postMessage; each event
// updates the DOM in a way the video captures naturally.

const LADDER_TIERS = [
  { key: "profile", desc: "typed velocity rejection" },
  { key: "payment", desc: "known processor decline codes" },
  { key: "checkoutState", desc: "account · address · session · auth" },
  { key: "browser", desc: "hydration · iframe · timeout" },
  { key: "captcha", desc: "akamai · shape · px · turnstile" },
  { key: "transport", desc: "proxy · subnet · 4xx/5xx" },
  { key: "stockAndParser", desc: "sold-out drift · parser regression" },
  { key: "fallback", desc: "generic http · playwright timeout" },
];

const PROXIES = [
  { id: "isp-us-e2a4c1", zone: "us-east", banRate: "0.84" },
  { id: "isp-us-9f27bd", zone: "us-east", banRate: "0.11" },
  { id: "isp-us-3a8e12", zone: "us-west", banRate: "0.07" },
  { id: "isp-us-c81004", zone: "us-central", banRate: "0.09" },
];

function el(id) {
  const node = document.getElementById(id);
  if (!node) throw new Error(`missing #${id}`);
  return node;
}

function renderLadder(state) {
  const container = el("ladder");
  container.innerHTML = "";
  for (const tier of LADDER_TIERS) {
    const s = state[tier.key] ?? "pending";
    const row = document.createElement("div");
    row.className = `ladder-row ${s}`;
    const marker = s === "hit" ? "✔" : s === "miss" ? "·" : s === "active" ? "▸" : "○";
    row.innerHTML = `
      <span class="marker">${marker}</span>
      <span class="name">${tier.key}</span>
      <span class="desc">${tier.desc}</span>
      <span class="verdict">${s === "hit" ? "MATCH" : ""}</span>
    `;
    container.appendChild(row);
  }
}

function renderProxies(state) {
  const body = el("proxy-body");
  body.innerHTML = "";
  for (const p of PROXIES) {
    const st = state[p.id] ?? "healthy";
    const tr = document.createElement("tr");
    tr.className = st;
    const label =
      st === "banned" ? "✗ banned" : st === "selected" ? "✔ selected" : "  healthy";
    tr.innerHTML = `<td>${p.id}</td><td>${p.zone}</td><td>${p.banRate}</td><td class="state">${label}</td>`;
    body.appendChild(tr);
  }
}

function pushLog(tag, message, tagClass = "") {
  const log = el("log");
  const now = new Date().toISOString().split("T")[1].replace("Z", "");
  const line = document.createElement("span");
  line.className = "line";
  line.innerHTML = `<span class="ts">${now}</span><span class="tag ${tagClass}">${tag}</span>${message}`;
  log.appendChild(line);
  log.scrollTop = log.scrollHeight;
}

function activate(panelId) {
  el(panelId).classList.remove("dim");
}

function showCaption(text, holdMs = 2000) {
  const cap = el("caption");
  cap.textContent = text;
  cap.classList.add("on");
  setTimeout(() => cap.classList.remove("on"), holdMs);
}

const state = {
  ladder: {},
  proxies: {},
};

const handlers = {
  reset() {
    for (const t of LADDER_TIERS) state.ladder[t.key] = "pending";
    for (const p of PROXIES) state.proxies[p.id] = "healthy";
    renderLadder(state.ladder);
    renderProxies(state.proxies);
    for (const id of ["evidence-panel", "ladder-panel", "verdict-panel", "retry-panel", "proxy-panel", "outbox-panel"]) {
      el(id).classList.add("dim");
    }
    el("log").innerHTML = "";
    el("net-status").className = "v muted";
    el("net-status").textContent = "●";
  },

  navigate({ url }) {
    el("url-bar").value = url;
    el("page").src = url;
    pushLog("nav", `GET ${url}`);
    showCaption("Spotter checks the PDP through the current proxy.");
  },

  netStatus({ status }) {
    const node = el("net-status");
    if (status >= 500 || status === 0) {
      node.className = "v bad"; node.textContent = `● ${status}`;
    } else if (status >= 400) {
      node.className = "v bad"; node.textContent = `● ${status}`;
    } else if (status >= 300) {
      node.className = "v warn"; node.textContent = `● ${status}`;
    } else {
      node.className = "v good"; node.textContent = `● ${status}`;
    }
    pushLog("net", `HTTP ${status}`);
  },

  evidence(bundle) {
    activate("evidence-panel");
    el("ev-retailer").textContent = bundle.retailer ?? "-";
    el("ev-status").textContent = bundle.http_status ?? "-";
    el("ev-step").textContent = bundle.playwright_step ?? "-";
    el("ev-dom").textContent = bundle.dom_snapshot_contains_captcha ? "true" : "false";
    el("ev-cap").textContent = bundle.captcha_provider ?? "-";
    el("ev-ref").textContent = bundle.akamai_reference ?? "-";
    el("ev-status").className = bundle.http_status >= 400 ? "v bad" : "v good";
    el("ev-dom").className = bundle.dom_snapshot_contains_captcha ? "v warn" : "v good";
    el("ev-cap").className = bundle.captcha_provider ? "v warn" : "v";
    pushLog("evidence", `bundle persisted · trace=${bundle.trace_id}`, "evt");
    showCaption("Evidence bundle captured: HAR, DOM snapshot, screenshot, proxy history.");
  },

  ladderStep({ tier, verdict }) {
    // verdict: "active" | "miss" | "hit"
    activate("ladder-panel");
    state.ladder[tier] = verdict;
    renderLadder(state.ladder);
    if (verdict === "hit") {
      pushLog("classify", `rule ${tier} fired`, "evt");
    } else if (verdict === "miss") {
      pushLog("classify", `${tier} did not match`);
    }
  },

  verdict(v) {
    activate("verdict-panel");
    el("verdict-bucket").textContent = v.bucket;
    el("verdict-conf").textContent = v.confidence.toFixed(2);
    el("verdict-rule").textContent = v.rule;
    el("verdict-why").textContent = v.rationale;
    pushLog("verdict", `${v.bucket} · ${v.confidence.toFixed(2)}`, "evt");
    showCaption(`Classifier: ${v.bucket} · confidence ${v.confidence.toFixed(2)} · fail-closed.`);
  },

  retryPolicy(p) {
    activate("retry-panel");
    el("policy-backoff").textContent = p.backoff;
    el("policy-max").textContent = p.maxAttempts;
    el("policy-esc").textContent = p.escalation;
    el("policy-cool").textContent = p.cooldown;
    pushLog("retry", `policy=${p.escalation}`, "retry");
    showCaption("Retry policy engages the rotate_proxy escalation.");
  },

  proxyState(patch) {
    activate("proxy-panel");
    for (const [id, s] of Object.entries(patch)) {
      state.proxies[id] = s;
    }
    renderProxies(state.proxies);
  },

  rotate({ from, to }) {
    activate("proxy-panel");
    state.proxies[from] = "banned";
    state.proxies[to] = "selected";
    renderProxies(state.proxies);
    pushLog("proxy", `rotate ${from} → ${to}`, "retry");
    showCaption(`Proxy pool rotates: ${from} banned, ${to} selected from a different subnet.`);
  },

  event(evt) {
    activate("outbox-panel");
    el("event-retailer").textContent = evt.retailer;
    el("event-sku").textContent = evt.sku;
    el("event-transition").textContent = evt.transition;
    el("event-idem").textContent = evt.idempotency_key;
    pushLog("outbox", `${evt.type}`, "evt");
    showCaption("Real stock transition committed. Event dispatched via the transactional outbox.");
  },

  hold({ ms }) {
    // No-op; recorder uses this as a pacing signal, we just ack.
    pushLog("hold", `${ms}ms`);
  },
};

window.addEventListener("message", (msg) => {
  if (!msg?.data || typeof msg.data !== "object") return;
  const { type, payload } = msg.data;
  const fn = handlers[type];
  if (!fn) return;
  try {
    fn(payload ?? {});
  } catch (err) {
    console.error(`overlay handler ${type} failed`, err);
  }
});

// Idle state on first load.
handlers.reset();
window.parent?.postMessage({ type: "overlay-ready" }, "*");
