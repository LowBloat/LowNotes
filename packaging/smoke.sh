#!/usr/bin/env bash
# Opens LowNotes with settings of its own, and fails if it ends or reports an error.
# Usage: smoke.sh PICTURE COMMAND... (the picture of the screen is optional: "")
set -euo pipefail
picture=$1
shift
LOWNOTES_CONFIG_DIR=$(mktemp -d)
export LOWNOTES_CONFIG_DIR
"$@" &
program=$!
sleep "${SMOKE_SECONDS:-20}"
# Read before it is stopped, which may be reported too.
log=$(find "$LOWNOTES_CONFIG_DIR" -name lownotes.log -exec cat {} +)
if ! kill -0 "$program" 2>/dev/null; then
  echo "LowNotes ended by itself." >&2
  exit 1
fi
if [[ -n "$picture" ]]; then
  case "$(uname)" in
    Linux) import -window root "$picture" || true ;;
    Darwin) screencapture -x "$picture" || true ;;
  esac
fi
kill "$program"
wait "$program" || true
rm -rf "$LOWNOTES_CONFIG_DIR" || true
if ! grep -q "LowNotes started" <<< "$log" || grep "level=ERROR" <<< "$log"; then
  echo "LowNotes did not start well." >&2
  exit 1
fi
