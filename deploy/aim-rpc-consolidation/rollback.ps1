# 快速回滚：从"整合容器"回到"原生多进程"方式
# 保留原有独立启动方式，随时可回退。

$ErrorActionPreference = 'Stop'

$deployDir = 'D:\temp\im\workspace\open-im-server\deploy\aim-rpc-consolidation'
$bin  = 'D:\temp\im\workspace\p06-bin'
$conf = 'D:\temp\im\workspace\p06-runtime\config'
$log  = 'D:\temp\im\workspace\p06-runtime\proc-logs'

Push-Location $deployDir
try {
  docker compose down
} finally { Pop-Location }

New-Item -ItemType Directory -Force $log | Out-Null

$procs = @('aim-rpc-auth','aim-rpc-user','aim-rpc-friend','aim-rpc-group',
           'aim-rpc-conversation','aim-rpc-msg','aim-rpc-third')
foreach ($p in $procs) {
  Start-Process -FilePath (Join-Path $bin "$p.exe") -ArgumentList @('-c', $conf) -WindowStyle Hidden `
    -RedirectStandardOutput (Join-Path $log "$p.out.log") `
    -RedirectStandardError  (Join-Path $log "$p.err.log") | Out-Null
  Start-Sleep -Seconds 2
}

Start-Sleep -Seconds 8
foreach ($port in 10402,10403,10404,10405,10406,10407,10408) {
  $c = Get-NetTCPConnection -LocalPort $port -State Listen -ErrorAction SilentlyContinue
  "$port $(if ($c) { 'LISTEN' } else { 'DOWN' })"
}
