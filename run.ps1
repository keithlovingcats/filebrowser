<#
.SYNOPSIS
  Build and run the relay fork on Windows.

.DESCRIPTION
  Default mode builds the frontend and a native filebrowser.exe, then runs it
  in the foreground on http://127.0.0.1:8080 - this is the "local" role used
  to merge parts. With -Docker it builds the same linux/amd64 image as run.sh
  and runs it in the background through Docker Desktop (needs Linux containers).

  No `make` or Git Bash is needed: the few make targets that matter
  (build-frontend, embed-frontend, build-backend) are reproduced here.

.EXAMPLE
  .\run.ps1                 build if needed, then run natively
  .\run.ps1 -Rebuild        force a full rebuild (npm ci + frontend + backend)
  .\run.ps1 -Port 9000      run natively on another port
  .\run.ps1 -AdminPassword s3cret   set the admin password in the generated config
  .\run.ps1 -Docker         build the linux/amd64 image and run it in Docker
  .\run.ps1 -Docker -Stop   stop the Docker container
  .\run.ps1 -Docker -Logs   follow the Docker container log
  .\run.ps1 -Docker -Save   docker save the image to backend\dist\relay\filebrowser-relay-linux-amd64.tar

  Generated on first run and safe to edit: run\config.yaml (native) or
  data\config.yaml (Docker). The default source directory is .\files.
#>
param(
  [switch]$Docker,
  [switch]$Rebuild,
  [switch]$Stop,
  [switch]$Logs,
  [switch]$Save,
  [switch]$BuildOnly,
  [int]$Port = 8080,
  [string]$Bind = '127.0.0.1',
  [string]$AdminPassword = ""
)

$ErrorActionPreference = 'Stop'
$Root = Split-Path -Parent $MyInvocation.MyCommand.Path
Set-Location $Root
$Image = 'filebrowser-relay:linux-amd64'
$Project = 'filebrowser-relay'

function Say($msg) { Write-Host "==> $msg" -ForegroundColor Cyan }
function Need($cmd, $hint) {
  if (-not (Get-Command $cmd -ErrorAction SilentlyContinue)) {
    Write-Error "missing $cmd - $hint"; exit 1
  }
}
function Invoke-Checked([string]$Exe, [string[]]$Arguments, [string]$What = $Exe) {
  & $Exe @Arguments
  if ($LASTEXITCODE -ne 0) { Write-Error "$What failed with exit code $LASTEXITCODE"; exit 1 }
}
# Windows PowerShell 5.1 turns redirected native stderr into error records, which
# $ErrorActionPreference='Stop' would treat as fatal. Route redirection through
# cmd instead: Cmd merges stderr into the output, Test-Exit only reports success.
# cmd on Windows, sh elsewhere (lets the Docker path run on macOS/Linux too).
$script:Shell = if ($env:OS -eq 'Windows_NT') { @('cmd', '/c') } else { @('sh', '-c') }
$script:DevNull = if ($env:OS -eq 'Windows_NT') { 'nul' } else { '/dev/null' }
function Cmd([string]$Line) { $sh = $script:Shell; return @(&$sh[0] $sh[1] $Line) }
function Test-Exit([string]$Line) { $sh = $script:Shell; $null = &$sh[0] $sh[1] $Line; return ($LASTEXITCODE -eq 0) }
function Test-PortBusy([string]$Address, [int]$TcpPort) {
  try {
    $c = New-Object System.Net.Sockets.TcpClient
    $c.Connect($Address, $TcpPort); $c.Close(); return $true
  } catch { return $false }
}
function Short-Sha {
  $sha = Cmd 'git rev-parse --short HEAD 2>$($script:DevNull)'
  if ($LASTEXITCODE -ne 0 -or -not $sha) { return 'dev' }
  return "$sha".Trim()
}
function New-Password {
  $bytes = New-Object byte[] 12
  [System.Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($bytes)
  return [Convert]::ToBase64String($bytes).Replace('+', '').Replace('/', '').TrimEnd('=')
}

# ---- build steps (shared by native and Docker mode) ----------------------
function Build-Frontend {
  Need node 'Node 26+ (https://nodejs.org)'
  Need npm 'comes with Node'
  $major = [int]((node --version).TrimStart('v').Split('.')[0])
  if ($major -lt 24) { Write-Warning "Node $major is older than the project requires (24.15+ or 26+); the build may fail" }
  Push-Location (Join-Path $Root 'frontend')
  try {
    if ($Rebuild -or -not (Test-Path (Join-Path $Root 'frontend/node_modules'))) {
      Say 'installing frontend dependencies (npm ci)'
      Invoke-Checked npm @('ci') 'npm ci'
    }
    Say 'building frontend'
    Invoke-Checked npm @('run', 'build') 'npm run build'
  } finally { Pop-Location }
}

function Embed-Frontend {
  Say 'embedding frontend into the backend'
  $dist = Join-Path $Root 'backend/internal/web/dist'
  New-Item -ItemType Directory -Force -Path $dist | Out-Null
  Get-ChildItem -Force $dist | Where-Object { $_.Name -notin @('.gitkeep', 'config.generated.yaml') } | Remove-Item -Recurse -Force
  Copy-Item -Path (Join-Path $Root 'frontend/dist/*') -Destination $dist -Recurse -Force
}

function Build-Backend([string]$GoOs, [string]$Out) {
  Need go 'https://go.dev/dl/ (version from backend/go.mod)'
  $sha = Short-Sha
  $ld = "-s -w -X github.com/gtsteffaniak/filebrowser/backend/internal/version.Version=relay-$sha -X github.com/gtsteffaniak/filebrowser/backend/internal/version.CommitSHA=$sha"
  Say "compiling $GoOs binary -> $Out"
  $env:CGO_ENABLED = '0'
  $env:GOOS = $GoOs
  Push-Location (Join-Path $Root 'backend')
  try {
    Invoke-Checked go @('build', '-trimpath', '-tags', 'analytics', '-ldflags', $ld, '-o', $Out, '.') 'go build'
  } finally {
    Pop-Location
    Remove-Item Env:GOOS -ErrorAction SilentlyContinue
  }
}

# ---- config templates ------------------------------------------------------
function Write-Config([string]$Path, [int]$HttpPort, [string]$Listen, [string]$DbPath, [string]$CacheDir, [string]$SourcePath, [string]$SourceName) {
  if (Test-Path $Path) { return $false }
  $passwordLine = ''
  if ($AdminPassword -ne '') { $passwordLine = "      adminPassword: `"$AdminPassword`"`r`n" }
  $yml = @"
# Generated by run.ps1. Edit freely. Add more sources under server.sources.
http:
  port: $HttpPort
  listen: $Listen
server:
  database:
    path: "$DbPath"
  cacheDir: "$CacheDir"
  sources:
    - path: "$SourcePath"
      name: "$SourceName"
      config:
        rules:
          # Parts still downloading must not show up in the file list.
          - fileEndsWith: ".tmp"
auth:
  methods:
    password:
      enabled: true
      minLength: 5
$passwordLine      signup: false
    passkey:
      enabled: false
"@
  $dir = Split-Path -Parent $Path
  New-Item -ItemType Directory -Force -Path $dir | Out-Null
  [System.IO.File]::WriteAllText($Path, $yml.Replace("`r`n", "`n"), (New-Object System.Text.UTF8Encoding $false))
  Say "generated $Path"
  return $true
}

function Fwd([string]$Path) { return $Path.Replace('\', '/') }

# ---- Docker mode -------------------------------------------------------------
function Docker-Build {
  Need docker 'Docker Desktop with Linux containers (https://www.docker.com/products/docker-desktop/)'
  Build-Frontend
  Embed-Frontend
  New-Item -ItemType Directory -Force -Path (Join-Path $Root 'backend/dist/relay') | Out-Null
  Build-Backend 'linux' (Join-Path $Root 'backend/dist/relay/filebrowser-linux')
  Say "building image $Image"
  Invoke-Checked docker @('build', '--platform', 'linux/amd64', '--build-arg', 'BINARY=filebrowser-linux', '-t', $Image, '-f', '_docker/Dockerfile.relay', '.') 'docker build'
  docker image inspect $Image --format '    {{.Architecture}} image, {{.Size}} bytes'
}

function Docker-Up {
  Need docker 'Docker Desktop with Linux containers (https://www.docker.com/products/docker-desktop/)'
  if (Test-Exit "docker ps -q --filter name=^$Project$ >$($script:DevNull) 2>&1") {
    $runningNow = (Cmd "docker ps -q --filter name=^$Project$")
    if ($runningNow) { Say "already running: http://$Bind`:$Port"; return }
  }
  if (Test-PortBusy $Bind $Port) {
    Write-Error "port $Bind`:$Port is already used by another program on this host - rerun with -Port <free port>"; exit 1
  }
  if (-not (Test-Exit "docker image inspect $Image >$($script:DevNull) 2>&1")) { Docker-Build }
  $dataDir = Join-Path $Root 'data'
  $filesDir = Join-Path $Root 'files'
  New-Item -ItemType Directory -Force -Path $dataDir, $filesDir | Out-Null
  Write-Config (Join-Path $dataDir 'config.yaml') 80 '0.0.0.0' '/home/filebrowser/data/database.sqlite' '/home/filebrowser/data/cache' '/srv/files' 'files' | Out-Null
  $marker = Join-Path $dataDir '.password-shown'
  $null = Cmd "docker rm -f $Project >$($script:DevNull) 2>&1"
  Say "starting container $Project (image $Image, linux/amd64)"
  Invoke-Checked docker @('run', '-d', '--name', $Project, '--platform', 'linux/amd64',
    '-p', "${Bind}:${Port}:80", '-v', "${dataDir}:/home/filebrowser/data", '-v', "${filesDir}:/srv/files",
    '--restart', 'unless-stopped', $Image) 'docker run'
  $logLines = Cmd "docker logs $Project 2>&1"
  $firstRun = (-not (Test-Path $marker)) -and (($logLines | Select-String 'Generated initial admin password') -ne $null)
  Say "waiting for http://$Bind`:$Port"
  for ($i = 0; $i -lt 60; $i++) {
    try {
      $r = Invoke-WebRequest -Uri "http://$Bind`:$Port/api/health" -UseBasicParsing -TimeoutSec 3
      if ($r.StatusCode -eq 200) { break }
    } catch { }
    Start-Sleep -Seconds 1
    if ($i -eq 59) { Cmd "docker logs $Project 2>&1" | Select-Object -Last 20; Write-Error 'container did not become healthy'; exit 1 }
  }
  if ($firstRun) {
    $line = Cmd "docker logs $Project 2>&1" | Select-String 'Generated initial admin password' | Select-Object -Last 1
    $generated = ($line.ToString() -split '\s+')[-1]
    Write-Host "    admin password (shown once): $generated" -ForegroundColor Yellow
    Write-Host "    user: admin - change it in the UI, or rerun with -AdminPassword and delete data/config.yaml"
    New-Item -ItemType File -Path $marker | Out-Null
  }
  Say "ready: http://$Bind`:$Port  (user: admin)"
  Say 'logs: .\run.ps1 -Docker -Logs   stop: .\run.ps1 -Docker -Stop'
}

# ---- native mode ---------------------------------------------------------------
function Native-Build {
  Build-Frontend
  Embed-Frontend
  Build-Backend 'windows' (Join-Path $Root 'backend/filebrowser.exe')
}

function Native-Run {
  $exe = Join-Path $Root 'backend/filebrowser.exe'
  if ($Rebuild -or -not (Test-Path $exe)) { Native-Build }
  $runDir = Join-Path $Root 'run'
  $filesDir = Join-Path $Root 'files'
  New-Item -ItemType Directory -Force -Path $runDir, $filesDir | Out-Null
  $cfg = Join-Path $runDir 'config.yaml'
  $created = Write-Config $cfg $Port '127.0.0.1' (Fwd (Join-Path $runDir 'filebrowser.sqlite')) (Fwd (Join-Path $runDir 'cache')) (Fwd $filesDir) 'files'
  if ($created -and $AdminPassword -eq '') {
    Write-Host '    the server will print a generated admin password on first start (user: admin)' -ForegroundColor Yellow
  }
  Say "running http://127.0.0.1:$Port  (Ctrl+C to stop)"
  & $exe -c $cfg
  exit $LASTEXITCODE
}

# ---- entry ----------------------------------------------------------------------
if (-not $Docker -and ($Stop -or $Logs -or $Save)) {
  Write-Error '-Stop, -Logs and -Save only apply with -Docker (native mode runs in the foreground)'; exit 1
}
if ($Docker) {
  if ($Stop) { $null = Cmd "docker rm -f $Project >$($script:DevNull) 2>&1"; Say "stopped (data kept in $(Join-Path $Root 'data'))"; exit 0 }
  if ($Logs) { Invoke-Checked docker @('logs', '-f', $Project) 'docker logs'; exit 0 }
  if ($Save) {
    if (-not (Test-Exit "docker image inspect $Image >$($script:DevNull) 2>&1")) { Docker-Build }
    $tar = Join-Path $Root 'backend/dist/relay/filebrowser-relay-linux-amd64.tar'
    Invoke-Checked docker @('save', '-o', $tar, $Image) 'docker save'
    Say "saved $tar - on the server: docker load -i $(Split-Path -Leaf $tar)"; exit 0
  }
  if ($BuildOnly) { Docker-Build; exit 0 }
  Docker-Up
} else {
  if ($BuildOnly) { Native-Build; exit 0 }
  Native-Run
}
