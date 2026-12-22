@echo off
rem Builds studio-relay for Windows, macOS and Linux into dist\ (with LICENSE, NOTICE and THIRD-PARTY-NOTICES).
rem The development mock (mockace) goes to dist\dev\ and is not part of what is handed out
rem (its name contains "ACE").
rem Needs Go 1.27 or newer (on PATH, or the copy in ..\.tools\go).
setlocal enabledelayedexpansion
cd /d "%~dp0"
if not defined VERSION set "VERSION=0.2.0"

where go >nul 2>nul
if errorlevel 1 (
  if exist "%~dp0..\.tools\go\bin\go.exe" (
    set "PATH=%~dp0..\.tools\go\bin;%PATH%"
    set "GOPATH=%~dp0..\.tools\gopath"
    set "GOMODCACHE=%~dp0..\.tools\gopath\pkg\mod"
    set "GOCACHE=%~dp0..\.tools\gocache"
    set "GOTELEMETRY=off"
  ) else (
    echo Go was not found. Install Go 1.27 or newer from https://go.dev/dl/
    pause
    exit /b 1
  )
)
set "GOTOOLCHAIN=local"
set "CGO_ENABLED=0"
if not exist dist mkdir dist
if not exist dist\dev mkdir dist\dev
rem older builds put the mock next to the relay
del /q dist\mockace-* >nul 2>nul
rem old builds must not stay among what is handed out (renamed or dropped targets)
del /q dist\studio-relay-* dist\tabband-relay-* dist\dev\mockace-* >nul 2>nul

set "FAILED=0"
copy /y THIRD-PARTY-NOTICES dist\THIRD-PARTY-NOTICES >nul
if errorlevel 1 set "FAILED=1"
copy /y LICENSE dist\LICENSE >nul
if errorlevel 1 set "FAILED=1"
copy /y NOTICE dist\NOTICE >nul
if errorlevel 1 set "FAILED=1"
for %%T in (windows-amd64 windows-arm64 darwin-arm64 darwin-amd64 linux-amd64 linux-arm64) do (
  for /f "tokens=1,2 delims=-" %%a in ("%%T") do (
    set "GOOS=%%a"
    set "GOARCH=%%b"
    set "EXT="
    if "%%a"=="windows" set "EXT=.exe"
    for %%P in (studio-relay mockace) do (
      set "OUT=dist\%%P-%%T!EXT!"
      if "%%P"=="mockace" set "OUT=dist\dev\%%P-%%T!EXT!"
      echo building !OUT!
      go build -trimpath -ldflags "-s -w -X main.version=%VERSION%" -o "!OUT!" ./cmd/%%P
      if errorlevel 1 set "FAILED=1"
    )
  )
)
rem The windowed build (no console window; it logs to relay.log in the settings folder).
rem Started with no arguments it opens the app page. Same program, different Windows subsystem.
set "GOOS=windows"
for %%A in (amd64 arm64) do (
  set "GOARCH=%%A"
  echo building dist\tabband-relay-windows-%%A.exe ^(windowed^)
  go build -trimpath -ldflags "-s -w -H windowsgui -X main.version=%VERSION%" -o "dist\tabband-relay-windows-%%A.exe" ./cmd/studio-relay
  if errorlevel 1 set "FAILED=1"
)
if "%FAILED%"=="1" (
  echo Build failed.
  pause
  exit /b 1
)
echo Done: dist\
if not "%NOPAUSE%"=="1" pause
exit /b 0
