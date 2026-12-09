# browser-api

Use your real Chrome browser as an API. Fetch any web page (including
JavaScript-rendered SPAs, bot-walled pages, and login-gated content) as clean
HTML/Markdown, using your actual browser session — cookies, logins, and solved
captchas all carry over.

An open-source, minimal alternative to heavier browser-automation tools.
MIT licensed.

## Why

Most "fetch this URL" tools use a headless browser with a clean profile. That
fails on:
- JavaScript-rendered SPAs (content not in initial HTML)
- Bot protection (Cloudflare, DataDome, PerimeterX)
- Login-gated or captcha-protected pages

browser-api drives **your real Chrome** through a tiny extension, so the page
sees your real browser, your cookies, and your solved captchas. No bundled
Chromium, no 300 MB download.

## Architecture

```
┌─────────────┐  WebSocket   ┌──────────────┐   HTTP    ┌─────────────┐
│  Chrome     │ ◄──────────► │  Go relay    │ ◄────────► │  any client │
│  (extension)│  commands/   │  browser-api │  POST /fetch│  (Python,   │
│  real session│  results    │  localhost   │  GET /status│   Node, Go) │
└─────────────┘              └──────────────┘           └─────────────┘
```

- **Relay** (Go): single static binary. HTTP API for consumers, WebSocket for the extension.
- **Extension** (MV3, JS): connects to the relay, executes fetch/handoff commands in your real Chrome.
- **Client** (Python, more languages coming): thin HTTP wrapper.

## Install

```bash
# 1. Install the relay binary + Python client
curl -fsSL https://raw.githubusercontent.com/anywaye/browser-api/master/install.sh | sh

# 2. Load the extension in Chrome
#    chrome://extensions -> Developer mode -> Load unpacked -> select extension/ dir

# 3. Pair
browser-api pair          # prints a code
# Enter the code in the extension's Options page

# 4. Verify
browser-api status
```

## Usage (Python)

```python
from browser_api import fetch, status

print(status())
# {'connected': True, 'browser': 'Chrome', 'paired': True, 'version': '0.1.0'}

result = fetch("https://example.com")
print(result["html"][:500])
print(result["final_url"], result["status"])
```

## HTTP API

Any language can use the relay directly:

```bash
# Status
curl http://127.0.0.1:19999/status

# Fetch
curl -X POST http://127.0.0.1:19999/fetch \
  -H "Content-Type: application/json" \
  -d '{"url": "https://example.com", "wait_until": "load", "timeout_ms": 30000}'
```

## Features (v0.1)

- **Fetch URL → rendered HTML** (JavaScript rendered, waits for load)
- **Handoff** for captchas/logins (user solves, then continues)
- **Status check** (is the extension connected?)
- **Pairing** (one-time setup)

## Browser control primitives

The relay also exposes tab-scoped primitives, extracted from
[OpenCode Browse](https://github.com/anomalyco/browse) (MIT). They are the base
for building site-specific tools without owning another browser:

```bash
# Persistent background tabs (chained commands, not closed after each fetch)
curl -X POST http://127.0.0.1:19999/tabs \
  -H 'Content-Type: application/json' \
  -d '{"action":"open","url":"https://example.com"}'
curl -X POST http://127.0.0.1:19999/tabs \
  -H 'Content-Type: application/json' -d '{"action":"list"}'

# JS eval in a held tab; result is JSON-safe and bounded
curl -X POST http://127.0.0.1:19999/eval \
  -H 'Content-Type: application/json' \
  -d '{"tab_id":"<from tabs.open>","expression":"document.title"}'
```

### Control primitives

The relay announces its protocol and capabilities at `GET /version`; the extension
sends the same in its WebSocket hello. Every command accepts an optional `client`
so multiple consumers can share one extension without colliding on tab ids.

```bash
# Load a URL in a held tab and wait for load
curl -X POST http://127.0.0.1:19999/navigate \
  -H 'Content-Type: application/json' \
  -d '{"client":"reach","tab_id":"<id>","url":"https://example.com"}'

# Wait for a selector, text, or load state
curl -X POST http://127.0.0.1:19999/wait_for \
  -H 'Content-Type: application/json' \
  -d '{"client":"reach","tab_id":"<id>","selector":"h1"}'

# Bounded role/name outline with stable element refs and a generation
curl -X POST http://127.0.0.1:19999/snapshot \
  -H 'Content-Type: application/json' \
  -d '{"client":"reach","tab_id":"<id>"}'

# Act on one ref: click, fill, type, press, select
curl -X POST http://127.0.0.1:19999/input \
  -H 'Content-Type: application/json' \
  -d '{"client":"reach","tab_id":"<id>","action":"click","ref":"e0"}'
```

Python client: `version()`, `navigate()`, `wait_for()`, `snapshot()`, `input()`.
### Observability and capture

```bash
# Console events (start, read, stop)
curl -X POST http://127.0.0.1:19999/console \
  -H 'Content-Type: application/json' -d '{"tab_id":"<id>","action":"start"}'
curl -X POST http://127.0.0.1:19999/console \
  -H 'Content-Type: application/json' -d '{"tab_id":"<id>","action":"read"}'

# Network events (start, read, stop)
curl -X POST http://127.0.0.1:19999/network \
  -H 'Content-Type: application/json' -d '{"tab_id":"<id>","action":"start"}'

# Screenshot as base64 PNG
curl -X POST http://127.0.0.1:19999/screenshot \
  -H 'Content-Type: application/json' -d '{"tab_id":"<id>","format":"png"}'
```

Python client: `console()`, `network()`, `screenshot()`.

### Backpressure, errors and health

The relay applies Agent Reach-style backpressure: at most 2 concurrent commands
per origin and 4 overall (`BROWSER_API_SITE_SLOTS`, `BROWSER_API_GLOBAL_SLOTS`).
An optional `BROWSER_API_PACE_MS` puts a gap between searches on the same site;
a command waits up to `BROWSER_API_QUEUE_WAIT_MS` (default 120 s) then returns
`BUSY`. Failures carry a structured code clients can branch on:

`BAD_INPUT`, `NEED_SETUP`, `NEED_LOGIN`, `PLATFORM_BLOCKED`, `RATE_LIMITED`,
`BUSY`, `TIMEOUT`, `UPSTREAM_BROKEN`, `STALE_REF`, `READ_ONLY`.

`GET /doctor` reports relay/extension/token state, protocol version and
capabilities, active limits, and the error-code list.
### Security and sessions

The relay accepts extension WebSocket connections only from `chrome-extension://`
origins (optionally restricted with `BROWSER_API_EXTENSION_ORIGINS`), validates
loopback `Host` headers and `Sec-Fetch-Site`. Pairing exchanges a one-time code
for a random 32-byte token stored at `~/.config/browser-api/token` (0600);
every later hello must present it. Codes are created with `crypto/rand`, not
time-derived.

Pairing codes expire after 10 minutes. The relay challenges each connection with
a fresh nonce; the extension answers with an HMAC-SHA256 proof of that nonce and
`127.0.0.1:<port>/extension`, computed with its per-browser token. Tokens are
stored in `~/.config/browser-api/tokens.json` (0600) keyed by browser name, so a
token captured by a server on another port cannot be replayed.
Several browsers can be paired at once: the relay keys connections by browser
name, and commands accept `browser` to select one. Held tabs are grouped under
`browser-api/<client>` and closed after 15 minutes idle; `read_only: true` on
`tabs.open` makes a tab refuse all input commands. Debugger attachments survive
service-worker restarts, and conflicts with DevTools or another extension
produce a clear error.
### Real browser vs isolated profile

`tabs.open` accepts `profile: "isolated"`, which opens the tab in Chrome's
incognito context (`chrome.tabs.create({ incognito: true })`). It is the same
browser process and the same relay — no second browser to manage — but a
separate cookie jar. Use `"isolated"` for risky or experimental sites; the
default is the user's real session.
`/fetch` stays backward compatible and is now a composition of these primitives:
a temporary held tab, load, extract, handoff if needed, close.

Python client:

```python
from browser_api import tabs, eval_js

tab = tabs("open", url="https://example.com")["tabs"][0]["tab_id"]
print(eval_js(tab, "document.title")["value"])
```

Reload the unpacked extension after upgrading: new commands are announced by the
service worker. The JSON-safe result serializer is adapted from Browse's
`browse-page/src/eval.rs`; no site-specific selectors are included here.
## What's NOT included (by design)

Screenshots, recordings, network capture, tab groups, CDP-level control, webmcp.
These are out of scope for v0.1. The focus is one thing: **read any web page
using your real browser.**

## License

MIT

## Credits

Inspired by [OpenCode Browse](https://github.com/anomalyco/browse) (MIT).
We learned from their pairing, reconnection, and MV3 lifecycle patterns, but
built a minimal, HTTP-first implementation focused on fetching.