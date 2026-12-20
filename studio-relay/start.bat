@echo off
rem Starts the relay and shows the pairing QR code. Double-click this file.
rem Close the window (or press Ctrl+C) to stop the relay.
setlocal
cd /d "%~dp0"
chcp 65001 >nul
set "ARCH=amd64"
if /I "%PROCESSOR_ARCHITECTURE%"=="ARM64" set "ARCH=arm64"
set "EXE=dist\studio-relay-windows-%ARCH%.exe"
if not exist "%EXE%" (
  echo "%EXE%" was not found.
  echo Run build.bat first to make it.
  echo.
  pause
  exit /b 1
)
"%EXE%" serve --pair
echo.
pause
