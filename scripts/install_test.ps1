# Verify install.ps1 on Windows without downloads: a fresh install, the in-place
# upgrade of this user's running outpost, a failed install, an installer killed
# half way (the recovery task brings outpost back), an installer started inside
# outpost's process tree (it continues outside it), bashy writing
# progress to stderr while the caller redirects (*>&1, the Invoke-Install
# form below) on both exit 0 and exit 1, and the report of another user's
# outpost. The stand-in bashy.exe/outpost.exe are built from
# scripts/testdata/fakeproduct with Go; on a host without Go, pass -Prebuilt DIR
# holding new.exe, bashy.exe, old.exe and other.exe cross-built elsewhere:
#   go build -ldflags "-X 'main.version=<line>'" -o new.exe .   (lines below)
# Run: powershell -ExecutionPolicy Bypass -File scripts\install_test.ps1
param([string]$Prebuilt = '')
$ErrorActionPreference = 'Stop'
$installer = Join-Path $PSScriptRoot 'install.ps1'
$global:fixture = Join-Path ([IO.Path]::GetTempPath()) ('outpost-install-test-' + [IO.Path]::GetRandomFileName())
$dir = Join-Path $fixture 'install dir'
$exe = Join-Path $dir 'outpost.exe'
$mirror = Join-Path $fixture 'mirror'
$null = New-Item -ItemType Directory -Path $dir, (Join-Path $mirror 'fixture'), (Join-Path $fixture 'payload'), (Join-Path $fixture 'other')
$env:FIXTURE = $fixture
$userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
$newLine = 'outpost v2.0.0 (b62f4a6, 2026-12-02)'
$oldLine = 'a32ccba (go1.27.4) built 2026-11-22T00:00:00Z'
$otherLine = 'outpost v1.0.0-rc.35 (1da616e, 2026-10-01)'

function Build-Fake([string]$Out, [string]$VersionLine, [string]$Name) {
    if ($Prebuilt) { Copy-Item -LiteralPath (Join-Path $Prebuilt $Name) -Destination $Out; return }
    $env:GOWORK = 'off'
    Push-Location (Join-Path $PSScriptRoot 'testdata\fakeproduct')
    try {
        & go build -ldflags "-X 'main.version=$VersionLine'" -o $Out .
        if ($LASTEXITCODE -ne 0) { throw "go build failed for $Out" }
    } finally { Pop-Location }
}
function Get-FixtureProcess {
    @(CimCmdlets\Get-CimInstance Win32_Process -Filter "Name='outpost.exe' OR Name='bashy.exe'" |
        Where-Object { $_.ExecutablePath -and $_.ExecutablePath.StartsWith($fixture, [StringComparison]::OrdinalIgnoreCase) })
}
function Stop-Fixture { Get-FixtureProcess | ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue } }
function Wait-For([int]$Seconds, [scriptblock]$Condition) {
    for ($i = 0; $i -lt $Seconds; $i++) { if (& $Condition) { return $true }; Start-Sleep -Seconds 1 }
    [bool](& $Condition)
}
# The installer's recovery task for this fixture's install directory, if any.
function Get-RecoveryTask { @(Get-ScheduledTask -TaskName 'outpost-upgrade-recovery-*' -ErrorAction SilentlyContinue | Where-Object { @($_.Actions | Where-Object { $_.Arguments -like "*$dir*" }).Count }) }
function Fail([string]$Message) { throw "$Message`n--- installer output ---`n$script:out" }
function Expect-Out([string]$Text) { if (-not $script:out.Contains($Text)) { Fail "installer output lacks: $Text" } }
# Run the installer; returns whether it succeeded, output in $script:out.
function Invoke-Install([string[]]$More) {
    Set-Content -Path (Join-Path $fixture 'calls') -Value $null
    $script:out = ''
    try {
        $script:out = (& $installer -Version fixture -BaseUrl $mirror -Dir $dir @More *>&1 | Out-String -Width 4096)
        return $true
    } catch {
        $script:out = "$script:out`n$_"
        return $false
    }
}
# No outpost installed or running, no other user.
function Reset-Fixture {
    Stop-Fixture
    Start-Sleep -Milliseconds 500
    Get-ChildItem -LiteralPath $dir -Force | Remove-Item -Force -Recurse
    Remove-Item -LiteralPath (Join-Path $fixture 'started') -Force -ErrorAction SilentlyContinue
    $global:extraProcesses = @()
    $env:BASHY_RESULT = $null
    $env:BASHY_STDERR = $null
}
# This user's older outpost, optionally running as SUBCOMMAND.
function New-OldOutpost([string]$Subcommand) {
    Reset-Fixture
    Copy-Item (Join-Path $fixture 'old.exe') $exe
    if ($Subcommand) {
        Start-Process -FilePath $exe -ArgumentList $Subcommand -WindowStyle Hidden
        $want = if ($Subcommand -eq 'supervisord') { 2 } else { 1 }
        for ($i = 0; $i -lt 20 -and @(Get-FixtureProcess).Count -lt $want; $i++) { Start-Sleep -Milliseconds 500 }
        if (@(Get-FixtureProcess).Count -ne $want) { throw "old outpost $Subcommand did not start" }
    }
}

# The installer sees the real process table, limited to this fixture, plus the
# processes a test adds for another user.
$global:extraProcesses = @()
function global:Get-CimInstance {
    @(CimCmdlets\Get-CimInstance Win32_Process -Filter "Name='outpost.exe' OR Name='bashy.exe'" |
        Where-Object { $_.ExecutablePath -and $_.ExecutablePath.StartsWith($global:fixture, [StringComparison]::OrdinalIgnoreCase) }) + $global:extraProcesses
}
function global:Invoke-CimMethod($InputObject, $MethodName, $ErrorAction) {
    if ($InputObject.PSObject.Properties['FakeOwner']) { return [pscustomobject]@{ Domain = 'PC'; User = $InputObject.FakeOwner } }
    CimCmdlets\Invoke-CimMethod -InputObject $InputObject -MethodName $MethodName
}

try {
    Build-Fake (Join-Path $fixture 'payload\outpost.exe') $newLine 'new.exe'
    Build-Fake (Join-Path $fixture 'payload\bashy.exe') 'bashy' 'bashy.exe'
    Build-Fake (Join-Path $fixture 'old.exe') $oldLine 'old.exe'
    Build-Fake (Join-Path $fixture 'other\outpost.exe') $otherLine 'other.exe'
    $arch = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
    $asset = 'bashy-windows-' + $arch.ToLower() + '.zip'
    $archive = Join-Path $mirror "fixture\$asset"
    Compress-Archive -Path (Join-Path $fixture 'payload\*') -DestinationPath $archive
    Set-Content -Path (Join-Path $mirror 'fixture\checksums.txt') -Value ((Get-FileHash $archive -Algorithm SHA256).Hash.ToLower() + "  $asset")
    $installCall = "bashy self install --dir $dir"

    # A fresh install.
    if (-not (Invoke-Install @())) { Fail 'fresh install failed' }
    Expect-Out 'Installed outpost v2.0.0.'
    if ([string](Get-Content (Join-Path $fixture 'calls') | Where-Object { $_ }) -ne $installCall) { Fail 'unexpected product installer call' }

    # An older outpost of this user, running under its supervisor, is upgraded in
    # place: stopped, replaced, restarted, and the new version verified.
    New-OldOutpost 'supervisord'
    $oldIds = @(Get-FixtureProcess | ForEach-Object { $_.ProcessId })
    if (-not (Invoke-Install @())) { Fail 'upgrade of a running outpost failed' }
    Expect-Out "Upgrading this user's outpost a32ccba in $dir."
    Expect-Out 'Stopping the running outpost.'
    Expect-Out 'Upgraded outpost a32ccba to v2.0.0 and restarted it.'
    foreach ($id in $oldIds) { if (Get-Process -Id $id -ErrorAction SilentlyContinue) { Fail "old outpost process $id is still running" } }
    if ((& $exe version) -ne $newLine) { Fail 'the installed outpost is not the new one' }
    if (-not (Select-String -LiteralPath (Join-Path $fixture 'started') -SimpleMatch "${newLine}: supervisord" -Quiet)) { Fail 'the new outpost was not restarted' }
    $now = @(Get-FixtureProcess)
    if ($now.Count -ne 2 -or @($now | Where-Object { $_.ExecutablePath -ne $exe }).Count) { Fail "expected the new supervisor and daemon, found $($now.Count) processes" }
    # The recovery task that guarded the upgrade is gone with its files.
    if (Get-RecoveryTask) { Fail 'the recovery task outlived a successful upgrade' }
    foreach ($f in 'outpost-upgrade.lock', 'outpost-upgrade-recovery.ps1') { if (Test-Path -LiteralPath (Join-Path $dir $f)) { Fail "$f outlived a successful upgrade" } }

    # An old outpost that is not running is replaced and stays stopped.
    New-OldOutpost ''
    if (-not (Invoke-Install @())) { Fail 'upgrade of a stopped outpost failed' }
    Expect-Out 'Upgraded outpost a32ccba to v2.0.0.'
    if ((& $exe version) -ne $newLine) { Fail 'the installed outpost is not the new one' }
    if (@(Get-FixtureProcess).Count) { Fail 'the installer started an outpost that was not running' }

    # A failed install puts the old outpost back and restarts it.
    New-OldOutpost 'start'
    $env:BASHY_RESULT = '1'
    if (Invoke-Install @()) { Fail 'expected a failed product install to fail the installer' }
    $env:BASHY_RESULT = $null
    Expect-Out 'The previous outpost a32ccba is back in place.'
    Expect-Out 'Fix: resolve the cause shown in the bashy output, then re-run: & ([scriptblock]::Create((irm https://dhnt.io/install.ps1)))'
    if ((& $exe version) -ne $oldLine) { Fail 'the old outpost was not put back' }
    if (@(Get-FixtureProcess).Count -ne 1) { Fail 'the old outpost was not restarted' }

    # Regression (Sprint 832, story 701cb4d33b2d): bashy writes progress to
    # stderr and exits 0. Invoke-Install redirects *>&1 exactly as the
    # reported one-liner and agent tool runners do; under Windows PowerShell
    # 5.1 with ErrorActionPreference 'Stop' that stderr used to become a
    # terminating NativeCommandError mid-install. It must succeed.
    Reset-Fixture
    $env:BASHY_STDERR = 'bashy: refreshing the source checkout ... (63b3096199fe -> 92fb232fbf65)'
    if (-not (Invoke-Install @())) { Fail 'stderr from a successful bashy self install aborted the installer under *>&1' }
    Expect-Out 'bashy: refreshing the source checkout ... (63b3096199fe -> 92fb232fbf65)'
    Expect-Out 'Installed outpost v2.0.0.'
    if ((& $exe version) -ne $newLine) { Fail 'the installed outpost is not the new one after a stderr-writing install' }

    # The same stderr with exit 1 must still fail (success is judged by the
    # exit code, not by stderr), and the failure must name its fix.
    Reset-Fixture
    $env:BASHY_STDERR = 'bashy: refreshing the source checkout ... (63b3096199fe -> 92fb232fbf65)'
    $env:BASHY_RESULT = '1'
    if (Invoke-Install @()) { Fail 'expected a stderr-writing bashy self install exiting 1 to fail the installer' }
    $env:BASHY_RESULT = $null
    $env:BASHY_STDERR = $null
    Expect-Out 'bashy: refreshing the source checkout ... (63b3096199fe -> 92fb232fbf65)'
    Expect-Out 'bashy self install failed (1).'
    Expect-Out 'bashy output:'
    Expect-Out 'Fix: resolve the cause shown in the bashy output, then re-run: & ([scriptblock]::Create((irm https://dhnt.io/install.ps1)))'

    # Another user's running outpost is named (user, version, port) with the one
    # command that removes it, and is left alone: this user's install succeeds.
    Reset-Fixture
    $other = Join-Path $fixture 'other\outpost.exe'
    $global:extraProcesses = @([pscustomobject]@{ ProcessId = 424242; Name = 'outpost.exe'; ExecutablePath = $other
        CommandLine = "`"$other`" start --admin-addr 127.0.0.1:18888"; FakeOwner = 'avery' })
    if (-not (Invoke-Install @())) { Fail "another user's outpost failed this user's install" }
    Expect-Out "Another user's outpost is on this computer. It was left alone:"
    Expect-Out "  user PC\avery: outpost v1.0.0-rc.35, running (pid 424242), admin port 18888, $other"
    Expect-Out "  To remove it, in an elevated PowerShell: Stop-Process -Id 424242 -Force; Remove-Item -LiteralPath '$other' -Force"
    Expect-Out 'Installed outpost v2.0.0.'
    if (-not (Test-Path -LiteralPath $other)) { Fail "another user's outpost was removed" }

    # A bad download fails before anything is touched, and says why (todo
    # 245c91c0: the cleanup must not hide the cause).
    New-OldOutpost 'start'
    $sums = Join-Path $mirror 'fixture\checksums.txt'
    $goodSums = Get-Content -LiteralPath $sums
    Set-Content -LiteralPath $sums -Value ($goodSums -replace '^[0-9a-f]{64}', ('0' * 64))
    $oldIds = @(Get-FixtureProcess | ForEach-Object { $_.ProcessId })
    $ok = Invoke-Install @()
    Set-Content -LiteralPath $sums -Value $goodSums
    if ($ok) { Fail 'a bad checksum did not fail the installer' }
    Expect-Out 'archive sha256 mismatch'
    if ((& $exe version) -ne $oldLine -or @(Get-FixtureProcess | Where-Object { $oldIds -notcontains $_.ProcessId }).Count -or @(Get-FixtureProcess).Count -ne $oldIds.Count) { Fail 'a bad download touched the running outpost' }
    if (Get-RecoveryTask) { Fail 'a bad download left a recovery task' }

    # Regression (todo 245c91c0): an installer killed half way, with outpost
    # stopped and its binary moved aside, leaves the host without outpost unless
    # something else owns the restore. The recovery task registered before the
    # stop puts the old outpost back and starts it, with nobody there.
    New-OldOutpost 'start'
    $env:BASHY_HANG = '1'
    $runner = Join-Path $fixture 'run-install.ps1'
    Set-Content -LiteralPath $runner -Value "& '$installer' -Version fixture -BaseUrl '$mirror' -Dir '$dir'"
    $inst = Start-Process -FilePath powershell.exe -ArgumentList '-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', $runner -PassThru -WindowStyle Hidden
    $env:BASHY_HANG = $null
    $calls = Join-Path $fixture 'calls'
    if (-not (Wait-For 60 { (Test-Path -LiteralPath $calls) -and (Select-String -LiteralPath $calls -SimpleMatch 'hanging' -Quiet) })) { Fail 'the installer did not reach the product install' }
    if ((Test-Path -LiteralPath $exe) -or @(Get-FixtureProcess | Where-Object { $_.ExecutablePath -eq $exe }).Count) { Fail 'expected outpost stopped and moved aside half way' }
    & taskkill.exe /PID $inst.Id /T /F 2>&1 | Out-Null
    $killed = Get-Date
    if (-not (Wait-For 150 { (Test-Path -LiteralPath $exe) -and @(Get-FixtureProcess | Where-Object { $_.ExecutablePath -eq $exe }).Count -gt 0 })) { Fail 'the recovery task did not bring outpost back within 150 s of the kill' }
    $took = [int]((Get-Date) - $killed).TotalSeconds
    if ((& $exe version) -ne $oldLine) { Fail 'the recovery task did not put the old outpost back' }
    if (-not (Wait-For 20 { -not (Get-RecoveryTask) })) { Fail 'the recovery task did not remove itself' }
    if (-not (Select-String -LiteralPath (Join-Path $dir 'outpost-upgrade-recovery.log') -SimpleMatch 'put the previous outpost back' -Quiet)) { Fail 'the recovery log lacks the restore' }
    Write-Host "killed half way: outpost back in $took s"

    # Regression (todo 245c91c0): an installer run inside outpost's process tree
    # (as over outpost SSH) is killed by its own stop. It continues outside the
    # tree and finishes the upgrade.
    Reset-Fixture
    Copy-Item (Join-Path $fixture 'old.exe') $exe
    $spawned = Join-Path $fixture 'spawned.out'
    $spawn = Join-Path $fixture 'spawn.ps1'
    Set-Content -LiteralPath $spawn -Value "& '$installer' -Version fixture -BaseUrl '$mirror' -Dir '$dir' *>&1 | Out-File -LiteralPath '$spawned' -Append"
    $env:OUTPOST_SPAWN = "powershell.exe -NoProfile -ExecutionPolicy Bypass -File $spawn"
    Start-Process -FilePath $exe -ArgumentList 'start' -WindowStyle Hidden
    $env:OUTPOST_SPAWN = $null
    if (-not (Wait-For 120 { (Test-Path -LiteralPath $exe) -and ((& $exe version) -eq $newLine) -and @(Get-FixtureProcess | Where-Object { $_.ExecutablePath -eq $exe }).Count -gt 0 })) {
        $script:out = if (Test-Path -LiteralPath $spawned) { Get-Content -LiteralPath $spawned -Raw } else { '' }
        Fail 'the installer started inside outpost did not finish the upgrade'
    }
    $script:out = Get-Content -LiteralPath $spawned -Raw
    Expect-Out "This installer was started inside outpost's process tree"
    # The detached installer removes it once outpost is back (it may still be finishing).
    if (-not (Wait-For 30 { -not (Get-RecoveryTask) })) { Fail 'the recovery task outlived the detached upgrade' }

    Write-Host 'install.ps1: all tests passed'
} finally {
    Get-RecoveryTask | ForEach-Object { Unregister-ScheduledTask -TaskName $_.TaskName -Confirm:$false -ErrorAction SilentlyContinue }
    Stop-Fixture
    [Environment]::SetEnvironmentVariable('Path', $userPath, 'User')
    Remove-Item Function:\Get-CimInstance, Function:\Invoke-CimMethod -ErrorAction SilentlyContinue
    Start-Sleep -Milliseconds 500
    Remove-Item -LiteralPath $fixture -Recurse -Force -ErrorAction SilentlyContinue
}
