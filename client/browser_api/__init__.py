"""browser-api Python client: use your real Chrome browser as an API."""

import json
import os
import urllib.request
import urllib.error

DEFAULT_PORT = 19999
DEFAULT_BASE = f"http://127.0.0.1:{DEFAULT_PORT}"


def _base_url(port=None):
    if port is None:
        port = int(os.environ.get("BROWSER_API_PORT", DEFAULT_PORT))
    return f"http://127.0.0.1:{port}"


def status(port=None):
    """Return relay + extension status dict."""
    url = f"{_base_url(port)}/status"
    try:
        with urllib.request.urlopen(url, timeout=5) as r:
            return json.loads(r.read())
    except Exception as e:
        return {"connected": False, "error": str(e)}


def fetch(url, *, wait_until="load", timeout_ms=30000, selector=None, port=None):
    """Fetch a URL using the real browser. Returns dict with html, final_url, status, ok, error."""
    base = _base_url(port)
    payload = {"url": url, "wait_until": wait_until, "timeout_ms": timeout_ms}
    if selector:
        payload["selector"] = selector
    data = json.dumps(payload).encode()
    req = urllib.request.Request(
        f"{base}/fetch", data=data, headers={"Content-Type": "application/json"}, method="POST"
    )
    try:
        with urllib.request.urlopen(req, timeout=(timeout_ms / 1000.0) + 10) as r:
            return json.loads(r.read())
    except urllib.error.HTTPError as e:
        try:
            return json.loads(e.read())
        except Exception:
            return {"ok": False, "error": f"HTTP {e.code}: {e.reason}"}
    except Exception as e:
        return {"ok": False, "error": str(e)}


def pair(port=None):
    """Get a pairing code from the relay."""
    base = _base_url(port)
    try:
        with urllib.request.urlopen(f"{base}/pair", timeout=5) as r:
            return json.loads(r.read())
    except Exception as e:
        return {"error": str(e)}

__all__ = ["fetch", "status", "pair", "DEFAULT_PORT"]
