param(
    [Parameter(Mandatory = $true)]
    [string]$BinaryPath
)

$ErrorActionPreference = 'Stop'

$BinaryPath = (Resolve-Path $BinaryPath).Path
$root = Join-Path ([System.IO.Path]::GetTempPath()) ("next-prompt-win-e2e-" + [System.Guid]::NewGuid().ToString("N"))

try {
    $spaceDir = Join-Path $root 'Program Dir'
    $homeDir = Join-Path $root 'home'
    $dataDir = Join-Path $root 'data'
    $paseoDir = Join-Path $root 'paseo'
    $lodyDir = Join-Path $root 'lody'

    New-Item -ItemType Directory -Force -Path $spaceDir, (Join-Path $homeDir '.claude'), $paseoDir, $lodyDir | Out-Null

    $npPlain = Join-Path $root 'next-prompt.exe'
    $npSpace = Join-Path $spaceDir 'next-prompt.exe'
    Copy-Item $BinaryPath $npPlain
    Copy-Item $BinaryPath $npSpace

    Set-Content -Path (Join-Path $homeDir '.claude\settings.json') -Value '{}'
    Set-Content -Path (Join-Path $paseoDir 'config.json') -Value '{"pluginsEnabled":true,"plugins":{"other":{"enabled":true}}}'

    $env:USERPROFILE = $homeDir
    $env:HOME = $homeDir
    $env:NEXT_PROMPT_HOME = $dataDir
    $env:PASEO_HOME = $paseoDir
    $env:LODY_DATA_DIR = $lodyDir
    Remove-Item Env:NEXT_PROMPT_BIN -ErrorAction SilentlyContinue
    Remove-Item Env:NEXT_PROMPT_REPO -ErrorAction SilentlyContinue

    # 1. Install from a path containing spaces and execute the generated PowerShell hook command.
    & $npSpace install
    if ($LASTEXITCODE -ne 0) { throw "space install failed ($LASTEXITCODE)" }
    $cfgSpace = Get-Content (Join-Path $homeDir '.claude\settings.json') -Raw | ConvertFrom-Json
    $cmdSpace = $cfgSpace.hooks.UserPromptSubmit[0].hooks[0].command
    Write-Output ("HOOK_SPACE=" + $cmdSpace)
    '{"hook_event_name":"UserPromptSubmit","session_id":"win-ps-space","prompt":"hello"}' | powershell -NoProfile -Command $cmdSpace
    if ($LASTEXITCODE -ne 0) { throw "space hook execution failed ($LASTEXITCODE)" }

    # 2. Install from a no-space path and execute the generated hook command.
    & $npPlain install --only claude
    if ($LASTEXITCODE -ne 0) { throw "plain install failed ($LASTEXITCODE)" }
    $cfgPlain = Get-Content (Join-Path $homeDir '.claude\settings.json') -Raw | ConvertFrom-Json
    $cmdPlain = $cfgPlain.hooks.UserPromptSubmit[0].hooks[0].command
    Write-Output ("HOOK_PLAIN=" + $cmdPlain)
    '{"hook_event_name":"UserPromptSubmit","session_id":"win-ps-plain","prompt":"world"}' | powershell -NoProfile -Command $cmdPlain
    if ($LASTEXITCODE -ne 0) { throw "plain hook execution failed ($LASTEXITCODE)" }

    # 3. Verify runtime assets, Paseo config, status, and recorded hook events.
    foreach ($rel in @(
        'runtime\launchers\agy.cmd',
        'runtime\launchers\devin.cmd',
        'runtime\launchers\claude-np.cmd',
        'runtime\launchers\np-acp.cmd',
        'runtime\paseo-plugin\paseo-plugin.json',
        'runtime\paseo-plugin\server\turn.ts',
        'runtime\t3-adapter\hook.mjs',
        'runtime\.manifest.json'
    )) {
        if (-not (Test-Path (Join-Path $dataDir $rel))) {
            throw "missing materialized runtime asset: $rel"
        }
    }

    $paseoCfg = Get-Content (Join-Path $paseoDir 'config.json') -Raw | ConvertFrom-Json
    if ($paseoCfg.plugins.'next-prompt'.path -ne (Join-Path $dataDir 'runtime\paseo-plugin')) {
        throw "unexpected Paseo plugin path: $($paseoCfg.plugins.'next-prompt'.path)"
    }
    if (-not $paseoCfg.plugins.other.enabled) {
        throw "existing Paseo plugin was not preserved"
    }

    & $npPlain status
    if ($LASTEXITCODE -ne 0) { throw "status failed ($LASTEXITCODE)" }

    $eventsPath = Join-Path $dataDir 'events.jsonl'
    $ev = Get-Content $eventsPath -Raw
    if ($ev -notmatch 'win-ps-space' -or $ev -notmatch 'win-ps-plain') {
        throw "expected hook events not found in events.jsonl: $ev"
    }

    # 4. Uninstall removes managed runtime assets & registrations while preserving user data.
    & $npPlain uninstall
    if ($LASTEXITCODE -ne 0) { throw "uninstall failed ($LASTEXITCODE)" }
    if (Test-Path (Join-Path $dataDir 'runtime')) {
        throw "runtime directory still exists after uninstall"
    }
    if (-not (Test-Path $eventsPath)) {
        throw "events.jsonl was deleted by uninstall"
    }
    $paseoAfter = Get-Content (Join-Path $paseoDir 'config.json') -Raw | ConvertFrom-Json
    if ($null -ne $paseoAfter.plugins.'next-prompt') {
        throw "Paseo next-prompt plugin was not removed by uninstall"
    }
    if (-not $paseoAfter.plugins.other.enabled) {
        throw "other Paseo plugin was lost during uninstall"
    }

    Write-Output 'WINDOWS_E2E_PASSED'
}
finally {
    Remove-Item -Recurse -Force -ErrorAction SilentlyContinue $root
}
