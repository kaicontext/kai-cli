# Diagnostic baseline, NOT validation of an unreleased fix. Red is expected
# when the public release rejects the executable fixture or misreports the hook.
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest
if (-not $IsWindows -or -not $env:RUNNER_TEMP) {
    throw 'Run only on the isolated standard Windows CI runner.'
}

$version = '0.36.67'
$assetSize = 12596594
$assetHash = '2f4b4aab5ca443d1e52835de5480a9824ac96ee85d983d3df7af0ed8aa90ecb6'
$assetUrl = 'https://github.com/kaicontext/kai-cli/releases/download/v0.36.67/kai-windows-amd64.gz'
$nonce = [guid]::NewGuid().ToString('N')
$root = Join-Path $env:RUNNER_TEMP "kai public baseline $nonce"
$install = Join-Path $root 'managed bin'
$homeDir = Join-Path $root 'home'
$tempDir = Join-Path $root 'process temp'
$repo = Join-Path $root 'synthetic repo'
$local = Join-Path $homeDir 'AppData\Local'
$roaming = Join-Path $homeDir 'AppData\Roaming'
$kaiExe = Join-Path $install 'kai.exe'
$kitExe = Join-Path $install 'kit.exe'
$archive = Join-Path $root 'kai-windows-amd64.gz'
$rules = @()
$failures = [System.Collections.Generic.List[string]]::new()

# A fresh, allow-listed environment is handed to the executables; no runner
# tokens, cloud credentials, configuration paths, or developer keys are passed.
$childEnv = @{
    SystemRoot = $env:SystemRoot
    WINDIR = $env:WINDIR
    PATH = "$install;${env:SystemRoot}\System32;${env:SystemRoot}"
    PATHEXT = '.COM;.EXE;.BAT;.CMD'
    HOME = $homeDir
    USERPROFILE = $homeDir
    APPDATA = $roaming
    LOCALAPPDATA = $local
    TEMP = $tempDir
    TMP = $tempDir
    KAI_INSTALL_DIR = $install
    KAI_TELEMETRY = '0'
    KAI_NO_UPDATE_NOTICE = '1'
    SYNTHETIC_KIT_NONCE = $nonce
    GIT_CONFIG_NOSYSTEM = '1'
    GIT_CONFIG_GLOBAL = (Join-Path $homeDir '.gitconfig')
}

function Invoke-Isolated([string]$program, [string[]]$arguments, [int]$timeoutMs = 30000) {
    $start = [System.Diagnostics.ProcessStartInfo]::new($program)
    $start.WorkingDirectory = $repo
    $start.UseShellExecute = $false
    $start.RedirectStandardOutput = $true
    $start.RedirectStandardError = $true
    $start.RedirectStandardInput = $true
    $start.Environment.Clear()
    foreach ($key in $childEnv.Keys) {
        $start.Environment[$key] = $childEnv[$key]
    }
    foreach ($argument in $arguments) {
        $start.ArgumentList.Add($argument)
    }
    $proc = [System.Diagnostics.Process]::Start($start)
    try {
        $proc.StandardInput.Close()
        $stdout = $proc.StandardOutput.ReadToEndAsync()
        $stderr = $proc.StandardError.ReadToEndAsync()
        if (-not $proc.WaitForExit($timeoutMs)) {
            $proc.Kill($true)
            throw "Isolated process exceeded ${timeoutMs} ms: $program"
        }
        if (-not [System.Threading.Tasks.Task]::WaitAll([System.Threading.Tasks.Task[]]@($stdout, $stderr), 5000)) {
            throw 'Isolated process did not close its output pipes.'
        }
        return [pscustomobject]@{
            ExitCode = $proc.ExitCode
            Stdout = $stdout.Result.Trim()
            Stderr = $stderr.Result.Trim()
        }
    } finally {
        $proc.Dispose()
    }
}

function Report-Check([string]$name, [bool]$passed, [object]$result) {
    Write-Host "$name exit=$($result.ExitCode)"
    Write-Host "stdout: $($result.Stdout)"
    Write-Host "stderr: $($result.Stderr)"
    if ($passed) {
        Write-Host "PASS: $name"
    } else {
        Write-Host "FAIL: $name"
        $failures.Add($name)
    }
}

function Test-FixtureResult([object]$result, [string[]]$expected) {
    if ($result.ExitCode -ne 0) { return $false }
    $prefix = "SYNTHETIC_KIT:${nonce}:"
    if (-not $result.Stdout.StartsWith($prefix, [StringComparison]::Ordinal)) {
        return $false
    }
    try {
        $actual = @(ConvertFrom-Json -InputObject $result.Stdout.Substring($prefix.Length))
        if ($actual.Count -ne $expected.Count) { return $false }
        for ($index = 0; $index -lt $expected.Count; $index++) {
            if ($actual[$index] -cne $expected[$index]) { return $false }
        }
        return $true
    } catch {
        return $false
    }
}

try {
    foreach ($directory in @($install, $homeDir, $tempDir, $repo, $local, $roaming,
            (Join-Path $homeDir '.kai'), (Join-Path $repo '.git'),
            (Join-Path $repo '.claude'))) {
        New-Item -ItemType Directory -Path $directory -Force | Out-Null
    }

    # Only the already-public release asset is downloaded. Exact official
    # GitHub asset ID 940195799, tag v0.36.67, size and SHA-256 are pinned.
    Invoke-WebRequest -Uri $assetUrl -OutFile $archive -TimeoutSec 120
    $downloadHash = (Get-FileHash -Algorithm SHA256 -LiteralPath $archive).Hash.ToLowerInvariant()
    if ((Get-Item -LiteralPath $archive).Length -ne $assetSize -or $downloadHash -cne $assetHash) {
        throw 'Public release asset failed size/SHA-256 verification. Refusing execution.'
    }
    Write-Host "Verified public asset SHA-256 $downloadHash"
    $sourceStream = [System.IO.File]::OpenRead($archive)
    try {
        $gzip = [System.IO.Compression.GZipStream]::new($sourceStream, [System.IO.Compression.CompressionMode]::Decompress)
        try {
            $dest = [System.IO.File]::Create($kaiExe)
            try { $gzip.CopyTo($dest) } finally { $dest.Dispose() }
        } finally { $gzip.Dispose() }
    } finally { $sourceStream.Dispose() }

    # Build the one-file stdlib fixture, not kai-cli and not any private module.
    # Go is preinstalled on the standard runner. No dependency or toolchain
    # downloads are allowed. The source is kept as .txt to avoid normal Go CI.
    $fixtureSource = Join-Path $root 'kit.go'
    Copy-Item -LiteralPath (Join-Path $PSScriptRoot 'kit.go.txt') -Destination $fixtureSource
    $go = (Get-Command go -CommandType Application -ErrorAction Stop).Source
    $childEnv['GOWORK'] = 'off'
    $childEnv['GO111MODULE'] = 'off'
    $childEnv['GOTOOLCHAIN'] = 'local'
    $childEnv['GOPROXY'] = 'off'
    $childEnv['GOSUMDB'] = 'off'
    $childEnv['GOENV'] = 'off'
    $childEnv['CGO_ENABLED'] = '0'
    $childEnv['GOCACHE'] = (Join-Path $root 'go-cache')
    $childEnv['GOPATH'] = (Join-Path $root 'go-path')
    $build = Invoke-Isolated $go @('build', '-o', $kitExe, $fixtureSource) 180000
    if ($build.ExitCode -ne 0 -or -not (Test-Path -LiteralPath $kitExe -PathType Leaf)) {
        throw "Synthetic fixture build failed: $($build.Stderr)"
    }

    # Update notices are suppressed; fresh cache also prevents the normal
    # background update check. Firewall blocks all outbound network access by
    # these exact executables, even if they ignore that cache or telemetry flag.
    @{
        latest_version = $version
        checked_at = [DateTime]::UtcNow.ToString('yyyy-MM-ddTHH:mm:ssZ')
    } | ConvertTo-Json | Set-Content -LiteralPath (Join-Path $homeDir '.kai\update-check.json') -Encoding utf8
    foreach ($profile in Get-NetFirewallProfile -PolicyStore ActiveStore) {
        if ($profile.Enabled -ne 'True') { throw "Firewall profile $($profile.Name) disabled; refusing execution." }
    }
    foreach ($program in @($kaiExe, $kitExe)) {
        $name = "KaiPublicBaseline-$nonce-$([IO.Path]::GetFileName($program))"
        New-NetFirewallRule -Name $name -DisplayName $name -Direction Outbound -Action Block -Enabled True -Profile Any -Program $program | Out-Null
        $rules += $name
        $active = Get-NetFirewallRule -PolicyStore ActiveStore -Name $name
        $app = $active | Get-NetFirewallApplicationFilter
        if ($active.Enabled -ne 'True' -or $active.Direction -ne 'Outbound' -or $active.Action -ne 'Block' -or $app.Program -ine $program) {
            throw "Executable-specific firewall block not active: $program"
        }
    }

    # This fixture is local only. No agent gets launched and nothing gets
    # installed or repaired. The doctor hook probe's command is inert data.
    $hookCommand = '"' + $kaiExe + '" log ingest'
    $hook = @{ hooks = @(@{ type = 'command'; command = $hookCommand; timeout = 30 }) }
    @{ hooks = @{ Stop = @($hook); SessionEnd = @($hook) } } |
        ConvertTo-Json -Depth 8 | Set-Content -LiteralPath (Join-Path $repo '.claude\settings.local.json') -Encoding utf8

    # Positive control proves the synthetic fixture itself works with the
    # identical isolated env. No launcher is invoked until after this passes.
    $controlArgs = @('fixture-control', 'argument with spaces', '--flag')
    $control = Invoke-Isolated $kitExe $controlArgs
    if (-not (Test-FixtureResult $control $controlArgs)) {
        throw "Synthetic fixture control failed: $($control.ExitCode) $($control.Stderr)"
    }

    $result = Invoke-Isolated $kaiExe @('version', '--json')
    $correctVersion = $false
    try {
        $correctVersion = (ConvertFrom-Json -InputObject $result.Stdout).version -ceq $version
    } catch { $correctVersion = $false }
    Report-Check 'public version' ($result.ExitCode -eq 0 -and $correctVersion) $result

    $result = Invoke-Isolated $kaiExe @('doctor')
    $doctorOk = $result.ExitCode -eq 0 -and
        $result.Stdout.Contains('Kai doctor') -and
        $result.Stdout.Contains("kai binary: $kaiExe", [StringComparison]::OrdinalIgnoreCase) -and
        $result.Stdout.Contains('auth: not logged in')
    Report-Check 'doctor execution and isolation' $doctorOk $result
    $reachable = $result.Stdout.Contains('ingest binary reachable') -and
        -not $result.Stdout.Contains('ingest hook points to a dead binary')
    Report-Check 'doctor recognizes installed executable hook' ($doctorOk -and $reachable) $result

    # Always execute both independent real launcher calls. A rejected fixture
    # (the known baseline defect) is NOT a successful launcher test.
    foreach ($label in @('smoke-one', 'smoke-two')) {
        $fixtureArgs = @($label, '--label', 'value with spaces')
        try {
            $result = Invoke-Isolated $kaiExe (@('code') + $fixtureArgs)
            Report-Check "actual launcher $label" (Test-FixtureResult $result $fixtureArgs) $result
        } catch {
            Write-Host "FAIL: actual launcher ${label}: $($_.Exception.Message)"
            $failures.Add("actual launcher $label")
        }
    }
    if ($failures.Count -gt 0) {
        throw "Public baseline failed: $($failures -join '; '). No unreleased fix or private kit was tested."
    }
    Write-Host 'Pinned public baseline passed its synthetic checks; no candidate binary, real kit, install, update, or release was tested.'
} finally {
    foreach ($name in $rules) {
        Remove-NetFirewallRule -Name $name -ErrorAction Stop
    }
    if (Test-Path -LiteralPath $root) {
        Remove-Item -LiteralPath $root -Recurse -Force
    }
}
