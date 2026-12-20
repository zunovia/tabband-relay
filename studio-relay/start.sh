#!/bin/sh
# Starts the relay and shows the pairing QR code. Press Ctrl+C to stop.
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
exe="dist/studio-relay-$os-$arch"
[ "$os" = "windows" ] && exe="$exe.exe"

if [ ! -x "$exe" ]; then
  echo "$exe was not found."
  echo "Run ./build.sh first to make it."
  exit 1
fi
"$exe" serve --pair
status=$?
echo
echo "The relay stopped (exit code $status)."
exit $status
