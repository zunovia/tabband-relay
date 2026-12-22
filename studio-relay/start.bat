@echo off
rem Starts the TABband relay. Double-click this file.
rem Your browser opens a page with the QR code to scan in the TABband app.
rem There is no window to keep open: use the "Stop the relay" button on that page to stop it.
setlocal
cd /d "%~dp0"
set "ARCH=amd64"
if /I "%PROCESSOR_ARCHITECTURE%"=="ARM64" set "ARCH=arm64"
set "EXE=dist\tabband-relay-windows-%ARCH%.exe"
if not exist "%EXE%" (
  echo "%EXE%" was not found.
  echo Run build.bat first to make it.
  echo.
  pause
  exit /b 1
)
start "" "%EXE%"
