#!/usr/bin/env sh
set -e

# Install browser-api (relay + Python client).
# Usage: curl -fsSL https://raw.githubusercontent.com/anywaye/browser-api/master/install.sh | sh

REPO="anywaye/browser-api"
BRANCH="${BROWSER_API_BRANCH:-master}"

# 1. Build/install the Go relay binary
if command -v go >/dev/null 2>&1; then
  echo "Building relay from source..."
  # (assumes source checkout; for curl install, download prebuilt binary)
  echo "For source builds, run: cd relay && go build -o ~/.local/bin/browser-api ."
else
  echo "Go not found. Download a prebuilt binary from https://github.com/$REPO/releases"
fi

# 2. Install Python client
if command -v uv >/dev/null 2>&1; then
  uv tool install "git+https://github.com/${REPO}@${BRANCH}#subdirectory=client" --force 2>/dev/null || true
elif command -v pipx >/dev/null 2>&1; then
  pipx install "git+https://github.com/${REPO}@${BRANCH}#subdirectory=client" --force 2>/dev/null || true
else
  python3 -m pip install --user "git+https://github.com/${REPO}@${BRANCH}#subdirectory=client" 2>/dev/null || true
fi

echo ""
echo "Next steps:"
echo "  1. Load the extension in Chrome:"
echo "     chrome://extensions -> Developer mode -> Load unpacked -> select the extension/ directory"
echo "  2. Run: browser-api pair  (prints a code)"
echo "  3. Enter the code in the extension's Options page"
echo "  4. Run: browser-api status  (verify 'connected')"
echo ""
echo "Then use from Python:"
echo "  from browser_api import fetch, status"
echo "  print(status())"
echo "  result = fetch('https://example.com')"
echo "  print(result['html'][:500])"
