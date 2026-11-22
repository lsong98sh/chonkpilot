# sync-contracts.ps1：契约「单一数据源 → capability」覆盖式同步（不重建、不动 exe）
#
# 背景：契约 md 有「权威源 → capability 部署副本」两处存在形态，同源但可静默分叉：
#   权威源（出厂数据源 = src/initdata/capability）：
#        {skills|prompts|resources} <- src/initdata/capability/<prim>（2026-10-01 P2 扁平化：旧 knowledge/<prim> 已删）
#        tools/                     <- src/initdata/capability/tools（**可选**：core 工具面为 0，D-71/2026-11-04；
#                                      工具契约唯一源 = chonkpilot-plugins/<plugin>/src/tools/<cat>/，不回灌 core 根）
#   部署副本（mcp-server 运行时扫描的 capability/）由 build-mcp-server.ps1 覆盖式拷贝而来。
#   executor **不再内嵌契约**（`--help` 亦从磁盘 capability/tools/<cat>/ 读）→ 无 embed 副本可漂移。
# 直接手改部署目录 capability/ 会让副本与源分叉（曾现于 file_diff.tool.md：改完静默分叉、无人察觉）。
# 本脚本把源**覆盖式**同步回 capability/，先打印将被改动的文件清单（含漂移项），再逐文件核对哈希。
#
# 部署副本（D-28 产物分区，见 [41 D-28]）：
#   other   = dist/other/capability    （mcp-server / mcp-gateway 共用，权威副本）
#   desktop = dist/desktop/capability  （桌面单体发行根；唯一形态，无 dist/server）
#
# 用法：
#   .\sync-contracts.ps1                        # 默认：dist/other + dist/desktop 都同步
#   .\sync-contracts.ps1 -Dist desktop          # 只同步 dist/desktop（也接受 other）
#   .\sync-contracts.ps1 -Check                 # 只报漂移，不写盘（有漂移时退出码 1）
#
# 幂等：重复执行无副作用；只写 4 类契约 md（*.tool.md/*.skill.md/*.prompt.md/*.resource.md），
# 不触碰 capability/ 下的 executor exe。
param(
    [ValidateSet("other", "desktop", "dist-other", "dist-desktop")]
    [string[]]$Dist = @("other", "desktop"),
    [switch]$Check
)
$ErrorActionPreference = "Stop"

$root = Split-Path -Parent $MyInvocation.MyCommand.Path

# 发行目标 -> capability 目录
$allTargets = [ordered]@{
    "other" = Join-Path $root "dist\other\capability"
    "desktop" = Join-Path $root "dist\capability"
}
$targetNames = @()
foreach ($d in $Dist) {
    $n = $d -replace "^dist-", ""
    if ($targetNames -notcontains $n) { $targetNames += $n }
}

$contractFilter = @("*.tool.md", "*.skill.md", "*.prompt.md", "*.resource.md")

# -- 1) 权威源清单（相对 capability 根的路径 -> 源文件全路径） --
$map = [ordered]@{}
$sourceCats = @()   # 参与孤儿判定的类别（源中实际存在的）
$initCap = Join-Path $root "src\initdata\capability"
$toolsSrc = Join-Path $initCap "tools"
if (Test-Path $toolsSrc) {
    Get-ChildItem $toolsSrc -Recurse -File -Include "*.tool.md" | ForEach-Object {
        $map["tools\$($_.FullName.Substring($toolsSrc.Length + 1))"] = $_.FullName
    }
    $sourceCats += "tools"
} else {
    Write-Host "==> note: core 无 tools 契约（插件仓自持），本次不同步 tools"
}
foreach ($prim in @("skills", "prompts", "resources")) {
    $src = Join-Path $initCap $prim
    if (-not (Test-Path $src)) { throw "$prim contracts not found: $src" }
    Get-ChildItem $src -Recurse -File -Include "*.skill.md", "*.prompt.md", "*.resource.md" | ForEach-Object {
        $map["$prim\$($_.FullName.Substring($src.Length + 1))"] = $_.FullName
    }
    $sourceCats += $prim
}
# 与构建的**有意剔除**对齐（否则 -Check 恒报假漂移）：
#   skills/se/**    = 未发布草稿（build-desktop.ps1 / build-mcp-server.ps1 显式删除）
#   tools/file|server = 插件化 / core 域工具退场（不进 core capability 根）
$excludePrefixes = @("skills\se\", "tools\file\", "tools\server\")
foreach ($k in @($map.Keys)) {
    foreach ($p in $excludePrefixes) {
        if ($k.StartsWith($p, [System.StringComparison]::OrdinalIgnoreCase)) { $map.Remove($k); break }
    }
}
$srcHash = @{}
foreach ($k in $map.Keys) { $srcHash[$k] = (Get-FileHash $map[$k] -Algorithm SHA256).Hash }
$toolKeys = @($map.Keys | Where-Object { $_ -like "tools\*" })
Write-Host "==> source: $($map.Count) contracts (tools=$($toolKeys.Count), 其余 skills/prompts/resources)"
if ($Check) { Write-Host "==> mode: -Check（只报漂移，不写盘）" }

# -- 2) 逐目标：先报将改动的文件，再覆盖，再核对 --
$checkDrift = 0
foreach ($n in $targetNames) {
    $cap = $allTargets[$n]
    Write-Host ""
    Write-Host "==> target [$n] $cap"
    if (-not (Test-Path $cap)) {
        Write-Host "    skip: capability 不存在（首次请先跑 .\build-mcp-server.ps1）"
        continue
    }

    $pending = @()
    foreach ($k in $map.Keys) {
        $t = Join-Path $cap $k
        if (-not (Test-Path $t)) {
            $pending += [pscustomobject]@{ kind = "missing"; rel = $k }
        } elseif ((Get-FileHash $t -Algorithm SHA256).Hash -ne $srcHash[$k]) {
            $pending += [pscustomobject]@{ kind = "drift"; rel = $k }
        }
    }
    # 孤儿判定只扫「源中存在的类别」：tools 源缺失时不得把 dist/capability/tools/ 下
    # 插件投放的契约当成孤儿删除。
    $orphan = @()
    foreach ($cat in $sourceCats) {
        $catRoot = Join-Path $cap $cat
        if (-not (Test-Path $catRoot)) { continue }
        Get-ChildItem $catRoot -Recurse -File -Include $contractFilter | ForEach-Object {
            $rel = $_.FullName.Substring($cap.Length + 1)
            if (-not $map.Contains($rel)) { $orphan += $rel }
        }
    }

    if ($pending.Count -eq 0 -and $orphan.Count -eq 0) {
        Write-Host "    [plan] 无待同步项（capability 已与源一致）"
    } else {
        if ($pending.Count -gt 0) {
            Write-Host "    [plan] 将被覆盖 $($pending.Count) 个契约（手改/旧版将回退到源）:"
            foreach ($p in $pending) { Write-Host ("           {0,-8} {1}" -f $p.kind, $p.rel) }
        }
        if ($orphan.Count -gt 0) {
            Write-Host "    [plan] 将删除 $($orphan.Count) 个源中已不存在的孤儿契约:"
            foreach ($o in $orphan) { Write-Host ("           {0,-8} {1}" -f "orphan", $o) }
        }
    }

    if (-not $Check -and ($pending.Count -gt 0 -or $orphan.Count -gt 0)) {
        foreach ($p in $pending) {
            $t = Join-Path $cap $p.rel
            $dir = Split-Path -Parent $t
            if (-not (Test-Path $dir)) { New-Item -ItemType Directory -Force -Path $dir | Out-Null }
            Copy-Item $map[$p.rel] $t -Force
        }
        foreach ($o in $orphan) {
            $orphanPath = Join-Path $cap $o
            if (Test-Path $orphanPath) { [System.IO.File]::Delete($orphanPath) }
        }
        Write-Host "    [sync] 已覆盖 $($pending.Count) / 已删除 $($orphan.Count)"
    }

    # 同步后逐文件核对哈希（幂等性的判据）
    $bad = 0
    foreach ($k in $map.Keys) {
        $t = Join-Path $cap $k
        if (-not (Test-Path $t)) { $bad++; continue }
        if ((Get-FileHash $t -Algorithm SHA256).Hash -ne $srcHash[$k]) { $bad++ }
    }
    if ($bad -eq 0) {
        Write-Host "    [verify] identical（$($map.Count)/$($map.Count) 文件与源一致）"
    } else {
        Write-Host "    [verify] drifted-$bad（$($map.Count - $bad)/$($map.Count) 文件与源一致）"
        $checkDrift += $bad
    }
}

# -- 3) executor 侧：**不再内嵌契约**（`--help` 亦从磁盘 capability/tools/<cat>/ 读）→ 无 embed 副本 --
Write-Host ""
Write-Host "==> executor 侧（不再 embed：`--help` 从磁盘 capability/tools/<cat>/ 读同一份契约）"
Write-Host "    无内嵌副本可漂移；改了 src/initdata 契约 → 跑 .\build-mcp-server.ps1 重铺 capability 即可。"

Write-Host ""
if ($Check -and $checkDrift -gt 0) {
    Write-Host "==> done: 检测到 $checkDrift 项漂移（未写盘；去掉 -Check 即覆盖回源）"
    exit 1
}
Write-Host "==> done"
