#!/bin/sh
# Development: starts the mock ACE Music in the background, then the relay in front of it.
# The relay keeps its settings in ../.tools/relay-dev-config (not your real ones).
cd "$(dirname "$0")" || exit 1

case "$(uname -s)" in
  Darwin) os=darwin ;;
  Linux) os=linux ;;
  MINGW*|MSYS*|CYGWIN*) os=windows ;;
  *) echo "Unsupported system: $(uname -s)"; exit 1 ;;
esac
case "$(uname -m)" in
  arm64|aarch64) arch=arm64 ;;
  x86_64|amd64) arch=amd64 ;;
  *) echo "Unsupported CPU: $(uname -m)"; exit 1 ;;
esac
ext=""
[ "$os" = "windows" ] && ext=".exe"
relay="dist/studio-relay-$os-$arch$ext"
mock="dist/dev/mockace-$os-$arch$ext"
if [ ! -x "$relay" ] || [ ! -x "$mock" ]; then
  echo "Run ./build.sh first."
  exit 1
fi

mkdir -p ../.tools
cfg="$(cd ../.tools && pwd)/relay-dev-config"

# --exact: if port 23790 is taken (something else is using it), stop instead of moving to another port.
"$mock" --port 23790 --exact &
mock_pid=$!
trap 'kill "$mock_pid" 2>/dev/null' EXIT INT TERM
sleep 1
"$relay" serve --upstream http://127.0.0.1:23790 --pair --config "$cfg"
