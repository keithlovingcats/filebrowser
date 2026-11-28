@echo off
rem Local merge instance: http://127.0.0.1:8080. First run creates parts\, data\ and config.yaml.
setlocal
cd /d "%~dp0"

set "EXE="
if exist "filebrowser-windows.exe" set "EXE=filebrowser-windows.exe"
if not defined EXE (
  echo [!] filebrowser-windows.exe is missing. Copy it next to this script first
  echo     ^(built on the Mac by `make deploy`^).
  pause
  exit /b 1
)

if not exist "parts" mkdir "parts"
if not exist "data" mkdir "data"

set "PARTS=%~dp0parts"
set "PARTS=%PARTS:\=/%"
if not exist "config.yaml" (
  powershell -NoProfile -ExecutionPolicy Bypass -File "%~dp0make-config.ps1" -Parts "%PARTS%"
  if errorlevel 1 (
    pause
    exit /b 1
  )
)

echo Starting %EXE% in its own window. Close that window to stop it.
start "filebrowser" "%~dp0%EXE%" -c "%~dp0config.yaml"
timeout /t 2 /nobreak >nul
start "" http://127.0.0.1:8080
