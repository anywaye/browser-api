// background.js — browser-api MV3 service worker
const DEFAULT_PORT = 19999;
const PROTOCOL = 1;
const CAPABILITIES = [
  "fetch", "handoff", "tabs", "eval",
  "navigate", "wait_for", "snapshot", "input",
  "screenshot", "console", "network",
];
let ws = null;
let reconnectTimer = null;
let reconnectDelay = 1000;
const MAX_RECONNECT_DELAY = 30000;
let pairingCode = null;
let connected = false;

// Captcha/bot-wall markers (lowercase). If the extracted HTML contains several
// of these, we treat the page as a challenge and trigger a handoff.
const CAPTCHA_MARKERS = [
  "verify you are human",
  "verify you're human",
  "checking your browser",
  "please verify you are a human",
  "slide to verify",
  "drag the slider",
  "captcha",
  "cf-browser-verification",
  "just a moment",
  "attention required",
  "are you a robot",
  "unusual traffic from your computer",
];

function looksLikeCaptcha(html) {
  if (!html) return false;
  const lower = html.toLowerCase();
  let hits = 0;
  for (const m of CAPTCHA_MARKERS) {
    if (lower.includes(m)) hits++;
  }
  return hits >= 2;
}

// Keep the service worker alive.
setInterval(() => {
  if (ws && ws.readyState === WebSocket.OPEN) {
    try { ws.send(JSON.stringify({ type: "ping" })); } catch (e) {}
  } else {
    connect();
  }
}, 15000);

chrome.alarms.create("keepalive", { periodInMinutes: 0.5 });
chrome.alarms.onAlarm.addListener((alarm) => {
  if (alarm.name === "keepalive") {
    connect();
  }
});

async function getPort() {
  const { port } = await chrome.storage.local.get("port");
  return port || DEFAULT_PORT;
}

async function getPairingCode() {
  const { code } = await chrome.storage.local.get("pairingCode");
  return code || null;
}

async function getToken() {
  const { token } = await chrome.storage.local.get("token");
  return token || null;
}

async function hmacProof(token, message) {
  const key = await crypto.subtle.importKey(
    "raw", new TextEncoder().encode(token),
    { name: "HMAC", hash: "SHA-256" }, false, ["sign"],
  );
  const sig = await crypto.subtle.sign("HMAC", key, new TextEncoder().encode(message));
  return btoa(String.fromCharCode(...new Uint8Array(sig)))
    .replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

// Idle cleanup: close agent-created tabs nobody has touched in 15 minutes.
// Tabs the user pinned or pulled out of the group are left alone.
chrome.alarms.create("browser-api-cleanup", { periodInMinutes: 2 });
chrome.alarms.onAlarm.addListener(async (alarm) => {
  if (alarm.name !== "browser-api-cleanup") return;
  const cutoff = Date.now() - 15 * 60 * 1000;
  for (const [key, tabId] of Array.from(heldTabs)) {
    const meta = heldMeta.get(key) || {};
    if (meta.keepOpen || handoffTabs.has(tabId) || (meta.touched || 0) > cutoff) continue;
    try { await chrome.tabs.remove(tabId); } catch (e) {}
    heldTabs.delete(key);
    heldMeta.delete(key);
    await detachTab(tabId).catch(() => {});
  }
});
async function connect() {
  if (ws && (ws.readyState === WebSocket.OPEN || ws.readyState === WebSocket.CONNECTING)) {
    return;
  }
  const port = await getPort();
  const code = await getPairingCode();
  const token = await getToken();
  const url = `ws://127.0.0.1:${port}/ws`;

  try {
    ws = new WebSocket(url);
  } catch (e) {
    scheduleReconnect();
    return;
  }

  ws.onopen = () => {
    reconnectDelay = 1000;
    // The relay sends a challenge first; we answer in onmessage with a proof.
  };

  ws.onmessage = async (event) => {
    let msg;
    try { msg = JSON.parse(event.data); } catch { return; }
    if (msg.type === "ping") return;
    if (msg.type === "challenge") {
      const token = await getToken();
      const code = await getPairingCode();
      const browser = navigator.userAgent.includes("Edg") ? "Edge" : "Chrome";
      const port = await getPort();
      if (token) {
        const proof = await hmacProof(token, msg.nonce + "|127.0.0.1:" + port + "/extension");
        ws.send(JSON.stringify({ type: "hello", browser, protocol: PROTOCOL, capabilities: CAPABILITIES, proof }));
      } else if (code) {
        ws.send(JSON.stringify({ type: "pair", browser, code }));
      } else {
        ws.send(JSON.stringify({ type: "hello", browser, protocol: PROTOCOL, capabilities: CAPABILITIES }));
      }
      return;
    }
    if (msg.type === "paired") {
      await chrome.storage.local.set({ token: msg.token });
      await chrome.storage.local.remove("pairingCode");
      return;
    }
    if (msg.type === "command") {
      await handleCommand(msg);
    } else if (msg.type === "error") {
      console.error("relay error:", msg.error);
      if (/pairing required|invalid pairing code/.test(msg.error || "")) {
        await chrome.storage.local.remove("token");
      }
    }
  };

  ws.onclose = () => {
    connected = false;
    ws = null;
    scheduleReconnect();
  };

  ws.onerror = () => {};
}

function scheduleReconnect() {
  if (reconnectTimer) return;
  reconnectTimer = setTimeout(() => {
    reconnectTimer = null;
    reconnectDelay = Math.min(reconnectDelay * 2, MAX_RECONNECT_DELAY);
    connect();
  }, reconnectDelay);
}

async function sendResult(id, result) {
  if (ws && ws.readyState === WebSocket.OPEN) {
    ws.send(JSON.stringify({ type: "result", id, result }));
  }
}

async function handleCommand(msg) {
  const { id, action, params } = msg;
  try {
    if (action === "fetch") {
      const result = await doFetch(params || {});
      await sendResult(id, result);
    } else if (action === "handoff") {
      const result = await doHandoff(params || {});
      await sendResult(id, result);
    } else if (action === "tabs") {
      const result = await doTabs(params || {});
      await sendResult(id, result);
    } else if (action === "eval") {
      const result = await doEval(params || {});
      await sendResult(id, result);
    } else if (action === "navigate") {
      const result = await doNavigate(params || {});
      await sendResult(id, result);
    } else if (action === "wait_for") {
      const result = await doWaitFor(params || {});
      await sendResult(id, result);
    } else if (action === "snapshot") {
      const result = await doSnapshot(params || {});
      await sendResult(id, result);
    } else if (action === "input") {
      const result = await doInput(params || {});
      await sendResult(id, result);
    } else if (action === "screenshot") {
      const result = await doScreenshot(params || {});
      await sendResult(id, result);
    } else if (action === "console") {
      const result = await doConsole(params || {});
      await sendResult(id, result);
    } else if (action === "network") {
      const result = await doNetwork(params || {});
      await sendResult(id, result);
    } else {
      await sendResult(id, { ok: false, error: "unknown action: " + action });
    }
  } catch (e) {
    await sendResult(id, { ok: false, error: String(e && e.message ? e.message : e) });
  }
}

// Persistent tabs: a client can open a tab once, then run several commands in it.
// Tabs are background tabs so the user's browsing is not interrupted.
// Keys are namespaced by client so several consumers can share one extension.
const heldTabs = new Map();
const heldMeta = new Map();
const handoffTabs = new Set();

// A tab the user pins is theirs again: stop tracking and never idle-clean it.
function forgetTab(tabId) {
  for (const [key, id] of Array.from(heldTabs)) {
    if (id === tabId) {
      heldTabs.delete(key);
      heldMeta.delete(key);
    }
  }
}
chrome.tabs.onUpdated.addListener((tabId, changeInfo) => {
  if (changeInfo.pinned === true) forgetTab(tabId);
});
chrome.tabs.onRemoved.addListener((tabId) => forgetTab(tabId));

function tabKey(client, id) {
  const s = String(id ?? "");
  if (s.includes(":")) return s;
  return String(client || "default") + ":" + s;
}

// Attached tabs are kept open for console/network capture; single-shot commands
// borrow an existing attach instead of fighting another debugger for the tab.
const attachedTabs = new Set();

const ATTACHED_KEY = "browserApiAttached";

async function persistAttached() {
  await chrome.storage.local.set({ [ATTACHED_KEY]: Array.from(attachedTabs) });
}

async function restoreAttachments() {
  const { [ATTACHED_KEY]: ids } = await chrome.storage.local.get(ATTACHED_KEY);
  for (const tabId of ids || []) {
    const tab = await chrome.tabs.get(tabId).catch(() => undefined);
    if (!tab) { attachedTabs.delete(tabId); continue; }
    try {
      await new Promise((resolve, reject) => {
        chrome.debugger.attach({ tabId }, "1.3", () => {
          const err = chrome.runtime.lastError;
          if (err) reject(new Error(err.message)); else resolve();
        });
      });
      attachedTabs.add(tabId);
    } catch (e) {
      if (/already attached/i.test(String(e && e.message || e))) attachedTabs.add(tabId);
      else attachedTabs.delete(tabId);
    }
  }
  await persistAttached();
}

async function ensureAttached(tabId) {
  const target = { tabId };
  if (attachedTabs.has(tabId)) return target;
  try {
    await new Promise((resolve, reject) => {
      chrome.debugger.attach(target, "1.3", () => {
        const err = chrome.runtime.lastError;
        if (err) reject(new Error(err.message)); else resolve();
      });
    });
  } catch (e) {
    const message = String(e && e.message || e);
    if (/already attached/i.test(message)) {
      throw new Error("Another debugger (DevTools or another extension) is attached to this tab. Close it, then retry.");
    }
    throw e;
  }
  attachedTabs.add(tabId);
  await persistAttached();
  return target;
}

async function detachTab(tabId) {
  if (!attachedTabs.has(tabId)) return;
  await new Promise((resolve) => {
    chrome.debugger.detach({ tabId }, () => { void chrome.runtime.lastError; resolve(); });
  });
  attachedTabs.delete(tabId);
  await persistAttached();
}

async function withDebugger(tabId, fn) {
  await ensureAttached(tabId);
  return fn();
}

async function cdpEval(tabId, expression) {
  return withDebugger(tabId, async () => {
    const out = await chrome.debugger.sendCommand({ tabId }, "Runtime.evaluate", {
      expression, returnByValue: true, awaitPromise: true,
    });
    if (out.exceptionDetails) {
      throw new Error(out.exceptionDetails.text || "evaluation failed");
    }
    return out.result && ("value" in out.result ? out.result.value : out.result.description);
  });
}

async function doTabs(params) {
  const client = params.client || "default";
  const action = params.action || "list";
  if (action === "open") {
    const url = params.url || "about:blank";
    let tab;
    if (params.profile === "isolated") {
      // chrome.tabs.create has no incognito option. Create an incognito window,
      // then discover its tab by diffing windows: the create callback is not
      // reliable about returning a populated Window in MV3.
      const call = (name, ...args) => new Promise((resolve, reject) => {
        chrome.windows[name](...args, (result) => {
          const err = chrome.runtime.lastError && chrome.runtime.lastError.message;
          if (err) reject(new Error(err)); else resolve(result);
        });
      });
      const before = new Set((await call("getAll", { populate: true })).map((w) => w.id));
      await call("create", { url, incognito: true, focused: false });
      for (let i = 0; i < 30; i++) {
        const windows = await call("getAll", { populate: true });
        const created = windows.find((w) => !before.has(w.id) && w.incognito && w.tabs && w.tabs[0]);
        if (created) { tab = created.tabs[0]; break; }
        await new Promise((resolve) => setTimeout(resolve, 100));
      }
      if (!tab) throw new Error("incognito window created but no tab was found; enable 'Allow in incognito' for browser-api");
    } else {
      tab = await chrome.tabs.create({ url, active: false });
    }
    const key = tabKey(client, tab.id);
    heldTabs.set(key, tab.id);
    heldMeta.set(key, { readOnly: !!params.read_only, keepOpen: !!params.keep_open, touched: Date.now(), client });
    try {
      const group = await chrome.tabs.group({ tabIds: [tab.id] });
      await chrome.tabGroups.update(group, { title: "browser-api/" + client, collapsed: true });
    } catch (e) {
      // tabGroups may be unavailable in some browsers; tabs still work.
    }
    return { ok: true, tabs: [{ tab_id: key, url, title: "" }] };
  }
  if (action === "close") {
    const key = tabKey(client, params.tab_id);
    const realId = heldTabs.get(key);
    if (realId !== undefined) {
      try { await chrome.tabs.remove(realId); } catch (e) {}
      heldTabs.delete(key);
      heldMeta.delete(key);
      return { ok: true, tabs: [] };
    }
    return { ok: false, error: "unknown tab_id" };
  }
  const list = [];
  for (const [key, realId] of heldTabs) {
    try {
      const tab = await chrome.tabs.get(realId);
      list.push({ tab_id: key, url: tab.url || "", title: tab.title || "" });
    } catch (e) {
      heldTabs.delete(key);
    }
  }
  return { ok: true, tabs: list };
}

async function doEval(params) {
  const key = tabKey(params.client, params.tab_id);
  const realId = heldTabs.get(key);
  if (realId === undefined) return { ok: false, error: "unknown tab_id; open it with tabs.open first" };
  if (!params.expression) return { ok: false, error: "expression required" };
  try {
    const value = await cdpEval(realId, params.expression);
    return { ok: true, value: value === undefined ? null : value };
  } catch (e) {
    return { ok: false, error: String(e && e.message || e) };
  }
}

async function doNavigate(params) {
  let realId;
  try { realId = resolveTab(params); } catch (e) { return { ok: false, error: String(e && e.message || e) }; }
  if (!params.url) return { ok: false, error: "url required" };
  try {
    const tab = await chrome.tabs.update(realId, { url: params.url });
    const timeout = params.timeout_ms || 30000;
    const deadline = Date.now() + timeout;
    while (Date.now() < deadline) {
      const current = await chrome.tabs.get(realId);
      if (current.status === "complete") {
        return { ok: true, value: { url: current.url || params.url, status: "complete" } };
      }
      await new Promise((resolve) => setTimeout(resolve, 200));
    }
    return { ok: false, error: "navigate timed out waiting for load" };
  } catch (e) {
    return { ok: false, error: String(e && e.message || e) };
  }
}

async function doWaitFor(params) {
  let realId;
  try { realId = resolveTab(params); } catch (e) { return { ok: false, error: String(e && e.message || e) }; }
  const timeout = params.timeout_ms || 30000;
  let expression;
  if (params.selector) {
    expression = "!!document.querySelector(" + JSON.stringify(params.selector) + ")";
  } else if (params.text) {
    expression = "(document.body && document.body.innerText || '').includes(" + JSON.stringify(params.text) + ")";
  } else {
    expression = "document.readyState === 'complete'";
  }
  const deadline = Date.now() + timeout;
  while (Date.now() < deadline) {
    try {
      if (await cdpEval(realId, expression)) {
        return { ok: true, value: { matched: true } };
      }
    } catch (e) {
      // page navigating; retry
    }
    await new Promise((resolve) => setTimeout(resolve, 200));
  }
  return { ok: false, error: "wait_for timed out" };
}

async function doSnapshot(params) {
  let realId;
  try { realId = resolveTab(params); } catch (e) { return { ok: false, error: String(e && e.message || e) }; }
  const opts = {
    depth: params.depth || 12,
    within: params.within || null,
    interactive: !!params.interactive,
    find: params.find || null,
    context: params.context || 1,
    limit: params.limit || 120,
  };
  const expression = `(() => {
    const opts = ${JSON.stringify(opts)};
    const root = opts.within ? document.querySelector(opts.within) : document;
    if (!root) return { generation: null, entries: [], error: 'within selector not found' };
    const generation = String(Date.now());
    window.__browserApiGen = generation;
    const interactive = 'a,button,input,textarea,select,[role], [contenteditable="true"]';
    const structural = 'a,button,input,textarea,select,[role],h1,h2,h3,h4,h5,h6,p,li,article,section,label,[data-testid]';
    const selector = opts.interactive ? interactive : structural;
    let frames = 0;
    const depthOf = (el, doc) => {
      let d = 0, node = el;
      while (node && node !== doc.documentElement) { d++; node = node.parentElement; }
      return d;
    };
    const roleOf = (el) => {
      const explicit = el.getAttribute('role');
      if (explicit) return explicit;
      const tag = el.tagName.toLowerCase();
      if (tag === 'a') return 'link';
      if (tag === 'button') return 'button';
      if (tag === 'input') return el.type === 'checkbox' ? 'checkbox' : 'textbox';
      if (tag === 'textarea' || tag === 'select') return 'textbox';
      if (/^h[1-6]$/.test(tag)) return 'heading';
      if (tag === 'li') return 'listitem';
      return tag;
    };
    const nameOf = (el) => String(el.getAttribute('aria-label') || el.title || el.innerText || el.value || el.alt || '').replace(/\\s+/g, ' ').trim().slice(0, 160);
    const walk = (doc, prefix, frameDepth) => {
      const out = [];
      let els = Array.from((prefix ? doc : root).querySelectorAll(selector));
      if (opts.find) {
        const needle = opts.find.toLowerCase();
        els = els.filter((el) => (el.innerText || el.value || '').toLowerCase().includes(needle));
        if (opts.context > 0) {
          const keep = new Set(els);
          for (const el of Array.from(keep)) {
            let node = el.parentElement;
            for (let i = 0; i < opts.context && node; i++, node = node.parentElement) keep.add(node);
          }
          els = Array.from(keep).filter((el) => el.matches(selector));
        }
      }
      els.slice(0, opts.limit).forEach((el, i) => {
        const ref = prefix + 'e' + i;
        el.setAttribute('data-ba-ref', ref);
        out.push({ ref, role: roleOf(el), name: nameOf(el), depth: Math.max(0, depthOf(el, doc) - (prefix ? 0 : depthOf(root, doc))), tag: el.tagName.toLowerCase() });
      });
      if (frameDepth < 3 && frames < 8) {
        Array.from(doc.querySelectorAll('iframe')).slice(0, 8 - frames).forEach((el, i) => {
          frames++;
          const ref = prefix + 'f' + i;
          el.setAttribute('data-ba-ref', ref);
          out.push({ ref, role: 'iframe', name: el.src || '', depth: frameDepth, tag: 'iframe', iframe: true });
          let child = null;
          try { child = el.contentDocument; } catch (e) {}
          if (child) out.push(...walk(child, ref + '-', frameDepth + 1));
        });
      }
      return out;
    };
    return { generation, entries: walk(document, '', 0) };
  })()`;
  try {
    const value = await cdpEval(realId, expression);
    return { ok: true, value: value || { generation: null, entries: [] } };
  } catch (e) {
    return { ok: false, error: String(e && e.message || e) };
  }
}

async function doInput(params) {
  const key = tabKey(params.client, params.tab_id);
  let realId;
  try {
    realId = resolveTab(params, { write: true });
  } catch (e) {
    return { ok: false, error: String(e && e.message || e) };
  }
  const action = params.action;
  const allowed = ["click", "fill", "type", "press", "select"];
  if (!allowed.includes(action)) return { ok: false, error: "unsupported input action" };
  const ref = JSON.stringify(String(params.ref || ""));
  const value = JSON.stringify(String(params.value || ""));
  const generation = JSON.stringify(String(params.generation || ""));
  const expression = `(() => {
    if (${generation} && window.__browserApiGen && ${generation} !== window.__browserApiGen) {
      return { ok: false, error: 'STALE_REF: page changed since snapshot' };
    }
    const findRef = (doc, wanted) => {
      const direct = doc.querySelector('[data-ba-ref=' + wanted + ']');
      if (direct) return direct;
      for (const frame of doc.querySelectorAll('iframe')) {
        try {
          const child = frame.contentDocument;
          if (!child) continue;
          const found = findRef(child, wanted);
          if (found) return found;
        } catch (e) {}
      }
      return null;
    };
    const el = findRef(document, ${ref.replace(/"/g, "'")});
    if (!el) return { ok: false, error: 'STALE_REF: ref not found' };
    const a = ${JSON.stringify(action)};
    const v = ${value};
    const before = location.href;
    if (a === 'click') el.click();
    else if (a === 'fill' || a === 'type' || a === 'select') {
      if ('value' in el) el.value = v;
      el.dispatchEvent(new Event('input', { bubbles: true }));
      el.dispatchEvent(new Event('change', { bubbles: true }));
    } else if (a === 'press') {
      el.dispatchEvent(new KeyboardEvent('keydown', { key: v, bubbles: true }));
      el.dispatchEvent(new KeyboardEvent('keyup', { key: v, bubbles: true }));
    }
    return { ok: true, before, action: a };
  })()`;
  try {
    const result = await cdpEval(realId, expression);
    if (!result || !result.ok) return result || { ok: false, error: "no input result" };
    let after = result.before;
    let navigated = false;
    for (let i = 0; i < 15; i++) {
      try {
        after = await cdpEval(realId, "location.href");
        if (after !== result.before) { navigated = true; break; }
      } catch (e) { navigated = true; break; }
      await new Promise((resolve) => setTimeout(resolve, 200));
    }
    let popups = 0;
    let challenge = false;
    try {
      popups = (await chrome.tabs.query({ openerTabId: realId })).length;
      const text = await cdpEval(realId, "(document.body && document.body.innerText || '')");
      challenge = /verify you are human|captcha|are you a robot|just a moment/i.test(String(text || ""));
    } catch (e) {}
    return { ok: true, value: { action: result.action, navigated, url: after, popups, challenge } };
  } catch (e) {
    return { ok: false, error: String(e && e.message || e) };
  }
}
// CDP event capture. Events are kept per tab, bounded, and drained by read.
const cdpEvents = new Map();

chrome.debugger.onEvent.addListener((source, method, params) => {
  const tabId = source.tabId;
  if (tabId === undefined) return;
  const kind = method.startsWith("Network.") ? "network"
    : (method === "Runtime.consoleAPICalled" || method === "Runtime.exceptionThrown") ? "console"
      : null;
  if (!kind) return;
  const key = tabId + ":" + kind;
  const list = cdpEvents.get(key) || [];
  list.push({ method, params, at: Date.now() });
  if (list.length > 500) list.shift();
  cdpEvents.set(key, list);
});

function resolveTab(params, { write = false } = {}) {
  const key = tabKey(params.client, params.tab_id);
  const realId = heldTabs.get(key);
  if (realId === undefined) throw new Error("unknown tab_id; open it with tabs.open first");
  const meta = heldMeta.get(key) || {};
  if (write && meta.readOnly) throw new Error("READ_ONLY: this tab refuses input commands");
  meta.touched = Date.now();
  heldMeta.set(key, meta);
  return realId;
}

async function doScreenshot(params) {
  try {
    const tabId = resolveTab(params);
    const target = await ensureAttached(tabId);
    if (params.pdf) {
      const result = await chrome.debugger.sendCommand(target, "Page.printToPDF", {
        printBackground: true, preferCSSPageSize: true,
      });
      return { ok: true, value: { data: result.data, format: "pdf" } };
    }
    const format = params.format === "jpeg" ? "jpeg" : "png";
    const capture = {
      format, quality: format === "jpeg" ? (params.quality || 80) : undefined,
      captureBeyondViewport: !!params.full_page, fromSurface: true,
    };
    if (params.selector) {
      const rect = await cdpEval(tabId, `(() => { const el = document.querySelector(${JSON.stringify(params.selector)}); if (!el) return null; const r = el.getBoundingClientRect(); return { x: r.x + scrollX, y: r.y + scrollY, width: r.width, height: r.height, scale: 1 }; })()`);
      if (!rect) return { ok: false, error: "selector not found" };
      capture.clip = rect;
      capture.captureBeyondViewport = false;
    }
    const result = await chrome.debugger.sendCommand(target, "Page.captureScreenshot", capture);
    return { ok: true, value: { data: result.data, format } };
  } catch (e) {
    return { ok: false, error: String(e && e.message || e) };
  }
}

async function doConsole(params) {
  try {
    const tabId = resolveTab(params);
    const target = await ensureAttached(tabId);
    const action = params.action || "read";
    if (action === "start") {
      await chrome.debugger.sendCommand(target, "Runtime.enable");
      return { ok: true, value: { started: true } };
    }
    const key = tabId + ":console";
    if (action === "stop") {
      await detachTab(tabId);
      const events = cdpEvents.get(key) || [];
      cdpEvents.delete(key);
      return { ok: true, value: events };
    }
    const events = cdpEvents.get(key) || [];
    cdpEvents.set(key, []);
    return { ok: true, value: events };
  } catch (e) {
    return { ok: false, error: String(e && e.message || e) };
  }
}

async function doNetwork(params) {
  try {
    const tabId = resolveTab(params);
    const target = await ensureAttached(tabId);
    const action = params.action || "read";
    if (action === "start") {
      await chrome.debugger.sendCommand(target, "Network.enable");
      return { ok: true, value: { started: true } };
    }
    const key = tabId + ":network";
    if (action === "stop") {
      await chrome.debugger.sendCommand(target, "Network.disable").catch(() => {});
      await detachTab(tabId);
      const events = cdpEvents.get(key) || [];
      cdpEvents.delete(key);
      return { ok: true, value: events };
    }
    const events = cdpEvents.get(key) || [];
    cdpEvents.set(key, []);
    return { ok: true, value: events };
  } catch (e) {
    return { ok: false, error: String(e && e.message || e) };
  }
}
async function extractHtml(tabId, selector) {
  const [res] = await chrome.scripting.executeScript({
    target: { tabId },
    func: (sel) => {
      if (sel) {
        const el = document.querySelector(sel);
        return el ? el.outerHTML : document.documentElement.outerHTML;
      }
      return document.documentElement.outerHTML;
    },
    args: [selector],
  });
  return (res && res.result) || "";
}

async function doFetch(params) {
  const url = params.url;
  const waitUntil = params.wait_until || "load";
  const timeoutMs = params.timeout_ms || 30000;
  const selector = params.selector || null;
  const autoHandoff = params.auto_handoff !== false;

  const tab = await chrome.tabs.create({ url: "about:blank", active: false });
  const tabId = tab.id;

  try {
    await chrome.tabs.update(tabId, { url });
    await waitForTabLoad(tabId, waitUntil, timeoutMs);

    let html = await extractHtml(tabId, selector);
    let finalUrl = (await chrome.tabs.get(tabId)).url || url;

    // Captcha detection + handoff
    if (autoHandoff && looksLikeCaptcha(html)) {
      const handoffResult = await doHandoff({ tab_id: tabId, message: "A captcha or verification page was detected. Please solve it, then click Continue." });
      if (handoffResult.ok && handoffResult.outcome === "continued") {
        // Re-extract after user solves
        await waitForTabLoad(tabId, "load", 10000);
        html = await extractHtml(tabId, selector);
        finalUrl = (await chrome.tabs.get(tabId)).url || url;
      }
    }

    return { ok: true, html, final_url: finalUrl, status: 200 };
  } finally {
    try { await chrome.tabs.remove(tabId); } catch (e) {}
  }
}

function waitForTabLoad(tabId, waitUntil, timeoutMs) {
  return new Promise((resolve) => {
    const timer = setTimeout(() => {
      chrome.tabs.onUpdated.removeListener(listener);
      resolve();
    }, timeoutMs);

    function listener(updatedTabId, info) {
      if (updatedTabId !== tabId) return;
      if (waitUntil === "load" && info.status === "complete") {
        clearTimeout(timer);
        chrome.tabs.onUpdated.removeListener(listener);
        setTimeout(resolve, 800);
      }
    }
    chrome.tabs.onUpdated.addListener(listener);

    chrome.tabs.get(tabId).then((t) => {
      if (t.status === "complete") {
        clearTimeout(timer);
        chrome.tabs.onUpdated.removeListener(listener);
        setTimeout(resolve, 500);
      }
    }).catch(() => {});
  });
}

async function doHandoff(params) {
  const tabId = params.tab_id;
  const message = params.message || "Please complete the action, then click Continue.";
  if (!tabId) {
    return { ok: false, error: "tab_id required for handoff" };
  }
  handoffTabs.add(Number(tabId));

  try {
    const result = await chrome.scripting.executeScript({
      target: { tabId },
      func: (msg) => {
        return new Promise((resolve) => {
          const existing = document.getElementById("__browser_api_handoff__");
          if (existing) existing.remove();
          const div = document.createElement("div");
          div.id = "__browser_api_handoff__";
          div.style.cssText = "position:fixed;top:0;left:0;right:0;bottom:0;z-index:2147483647;background:rgba(0,0,0,0.7);display:flex;align-items:center;justify-content:center;font-family:system-ui,sans-serif;";
          div.innerHTML = `<div style="background:#fff;padding:28px;border-radius:12px;max-width:420px;text-align:center;box-shadow:0 4px 24px rgba(0,0,0,0.3);"><p style="margin:0 0 16px;font-size:16px;line-height:1.5;">${msg}</p><button id="__ba_continue__" style="padding:10px 28px;font-size:16px;cursor:pointer;background:#2563eb;color:#fff;border:none;border-radius:8px;font-weight:600;">Continue</button></div>`;
          document.body.appendChild(div);
          document.getElementById("__ba_continue__").addEventListener("click", () => {
            div.remove();
            resolve("continued");
          });
        });
      },
      args: [message],
    });
    handoffTabs.delete(Number(tabId));
    const outcome = (result && result[0] && result[0].result) || "continued";
    return { ok: true, outcome };
  } catch (e) {
    return { ok: false, error: String(e && e.message ? e.message : e) };
  }
}

connect();

void restoreAttachments();