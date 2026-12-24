param(
    [Parameter(Mandatory = $true)]
    [string]$BinaryPath
)

$ErrorActionPreference = 'Stop'

$BinaryPath = (Resolve-Path $BinaryPath).Path
$root = Join-Path ([System.IO.Path]::GetTempPath()) ("next-prompt-win-e2e-" + [System.Guid]::NewGuid().ToString("N"))

$managedEnvVars = @(
    'USERPROFILE',
    'HOME',
    'APPDATA',
    'LOCALAPPDATA',
    'NEXT_PROMPT_HOME',
    'NP_SHADOW_HOME',
    'PASEO_HOME',
    'LODY_DATA_DIR',
    'HERDR_APP_HOME',
    'ALMA_PLUGINS_DIR',
    'NEXT_PROMPT_T3_STATE',
    'NEXT_PROMPT_BIN',
    'NEXT_PROMPT_REPO',
    'NEXT_PROMPT_DISABLE',
    'NP_SHADOW_DISABLE',
    'NEXT_PROMPT_SHIM',
    'NP_SHADOW_SHIM',
    'NEXT_PROMPT_LODY_RUNTIMES',
    'NEXT_PROMPT_LODY_ACP_BIN',
    'NP_SHADOW_LODY_RUNTIMES',
    'NP_SHADOW_LODY_ACP_BIN'
)
$savedEnv = @{}
foreach ($name in $managedEnvVars) {
    $item = Get-Item "Env:$name" -ErrorAction SilentlyContinue
    if ($null -ne $item) {
        $savedEnv[$name] = $item.Value
    } else {
        $savedEnv[$name] = $null
    }
}

try {
    $spaceDir = Join-Path $root 'Program Dir'
    $homeDir = Join-Path $root 'home'
    $appDataDir = Join-Path $homeDir 'AppData\Roaming'
    $localAppDataDir = Join-Path $homeDir 'AppData\Local'
    $devinDir = Join-Path $appDataDir 'devin'
    $devinConfig = Join-Path $devinDir 'config.json'
    $dataDir = Join-Path $root 'data'
    $paseoDir = Join-Path $root 'paseo'
    $lodyDir = Join-Path $root 'lody'
    $herdrDir = Join-Path $root 'herdr'
    $almaPluginsDir = Join-Path $root 'alma\plugins'

    New-Item -ItemType Directory -Force -Path $spaceDir, (Join-Path $homeDir '.claude'), (Join-Path $homeDir '.codex'), $devinDir, $localAppDataDir, $paseoDir, $lodyDir, $herdrDir, $almaPluginsDir | Out-Null

    $npPlain = Join-Path $root 'next-prompt.exe'
    $npSpace = Join-Path $spaceDir 'next-prompt.exe'
    Copy-Item $BinaryPath $npPlain
    Copy-Item $BinaryPath $npSpace

    Set-Content -Path (Join-Path $homeDir '.claude\settings.json') -Value '{}'
    Set-Content -Path (Join-Path $homeDir '.codex\hooks.json') -Value '{}'
    Set-Content -Path $devinConfig -Value '{}'
    Set-Content -Path (Join-Path $paseoDir 'config.json') -Value '{"pluginsEnabled":true,"plugins":{"other":{"enabled":true}}}'

    $env:USERPROFILE = $homeDir
    $env:HOME = $homeDir
    $env:APPDATA = $appDataDir
    $env:LOCALAPPDATA = $localAppDataDir
    $env:NEXT_PROMPT_HOME = $dataDir
    $env:PASEO_HOME = $paseoDir
    $env:LODY_DATA_DIR = $lodyDir
    $env:HERDR_APP_HOME = $herdrDir
    $env:ALMA_PLUGINS_DIR = $almaPluginsDir
    Remove-Item Env:NP_SHADOW_HOME -ErrorAction SilentlyContinue
    Remove-Item Env:NEXT_PROMPT_T3_STATE -ErrorAction SilentlyContinue
    Remove-Item Env:NEXT_PROMPT_BIN -ErrorAction SilentlyContinue
    Remove-Item Env:NEXT_PROMPT_REPO -ErrorAction SilentlyContinue
    Remove-Item Env:NEXT_PROMPT_DISABLE -ErrorAction SilentlyContinue
    Remove-Item Env:NP_SHADOW_DISABLE -ErrorAction SilentlyContinue
    Remove-Item Env:NEXT_PROMPT_SHIM -ErrorAction SilentlyContinue
    Remove-Item Env:NP_SHADOW_SHIM -ErrorAction SilentlyContinue
    Remove-Item Env:NEXT_PROMPT_LODY_RUNTIMES -ErrorAction SilentlyContinue
    Remove-Item Env:NEXT_PROMPT_LODY_ACP_BIN -ErrorAction SilentlyContinue
    Remove-Item Env:NP_SHADOW_LODY_RUNTIMES -ErrorAction SilentlyContinue
    Remove-Item Env:NP_SHADOW_LODY_ACP_BIN -ErrorAction SilentlyContinue

    # 1. Default install from a path containing spaces skips fresh Claude hooks (native=respect)
    #    and installs Codex hooks with PowerShell quoting; execute the generated hook command.
    & $npSpace install
    if ($LASTEXITCODE -ne 0) { throw "space install failed ($LASTEXITCODE)" }
    $cfgClaudeDefault = Get-Content (Join-Path $homeDir '.claude\settings.json') -Raw | ConvertFrom-Json
    if ($cfgClaudeDefault.PSObject.Properties['hooks']) {
        throw "default install should leave fresh .claude\settings.json alone under native=respect"
    }
    $cfgSpace = Get-Content (Join-Path $homeDir '.codex\hooks.json') -Raw | ConvertFrom-Json
    $cmdSpace = $cfgSpace.hooks.UserPromptSubmit[0].hooks[0].command
    Write-Output ("HOOK_SPACE=" + $cmdSpace)
    '{"hook_event_name":"UserPromptSubmit","session_id":"win-ps-space","prompt":"hello"}' | powershell -NoProfile -Command $cmdSpace
    if ($LASTEXITCODE -ne 0) { throw "space hook execution failed ($LASTEXITCODE)" }

    $cfgDevin = Get-Content $devinConfig -Raw | ConvertFrom-Json
    $cmdDevin = $cfgDevin.hooks.UserPromptSubmit[0].hooks[0].command
    if ([string]::IsNullOrWhiteSpace($cmdDevin) -or $cmdDevin -notmatch '--source devin' -or $cmdDevin -notmatch 'next-prompt-hook') {
        throw "unexpected Windows APPDATA Devin hook command: $cmdDevin"
    }
    Write-Output ("HOOK_DEVIN=" + $cmdDevin)
    $devinPsi = New-Object System.Diagnostics.ProcessStartInfo
    $devinPsi.FileName = 'cmd.exe'
    $devinPsi.Arguments = '/d /s /c "' + $cmdDevin + '"'
    $devinPsi.UseShellExecute = $false
    $devinPsi.RedirectStandardInput = $true
    $devinPsi.RedirectStandardOutput = $true
    $devinPsi.RedirectStandardError = $true
    $devinProc = [System.Diagnostics.Process]::Start($devinPsi)
    try {
        $devinErrTask = $devinProc.StandardError.ReadToEndAsync()
        $devinProc.StandardInput.WriteLine('{"hook_event_name":"UserPromptSubmit","session_id":"win-cmd-devin","prompt":"hello devin"}')
        $devinProc.StandardInput.Close()
        $devinOut = $devinProc.StandardOutput.ReadToEnd()
        $devinProc.WaitForExit()
        $devinErr = $devinErrTask.GetAwaiter().GetResult()
        if ($devinProc.ExitCode -ne 0) {
            throw "devin cmd.exe hook execution failed ($($devinProc.ExitCode)): $devinOut $devinErr"
        }
    }
    finally {
        $devinProc.Dispose()
    }

    # 2. Install from a no-space path and execute the generated Codex hook command; also verify
    #    explicit --only claude opt-in installs Claude hooks while native=respect skips writes.
    & $npPlain install --only codex
    if ($LASTEXITCODE -ne 0) { throw "plain codex install failed ($LASTEXITCODE)" }
    $cfgPlain = Get-Content (Join-Path $homeDir '.codex\hooks.json') -Raw | ConvertFrom-Json
    $cmdPlain = $cfgPlain.hooks.UserPromptSubmit[0].hooks[0].command
    Write-Output ("HOOK_PLAIN=" + $cmdPlain)
    '{"hook_event_name":"UserPromptSubmit","session_id":"win-ps-plain","prompt":"world"}' | powershell -NoProfile -Command $cmdPlain
    if ($LASTEXITCODE -ne 0) { throw "plain hook execution failed ($LASTEXITCODE)" }

    & $npPlain install --only claude
    if ($LASTEXITCODE -ne 0) { throw "plain claude install failed ($LASTEXITCODE)" }
    $cfgClaude = Get-Content (Join-Path $homeDir '.claude\settings.json') -Raw | ConvertFrom-Json
    $cmdClaude = $cfgClaude.hooks.UserPromptSubmit[0].hooks[0].command
    if ([string]::IsNullOrWhiteSpace($cmdClaude) -or $cmdClaude -notmatch 'next-prompt-hook') {
        throw "unexpected Claude hook command: $cmdClaude"
    }
    Write-Output ("HOOK_CLAUDE=" + $cmdClaude)
    '{"hook_event_name":"UserPromptSubmit","session_id":"win-ps-claude-respect","prompt":"ignored"}' | powershell -NoProfile -Command $cmdClaude
    if ($LASTEXITCODE -ne 0) { throw "claude respect hook execution failed ($LASTEXITCODE)" }

    # 3. Verify runtime assets (canonical launchers + backwards-compatible aliases), Paseo config, status, and recorded hook events.
    foreach ($rel in @(
        'runtime\launchers\lody\agy.cmd',
        'runtime\launchers\lody\devin.cmd',
        'runtime\launchers\np-claude.cmd',
        'runtime\launchers\np-acp.cmd',
        'runtime\launchers\agy.cmd',
        'runtime\launchers\devin.cmd',
        'runtime\launchers\claude-np.cmd',
        'runtime\paseo-plugin\paseo-plugin.json',
        'runtime\paseo-plugin\server\turn.ts',
        'runtime\herdr-mod\mod.json',
        'runtime\t3-adapter\hook.mjs',
        'runtime\.manifest.json'
    )) {
        if (-not (Test-Path (Join-Path $dataDir $rel))) {
            throw "missing materialized runtime asset: $rel"
        }
    }

    if (-not (Test-Path (Join-Path $herdrDir 'mods\next-prompt\mod.json'))) {
        throw "Herdr GUI mod was not installed into isolated HERDR_APP_HOME"
    }
    foreach ($name in @('manifest.json', 'main.ts', 'turn.ts')) {
        if (-not (Test-Path (Join-Path $almaPluginsDir "next-prompt\$name"))) {
            throw "Alma plugin file was not installed into isolated ALMA_PLUGINS_DIR: $name"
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
    if ($ev -notmatch 'win-ps-space' -or $ev -notmatch 'win-ps-plain' -or $ev -notmatch 'win-cmd-devin') {
        throw "expected hook events not found in events.jsonl: $ev"
    }
    if ($ev -match 'win-ps-claude-respect') {
        throw "claude hook should not record events under native=respect: $ev"
    }

    # 4. Uninstall removes managed runtime assets & registrations (including legacy Devin hook
    #    under ~/.config/devin/config.json alongside %APPDATA%\devin\config.json) while preserving user data.
    $legacyDevinDir = Join-Path $homeDir '.config\devin'
    $legacyDevinConfig = Join-Path $legacyDevinDir 'config.json'
    New-Item -ItemType Directory -Force -Path $legacyDevinDir | Out-Null
    Copy-Item $devinConfig $legacyDevinConfig

    & $npPlain uninstall
    if ($LASTEXITCODE -ne 0) { throw "uninstall failed ($LASTEXITCODE)" }
    if (Test-Path (Join-Path $dataDir 'runtime')) {
        throw "runtime directory still exists after uninstall"
    }
    if (Test-Path (Join-Path $herdrDir 'mods\next-prompt')) {
        throw "Herdr GUI mod directory still exists after uninstall"
    }
    if (Test-Path (Join-Path $almaPluginsDir 'next-prompt')) {
        throw "Alma plugin directory still exists after uninstall"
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
    foreach ($hookFile in @(
        (Join-Path $homeDir '.codex\hooks.json'),
        (Join-Path $homeDir '.claude\settings.json'),
        $devinConfig,
        $legacyDevinConfig
    )) {
        $rawHook = Get-Content $hookFile -Raw
        if ($rawHook -match 'next-prompt') {
            throw "owned hook was not removed from ${hookFile}: $rawHook"
        }
    }

    Write-Output 'WINDOWS_E2E_PASSED'
}
finally {
    foreach ($name in $managedEnvVars) {
        if ($savedEnv.ContainsKey($name)) {
            if ($null -ne $savedEnv[$name]) {
                Set-Item -Path "Env:$name" -Value $savedEnv[$name]
            } else {
                Remove-Item -Path "Env:$name" -ErrorAction SilentlyContinue
            }
        }
    }
    Remove-Item -Recurse -Force -ErrorAction SilentlyContinue $root
}
