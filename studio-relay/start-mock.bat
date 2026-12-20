@echo off
rem Development: starts the mock ACE Music in its own window, then the relay in front of it.
rem The relay keeps its settings in ..\.tools\relay-dev-config (not your real ones).
setlocal
cd /d "%~dp0"
chcp 65001 >nul
set "ARCH=amd64"
if /I "%PROCESSOR_ARCHITECTURE%"=="ARM64" set "ARCH=arm64"
set "RELAY=dist\studio-relay-windows-%ARCH%.exe"
set "MOCK=dist\dev\mockace-windows-%ARCH%.exe"
set "CFG=%~dp0..\.tools\relay-dev-config"
if not exist "%RELAY%" (
  echo Run build.bat first.
  pause
  exit /b 1
)
if not exist "%MOCK%" (
  echo Run build.bat first.
  pause
  exit /b 1
)
rem --exact: if port 23790 is taken (something else is using it), stop instead of moving to another port.
start "mockace (mock ACE Music)" "%MOCK%" --port 23790 --exact
timeout /t 1 /nobreak >nul
"%RELAY%" serve --upstream http://127.0.0.1:23790 --pair --config "%CFG%"
echo.
echo The relay stopped. Close the "mockace" window too.
pause
