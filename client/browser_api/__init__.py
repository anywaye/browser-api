"""browser-api Python client: use your real Chrome browser as an API."""

import json
import os
import shutil
import subprocess
import time
import urllib.request
import urllib.error

DEFAULT_PORT = 19999
DEFAULT_BASE = f"http://127.0.0.1:{DEFAULT_PORT}"


def _base_url(port=None):
    if port is None:
        port = int(os.environ.get("BROWSER_API_PORT", DEFAULT_PORT))
    return f"http://127.0.0.1:{port}"


def _relay_binary():
    """Find the browser-api binary."""
    p = shutil.which("browser-api")
    if p:
        return p
    home = os.path.expanduser("~")
    candidate = os.path.join(home, ".local", "bin", "browser-api")
    if os.path.isfile(candidate) and os.access(candidate, os.X_OK):
        return candidate
    return None


def ensure_relay(port=None):
    """Ensure the relay is running. Start it if not. Returns True if running."""
    if port is None:
        port = int(os.environ.get("BROWSER_API_PORT", DEFAULT_PORT))
    base = f"http://127.0.0.1:{port}"
    # Check if already running
    try:
        with urllib.request.urlopen(f"{base}/health", timeout=2) as r:
            if r.status == 200:
                return True
    except Exception:
        pass
    # Start it
    binary = _relay_binary()
    if not binary:
        return False
    try:
        subprocess.Popen(
            [binary, "serve", "--port", str(port)],
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            start_new_session=True,
        )
        for _ in range(20):
            time.sleep(0.5)
            try:
                with urllib.request.urlopen(f"{base}/health", timeout=2) as r:
                    if r.status == 200:
                        return True
            except Exception:
                continue
    except Exception:
        pass
    return False


def status(port=None):
    """Return relay + extension status dict. Auto-starts relay if needed."""
    ensure_relay(port)
    url = f"{_base_url(port)}/status"
    try:
        with urllib.request.urlopen(url, timeout=5) as r:
            return json.loads(r.read())
    except Exception as e:
        return {"connected": False, "error": str(e)}


def fetch(url, *, wait_until="load", timeout_ms=30000, selector=None, auto_handoff=True, port=None):
    """Fetch a URL using the real browser. Auto-starts relay if needed."""
    ensure_relay(port)
    base = _base_url(port)
    payload = {"url": url, "wait_until": wait_until, "timeout_ms": timeout_ms, "auto_handoff": auto_handoff}
    if selector:
        payload["selector"] = selector
    data = json.dumps(payload).encode()
    req = urllib.request.Request(
        f"{base}/fetch", data=data, headers={"Content-Type": "application/json"}, method="POST"
    )
    try:
        with urllib.request.urlopen(req, timeout=310) as r:
            return json.loads(r.read())
    except urllib.error.HTTPError as e:
        try:
            return json.loads(e.read())
        except Exception:
            return {"ok": False, "error": f"HTTP {e.code}: {e.reason}"}
    except Exception as e:
        return {"ok": False, "error": str(e)}


def handoff(tab_id=None, message="Please complete the action, then click Continue.", port=None):
    """Trigger a handoff (captcha/login) in the browser. Blocks until user clicks Continue."""
    ensure_relay(port)
    base = _base_url(port)
    payload = {"message": message}
    if tab_id is not None:
        payload["tab_id"] = tab_id
    data = json.dumps(payload).encode()
    req = urllib.request.Request(
        f"{base}/handoff", data=data, headers={"Content-Type": "application/json"}, method="POST"
    )
    try:
        with urllib.request.urlopen(req, timeout=310) as r:
            return json.loads(r.read())
    except urllib.error.HTTPError as e:
        try:
            return json.loads(e.read())
        except Exception:
            return {"ok": False, "error": f"HTTP {e.code}: {e.reason}"}
    except Exception as e:
        return {"ok": False, "error": str(e)}

def tabs(action="list", *, url=None, tab_id=None, profile=None, read_only=False, keep_open=False, timeout_ms=30000, port=None):
    """Open/list/close tabs. profile='isolated' uses incognito; read_only refuses input."""
    ensure_relay(port)
    payload = {"action": action, "timeout_ms": timeout_ms}
    if url is not None:
        payload["url"] = url
    if tab_id is not None:
        payload["tab_id"] = tab_id
    if profile is not None:
        payload["profile"] = profile
    if read_only:
        payload["read_only"] = True
    if keep_open:
        payload["keep_open"] = True
    req = urllib.request.Request(
        f"{_base_url(port)}/tabs", data=json.dumps(payload).encode(),
        headers={"Content-Type": "application/json"}, method="POST",
    )
    try:
        with urllib.request.urlopen(req, timeout=timeout_ms / 1000 + 10) as r:
            return json.loads(r.read())
    except Exception as e:
        return {"ok": False, "error": str(e)}


def eval_js(tab_id, expression, *, timeout_ms=30000, port=None):
    """Run a JS expression in a held tab; returns a JSON-safe {ok, value, error}."""
    ensure_relay(port)
    payload = {"tab_id": tab_id, "expression": expression, "timeout_ms": timeout_ms}
    req = urllib.request.Request(
        f"{_base_url(port)}/eval", data=json.dumps(payload).encode(),
        headers={"Content-Type": "application/json"}, method="POST",
    )
    try:
        with urllib.request.urlopen(req, timeout=timeout_ms / 1000 + 10) as r:
            return json.loads(r.read())
    except Exception as e:
        return {"ok": False, "error": str(e)}


def _post(path, payload, timeout_s):
    ensure_relay(payload.get("port"))
    req = urllib.request.Request(
        f"{_base_url(payload.get('port'))}{path}",
        data=json.dumps({k: v for k, v in payload.items() if k != "port"}).encode(),
        headers={"Content-Type": "application/json"}, method="POST",
    )
    try:
        with urllib.request.urlopen(req, timeout=timeout_s) as r:
            return json.loads(r.read())
    except Exception as e:
        return {"ok": False, "error": str(e)}


def navigate(tab_id, url, *, client="default", wait_until="load", timeout_ms=30000, port=None):
    """Load a URL in a held tab and wait for load. Returns {ok, result, error}."""
    return _post("/navigate", {"client": client, "tab_id": tab_id, "url": url,
                               "wait_until": wait_until, "timeout_ms": timeout_ms, "port": port},
                 timeout_ms / 1000 + 10)


def wait_for(tab_id, *, client="default", selector=None, text=None, timeout_ms=30000, port=None):
    """Wait for a selector, text, or complete load in a held tab."""
    return _post("/wait_for", {"client": client, "tab_id": tab_id, "selector": selector,
                               "text": text, "timeout_ms": timeout_ms, "port": port},
                 timeout_ms / 1000 + 10)


def snapshot(tab_id, *, client="default", within=None, find=None, depth=12, context=1,
             limit=120, interactive=False, timeout_ms=30000, port=None):
    """Return a bounded role/name outline with stable refs and a generation."""
    return _post("/snapshot", {"client": client, "tab_id": tab_id, "within": within,
                               "find": find, "depth": depth, "context": context,
                               "limit": limit, "interactive": interactive,
                               "timeout_ms": timeout_ms, "port": port},
                 timeout_ms / 1000 + 10)


def input(tab_id, action, *, client="default", ref=None, value=None, generation=None, timeout_ms=30000, port=None):
    """Act on one snapshot ref; pass generation to detect stale refs."""
    return _post("/input", {"client": client, "tab_id": tab_id, "action": action,
                            "ref": ref, "value": value, "generation": generation,
                            "timeout_ms": timeout_ms, "port": port},
                 timeout_ms / 1000 + 10)


def version(port=None):
    """Return relay protocol, version and extension capabilities."""
    ensure_relay(port)
    try:
        with urllib.request.urlopen(f"{_base_url(port)}/version", timeout=5) as r:
            return json.loads(r.read())
    except Exception as e:
        return {"error": str(e)}


def screenshot(tab_id, *, format="png", quality=80, full_page=False, selector=None, pdf=False, timeout_ms=30000, port=None):
    """Capture a held tab, an element, or print to PDF; returns base64 data."""
    return _post("/screenshot", {"tab_id": tab_id, "format": format, "quality": quality,
                                 "full_page": full_page, "selector": selector, "pdf": pdf,
                                 "timeout_ms": timeout_ms, "port": port},
                 timeout_ms / 1000 + 10)


def console(tab_id, action="read", *, timeout_ms=30000, port=None):
    """Start, read or stop console capture for a held tab."""
    return _post("/console", {"tab_id": tab_id, "action": action,
                              "timeout_ms": timeout_ms, "port": port},
                 timeout_ms / 1000 + 10)


def network(tab_id, action="read", *, timeout_ms=30000, port=None):
    """Start, read or stop network event capture for a held tab."""
    return _post("/network", {"tab_id": tab_id, "action": action,
                              "timeout_ms": timeout_ms, "port": port},
                 timeout_ms / 1000 + 10)


__all__ = ["fetch", "status", "pair", "handoff", "tabs", "eval_js",
           "navigate", "wait_for", "snapshot", "input", "version",
           "screenshot", "console", "network",
           "ensure_relay", "DEFAULT_PORT"]