#!/bin/sh
# Starts the TABband relay. Your browser opens a page with the QR code to scan in the TABband app.
# Stop it with the "Stop the relay" button on that page (or Ctrl+C here).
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
"$exe" app
status=$?
# exit code 0 also means "it was already running, the page was opened again": say nothing then
if [ "$status" -ne 0 ]; then
  echo
  echo "The relay stopped with an error (exit code $status)."
fi
exit $status
