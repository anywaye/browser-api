// background.js — browser-api MV3 service worker
const DEFAULT_PORT = 19999;
let ws = null;
let reconnectTimer = null;
let reconnectDelay = 1000;
const MAX_RECONNECT_DELAY = 30000;
let pairingCode = null;
let connected = false;

// Keep the service worker alive. Chrome terminates idle MV3 workers after ~30s.
// setInterval keeps it awake while running; the alarm is a fallback for
// suspended workers (minimum 1 min period in production, shorter in dev).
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

  ws.onerror = () => {
    // onclose will fire
  };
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
    } else {
      await sendResult(id, { ok: false, error: "unknown action: " + action });
    }
  } catch (e) {
    await sendResult(id, { ok: false, error: String(e && e.message ? e.message : e) });
  }
}

async function doFetch(params) {
  const url = params.url;
  const waitUntil = params.wait_until || "load";
  const timeoutMs = params.timeout_ms || 30000;
  const selector = params.selector || null;

  // Open a new tab
  const tab = await chrome.tabs.create({ url: "about:blank", active: false });
  const tabId = tab.id;

  try {
    // Navigate
    await chrome.tabs.update(tabId, { url });
    await waitForTabLoad(tabId, waitUntil, timeoutMs);

    // Extract HTML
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

    const html = (res && res.result) || "";
    const finalUrl = (await chrome.tabs.get(tabId)).url || url;
    const status = 200; // tabs API doesn't give HTTP status; best effort

    return { ok: true, html, final_url: finalUrl, status };
  } finally {
    try { await chrome.tabs.remove(tabId); } catch (e) {}
  }
}

function waitForTabLoad(tabId, waitUntil, timeoutMs) {
  return new Promise((resolve, reject) => {
    const timer = setTimeout(() => {
      chrome.tabs.onUpdated.removeListener(listener);
      // resolve anyway (partial load)
      resolve();
    }, timeoutMs);

    function listener(updatedTabId, info) {
      if (updatedTabId !== tabId) return;
      if (waitUntil === "load" && info.status === "complete") {
        clearTimeout(timer);
        chrome.tabs.onUpdated.removeListener(listener);
        // small delay for JS to settle
        setTimeout(resolve, 500);
      } else if (waitUntil === "domcontentloaded" && (info.status === "loading" || info.status === "complete")) {
        // resolve early
      }
    }
    chrome.tabs.onUpdated.addListener(listener);

    // If already complete
    chrome.tabs.get(tabId).then((t) => {
      if (t.status === "complete") {
        clearTimeout(timer);
        chrome.tabs.onUpdated.removeListener(listener);
        setTimeout(resolve, 300);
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

  // Inject overlay
  await chrome.scripting.executeScript({
    target: { tabId },
    func: (msg) => {
      const div = document.createElement("div");
      div.id = "__browser_api_handoff__";
      div.style.cssText = "position:fixed;top:0;left:0;right:0;bottom:0;z-index:2147483647;background:rgba(0,0,0,0.6);display:flex;align-items:center;justify-content:center;font-family:sans-serif;";
      div.innerHTML = `<div style="background:#fff;padding:24px;border-radius:12px;max-width:400px;text-align:center;"><p style="margin:0 0 16px;font-size:16px;">${msg}</p><button id="__ba_continue__" style="padding:10px 24px;font-size:16px;cursor:pointer;background:#2563eb;color:#fff;border:none;border-radius:8px;">Continue</button></div>`;
      document.body.appendChild(div);
      return new Promise((resolve) => {
        document.getElementById("__ba_continue__").addEventListener("click", () => {
          div.remove();
          resolve("continued");
        });
      });
    },
    args: [message],
  });

  return { ok: true, outcome: "continued" };
}

// Auto-connect on startup
connect();
