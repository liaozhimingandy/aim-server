# 构建 AIM RPC 整合镜像 + 容器内 Kafka 中继
# 离线环境：只使用本机已有的 alpine:latest，不拉取任何远程镜像。
# 七个 RPC 用交叉编译的静态二进制（linux/amd64, CGO_ENABLED=0）打进镜像，不重写业务代码。

$ErrorActionPreference = 'Stop'

$repo      = 'D:\temp\im\workspace\aim-server'
$go        = 'D:\temp\im\tools\go\bin\go.exe'
$linuxBin  = 'D:\temp\im\workspace\p06-bin\linux'
$configSrc = 'D:\temp\im\workspace\p06-runtime\config'
$deployDir = Join-Path $repo 'deploy\aim-rpc-consolidation'
$stage     = Join-Path $deployDir 'build-context'
$relayDir  = Join-Path $deployDir 'relay'

$env:GOMODCACHE = 'D:\temp\im\tools\gomodcache'
$env:GOCACHE    = 'D:\temp\im\tools\gocache'
$env:GOFLAGS    = '-mod=mod'
$env:GOPROXY    = 'off'
$env:GOSUMDB    = 'off'
$env:GOOS       = 'linux'
$env:GOARCH     = 'amd64'
$env:CGO_ENABLED= '0'

$services = @('auth','user','friend','group','conversation','msg','third')

# 容器内数据源地址（docker bridge 网关）
$DOCKER_GW = '172.18.0.1'

New-Item -ItemType Directory -Force $linuxBin | Out-Null
Push-Location $repo
try {
  foreach ($s in $services) {
    $out = Join-Path $linuxBin "aim-rpc-$s"
    Write-Host "building linux/amd64 aim-rpc-$s"
    & $go build -trimpath -ldflags '-s -w' -o $out (".\cmd\aim-rpc\aim-rpc-$s")
    if ($LASTEXITCODE -ne 0) { throw "build failed: $s" }
  }

  Write-Host 'building linux/amd64 kafka relay'
  Push-Location $relayDir
  try {
    if (-not (Test-Path 'go.mod')) { & $go mod init aimrelay | Out-Null }
    & $go build -trimpath -ldflags '-s -w' -o (Join-Path $relayDir 'relay') .
    if ($LASTEXITCODE -ne 0) { throw 'relay build failed' }
  } finally { Pop-Location }
} finally {
  Pop-Location
}

# 组装构建上下文：bin / config / relay / entrypoint.sh / healthcheck.sh
Remove-Item -Recurse -Force (Join-Path $stage 'bin'), (Join-Path $stage 'config') -ErrorAction SilentlyContinue
New-Item -ItemType Directory -Force (Join-Path $stage 'bin'), (Join-Path $stage 'config') | Out-Null
foreach ($s in $services) {
  Copy-Item (Join-Path $linuxBin "aim-rpc-$s") (Join-Path $stage "bin\aim-rpc-$s") -Force
}
Copy-Item (Join-Path $relayDir 'relay') (Join-Path $stage 'bin\relay') -Force
Copy-Item (Join-Path $configSrc '*') (Join-Path $stage 'config') -Force
Set-Content (Join-Path $stage '.dockerignore') "logs/`n*.log" -NoNewline
Copy-Item (Join-Path $deployDir 'entrypoint.sh')  (Join-Path $stage 'entrypoint.sh')  -Force
Copy-Item (Join-Path $deployDir 'healthcheck.sh') (Join-Path $stage 'healthcheck.sh') -Force

# ── 容器内配置地址归一化（只改"连到哪个宿主机服务"，不改端口、服务名、服务发现拓扑）──
# RPC 之间仍用 discovery.yml 里的 127.0.0.1:1040x（同一个容器内）；宿主侧配置保持原样。
function Set-ConfigValue {
  param([string]$File, [string]$Old, [string]$New)
  $path = Join-Path $stage "config\$File"
  $text = Get-Content $path -Raw
  if ($text.Contains($Old)) {
    ($text.Replace($Old, $New)) | Set-Content $path -NoNewline
    Write-Host "  $File : '$Old' -> '$New'"
  } else {
    Write-Host "  $File : pattern not found, skipped ($Old)"
  }
}

Write-Host 'normalizing container configs:'
Set-ConfigValue 'mongodb.yml' 'mongodb://localhost:37117/yourim_p06' "mongodb://${DOCKER_GW}:37117/yourim_p06"
Set-ConfigValue 'mongodb.yml' 'address: [ localhost:37117 ]' "address: [ ${DOCKER_GW}:37117 ]"
Set-ConfigValue 'redis.yml'   'address: [ localhost:16479 ]' "address: [ ${DOCKER_GW}:16479 ]"
# Kafka：bootstrap 走网关；advertised listener 固定 127.0.0.1:19194，由容器内 relay 兜住
Set-ConfigValue 'kafka.yml'   'address: [ localhost:19194 ]' 'address: [ 172.18.0.1:19194 ]'
Set-ConfigValue 'object-storage.yml' 'endpoint: http://localhost:10005' 'endpoint: http://yourim-p06-rustfs:9000'

Push-Location $deployDir
try {
  docker build -f Dockerfile -t aim/aim-rpc-all:0.7-c build-context
  if ($LASTEXITCODE -ne 0) { throw 'docker build failed' }
} finally {
  Pop-Location
}

docker images aim/aim-rpc-all --format '{{.Repository}}:{{.Tag}} {{.Size}}'
