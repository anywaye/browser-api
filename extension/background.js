// background.js — browser-api MV3 service worker
const DEFAULT_PORT = 19999;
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

async function connect() {
  if (ws && (ws.readyState === WebSocket.OPEN || ws.readyState === WebSocket.CONNECTING)) {
    return;
  }
  const port = await getPort();
  const code = await getPairingCode();
  const url = `ws://127.0.0.1:${port}/ws`;

  try {
    ws = new WebSocket(url);
  } catch (e) {
    scheduleReconnect();
    return;
  }

  ws.onopen = async () => {
    reconnectDelay = 1000;
    const browser = navigator.userAgent.includes("Edg") ? "Edge" : "Chrome";
    const hello = { type: "hello", browser };
    if (code) {
      hello.type = "pair";
      hello.code = code;
    }
    ws.send(JSON.stringify(hello));
  };

  ws.onmessage = async (event) => {
    let msg;
    try { msg = JSON.parse(event.data); } catch { return; }
    if (msg.type === "ping") return;
    if (msg.type === "command") {
      await handleCommand(msg);
    } else if (msg.type === "error") {
      console.error("relay error:", msg.error);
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
    } else {
      await sendResult(id, { ok: false, error: "unknown action: " + action });
    }
  } catch (e) {
    await sendResult(id, { ok: false, error: String(e && e.message ? e.message : e) });
  }
}

// Persistent tabs: a client can open a tab once, then run several commands in it.
// Tabs are background tabs so the user's browsing is not interrupted.
const heldTabs = new Map();

async function doTabs(params) {
  const action = params.action || "list";
  if (action === "open") {
    const url = params.url || "about:blank";
    const tab = await chrome.tabs.create({ url, active: false });
    heldTabs.set(String(tab.id), tab.id);
    return { ok: true, tabs: [{ tab_id: String(tab.id), url, title: "" }] };
  }
  if (action === "close") {
    const id = String(params.tab_id ?? "");
    const realId = heldTabs.get(id);
    if (realId !== undefined) {
      try { await chrome.tabs.remove(realId); } catch (e) {}
      heldTabs.delete(id);
      return { ok: true, tabs: [] };
    }
    return { ok: false, error: "unknown tab_id" };
  }
  const list = [];
  for (const [id, realId] of heldTabs) {
    try {
      const tab = await chrome.tabs.get(realId);
      list.push({ tab_id: id, url: tab.url || "", title: tab.title || "" });
    } catch (e) {
      heldTabs.delete(id);
    }
  }
  return { ok: true, tabs: list };
}

async function doEval(params) {
  const id = String(params.tab_id ?? "");
  const realId = heldTabs.get(id);
  if (realId === undefined) return { ok: false, error: "unknown tab_id; open it with tabs.open first" };
  const expression = params.expression;
  if (!expression) return { ok: false, error: "expression required" };
  try {
    const [res] = await chrome.scripting.executeScript({
      target: { tabId: realId },
      func: (code) => {
        const serialize = (value) => {
          const seen = new WeakSet();
          const walk = (v, depth) => {
            if (v === null) return null;
            if (v === undefined) return null;
            if (typeof v === "string" || typeof v === "boolean") return v;
            if (typeof v === "number") return Number.isFinite(v) ? v : String(v);
            if (typeof v === "bigint") return v + "n";
            if (typeof v === "symbol") return v.toString();
            if (typeof v === "function") return "[Function " + (v.name || "anonymous") + "]";
            if (depth > 25) return "[…]";
            if (typeof v === "object") {
              if (seen.has(v)) return "[Circular]";
              seen.add(v);
              if (v instanceof Error) return { name: v.name, message: v.message };
              if (v instanceof Date) return Number.isNaN(v.getTime()) ? "Invalid Date" : v.toISOString();
              if (typeof v.nodeType === "number" && typeof v.nodeName === "string") {
                return "<" + String(v.localName || v.nodeName).toLowerCase() + (v.id ? "#" + v.id : "") + ">";
              }
              const out = Array.isArray(v) ? [] : {};
              for (const key of Object.keys(v).slice(0, 1000)) {
                try { out[key] = walk(v[key], depth + 1); }
                catch (e) { out[key] = "[Thrown: " + (e && e.message || e) + "]"; }
              }
              seen.delete(v);
              return out;
            }
            return String(v);
          };
          return walk(value, 0);
        };
        try {
          const fn = new Function('"use strict"; return (' + code + ');');
          return { ok: true, value: serialize(fn()) };
        } catch (e) {
          return { ok: false, error: String(e && e.message || e) };
        }
      },
      args: [expression],
    });
    return (res && res.result) || { ok: false, error: "no eval result" };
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
    const outcome = (result && result[0] && result[0].result) || "continued";
    return { ok: true, outcome };
  } catch (e) {
    return { ok: false, error: String(e && e.message ? e.message : e) };
  }
}

connect();