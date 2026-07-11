#!/usr/bin/env bash
# run.sh — build the Spotter demo GIF/MP4 end-to-end.
# 1. Start the fixture server (Node HTTP, no deps)
# 2. Run the Playwright recorder
# 3. Transcode webm → gif + mp4 via ffmpeg
# 4. Clean up
#
# The recorder reuses the portfolio checkout's Playwright + Chromium install so
# spotter itself stays dep-clean.

set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$HERE/../../.." && pwd)"
OUT_DIR="$REPO_ROOT/docs/assets/readme"
PORT="${SPOTTER_FIXTURE_PORT:-4712}"

command -v ffmpeg >/dev/null 2>&1 || {
  echo "ffmpeg not on PATH" >&2
  exit 1
}
# tsx runs the TypeScript recorder + fixture. Prefers the checkout's install
# (via SPOTTER_TSX or SPOTTER_PLAYWRIGHT_ROOT/node_modules/.bin/tsx), then
# falls back to a global tsx.
SPOTTER_TSX="${SPOTTER_TSX:-}"
SPOTTER_PLAYWRIGHT_ROOT="${SPOTTER_PLAYWRIGHT_ROOT:-$REPO_ROOT/../portfolio}"
if [[ -z "$SPOTTER_TSX" && -x "$SPOTTER_PLAYWRIGHT_ROOT/node_modules/.bin/tsx" ]]; then
  SPOTTER_TSX="$SPOTTER_PLAYWRIGHT_ROOT/node_modules/.bin/tsx"
fi
if [[ -z "$SPOTTER_TSX" ]]; then
  SPOTTER_TSX="$(command -v tsx || true)"
fi
if [[ -z "$SPOTTER_TSX" ]]; then
  echo "tsx not found; set SPOTTER_TSX or install: npm i -g tsx" >&2
  exit 1
fi
TSX="$SPOTTER_TSX"

mkdir -p "$OUT_DIR"

echo "[demo] starting fixture on port $PORT"
SPOTTER_FIXTURE_PORT="$PORT" "$TSX" "$HERE/fixture-server.ts" &
FIXTURE_PID=$!

cleanup() {
  if [[ -n "${FIXTURE_PID:-}" ]] && kill -0 "$FIXTURE_PID" 2>/dev/null; then
    kill "$FIXTURE_PID" 2>/dev/null || true
    wait "$FIXTURE_PID" 2>/dev/null || true
  fi
}
trap cleanup EXIT INT TERM

sleep 1

echo "[demo] running recorder"
SPOTTER_FIXTURE_PORT="$PORT" "$TSX" "$HERE/record.ts"

echo "[demo] transcoding webm → gif + mp4"
# GIF: 12fps at 900px width keeps the file under 3 MB. Bayer dithering + diff
# palette handles the mostly-static console panel efficiently.
ffmpeg -y -i "$OUT_DIR/spotter-demo.webm" \
  -vf "fps=12,scale=900:-2:flags=lanczos,split[a][b];[a]palettegen=stats_mode=diff[p];[b][p]paletteuse=dither=bayer:bayer_scale=5" \
  "$OUT_DIR/spotter-demo.gif" 2>&1 | tail -1

# MP4: full res + 30 fps for the portfolio video card.
ffmpeg -y -i "$OUT_DIR/spotter-demo.webm" \
  -movflags +faststart -pix_fmt yuv420p \
  -vf "scale=trunc(iw/2)*2:trunc(ih/2)*2,fps=30" \
  -c:v libx264 -crf 22 -preset medium "$OUT_DIR/spotter-demo.mp4" 2>&1 | tail -1

echo "[demo] done"
ls -la "$OUT_DIR"/spotter-demo.{gif,mp4,png,webm}
