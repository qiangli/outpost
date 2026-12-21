# Compatibility bootstrap: one verified bashy archive, then bashy self install.
# Legacy INSTALL_DIR, OUTPOST_VERSION, SERVICE, NO_SERVICE, REPO environment remain valid.
# BASHY_RELEASE_BASE (or -BaseUrl) names a local mirror laid out like the GitHub release
# download base: <base>/latest, <base>/<tag>/<asset>, <base>/<tag>/checksums.txt; an http(s)
# URL or a directory. The mirror supplies the archive AND its checksums;
# BASHY_RELEASE_CHECKSUMS=github keeps the upstream digests instead.
#
# An outpost this user already has in the install directory (any older release, running
# or not) is upgraded in place: stopped, replaced, restarted, and its version checked.
# Another user's outpost is reported and never touched.
[CmdletBinding()]
param(
    [string]$Dir = '', [string]$Version = '', [string]$BaseUrl = '',
    [switch]$Service, [switch]$NoService, [switch]$User, [switch]$System
)
$ErrorActionPreference = 'Stop'
$PSNativeCommandUseErrorActionPreference = $false
# This script's own text and arguments, for continuing outside outpost's process tree.
$selfScript = $MyInvocation.MyCommand.ScriptBlock
$selfParams = $PSBoundParameters
[Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12
if ($User -and $System) { throw '-User and -System are mutually exclusive' }
if ($Service -and $NoService) { throw '-Service and -NoService are mutually exclusive' }
$repo = if ($env:REPO) { $env:REPO } else { 'qiangli/bashy' }
if (-not $Dir) { $Dir = if ($env:INSTALL_DIR) { $env:INSTALL_DIR } elseif ($env:DHNT_BIN_DIR) { $env:DHNT_BIN_DIR } else { Join-Path $env:LOCALAPPDATA 'outpost' } }
if (-not $Version) { $Version = if ($env:BASHY_VERSION) { $env:BASHY_VERSION } else { $env:OUTPOST_VERSION } }
if (-not $BaseUrl) { $BaseUrl = $env:BASHY_RELEASE_BASE }
$mirror = $BaseUrl.TrimEnd('/', '\')
$mirrorIsUrl = $mirror -match '^https?://'
function Get-MirrorFile([string]$Path, [string]$Dest) {
    if ($mirrorIsUrl) { Invoke-WebRequest "$mirror/$Path" -OutFile $Dest -UseBasicParsing }
    else { Copy-Item -LiteralPath (Join-Path $mirror $Path) -Destination $Dest }
}
# Default: no service - outpost stays dormant until `bashy login` (the
# `bashy self install` contract). Opt in with -Service or SERVICE=1;
# -NoService and NO_SERVICE=1 force the default.
$installService = [bool]$env:SERVICE
if ($NoService -or $env:NO_SERVICE) { $installService = $false }
if ($Service) { $installService = $true }
if (($User -or $System) -and -not $installService) { throw 'service scope requires service installation' }
$architecture = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
switch ($architecture) { 'AMD64' { $arch = 'amd64' } 'ARM64' { $arch = 'arm64' } default { throw "unsupported architecture: $architecture" } }
if (-not $Version -or $Version -eq 'latest') {
    if ($mirror) { $latestFile = Join-Path ([IO.Path]::GetTempPath()) ('bashy-latest-' + [IO.Path]::GetRandomFileName()); Get-MirrorFile 'latest' $latestFile; $Version = (Get-Content $latestFile -Raw).Trim(); Remove-Item $latestFile -ErrorAction SilentlyContinue }
    else { $release = Invoke-RestMethod "https://api.github.com/repos/$repo/releases/latest"; $Version = $release.tag_name }
}
if ($Version -notmatch '^[A-Za-z0-9._-]+$') { throw 'invalid release tag' }
$asset = "bashy-windows-$arch.zip"
$base = "https://github.com/$repo/releases/download/$Version"
# ---- outposts already on this computer ----
$installDir = [IO.Path]::GetFullPath($Dir).TrimEnd('\')
$exe = Join-Path $installDir 'outpost.exe'
$me = [Security.Principal.WindowsIdentity]::GetCurrent().Name
$adminPort = if ($env:OUTPOST_ADMIN_ADDR) { ($env:OUTPOST_ADMIN_ADDR -split ':')[-1] } else { '17777' }
# The release tag (or build commit) an outpost reports. Plain `version` is the one
# form every release understands.
function Get-OutpostVersion([string]$Path) {
    $ErrorActionPreference = 'Continue'
    $line = ''
    try { $line = [string](& $Path version 2>$null | Select-Object -First 1) } catch { }
    if ($line -match '^(?:outpost(?: version)? )?(v[0-9][0-9A-Za-z.+-]*|[0-9a-f]{7,40})(?:[- (].*)?$') { $Matches[1] } else { 'unknown' }
}
function Get-Quoted([string]$Text) { "'" + $Text.Replace("'", "''") + "'" }
# Every outpost process, and the bashy monitor an outpost supervisor starts, with its
# owner. Windows shows a user without elevation neither the path nor (often) the
# owner of another user's process.
function Get-OutpostProcess {
    @(Get-CimInstance Win32_Process -Filter "Name='outpost.exe' OR Name='bashy.exe'" -ErrorAction SilentlyContinue | ForEach-Object {
        $owner = Invoke-CimMethod -InputObject $_ -MethodName GetOwner -ErrorAction SilentlyContinue
        [pscustomobject]@{
            Id = [int]$_.ProcessId; Name = [string]$_.Name; Path = [string]$_.ExecutablePath; CommandLine = [string]$_.CommandLine
            User = if ($owner -and $owner.User) { if ($owner.Domain) { "$($owner.Domain)\$($owner.User)" } else { [string]$owner.User } } else { '' }
        }
    })
}
# This user's processes run from the install directory.
function Get-MyOutpost {
    @(Get-OutpostProcess | Where-Object {
        $_.User -eq $me -and $_.Path -and (Split-Path $_.Path -Parent) -eq $installDir -and
        ($_.Name -eq 'outpost.exe' -or $_.CommandLine -match '\ssupervisord(\s|$)')
    })
}
function Wait-Until([int]$Seconds, [scriptblock]$Condition) {
    for ($i = 0; $i -lt $Seconds; $i++) { if (& $Condition) { return $true }; Start-Sleep -Seconds 1 }
    [bool](& $Condition)
}
function Stop-MyOutpost {
    $ErrorActionPreference = 'Continue'
    # The supervisor's whole tree first (daemon, monitor, services), then any leftover.
    foreach ($p in @(Get-MyOutpost | Sort-Object { $_.CommandLine -notmatch '\ssupervisord(\s|$)' })) {
        & taskkill.exe /PID $p.Id /T /F 2>&1 | Out-Null
    }
    $null = Wait-Until 10 { @(Get-MyOutpost).Count -eq 0 }
}
# The boot or logon task, when it is this user's and launches this outpost.
function Get-MyOutpostTask {
    $task = Get-ScheduledTask -TaskName 'outpost' -ErrorAction SilentlyContinue
    if ($task -and @($task.Actions | Where-Object { $_.Execute -eq $exe }).Count -gt 0) { $task }
}
function Start-MyOutpost([bool]$Supervised) {
    $ErrorActionPreference = 'Continue'
    $isRunning = { @(Get-MyOutpost | Where-Object { $_.Name -eq 'outpost.exe' }).Count -gt 0 }
    if (Get-MyOutpostTask) {
        Start-ScheduledTask -TaskName 'outpost' -ErrorAction SilentlyContinue
        if (Wait-Until 30 $isRunning) { return $true }
    }
    if (-not (& $isRunning)) {
        $sub = if ($Supervised) { 'supervisord' } else { 'start' }
        Start-Process -FilePath $exe -ArgumentList $sub -WindowStyle Hidden
    }
    Wait-Until 15 $isRunning
}
# The restore and restart after an installer that dies half way (killed with
# outpost's tree, the window closed, the machine sleeping) belong to a one-shot
# task, registered before outpost.exe is moved aside: it outlives this process.
# While this installer is alive (its pid and start time in the lock file) the task
# does nothing; once it is gone, the task puts the previous outpost.exe back if no
# new one is in place, starts outpost if it was running, and removes itself.
$recoveryTag = -join ((New-Object Security.Cryptography.SHA256Managed).ComputeHash([Text.Encoding]::UTF8.GetBytes($installDir.ToLowerInvariant()))[0..3] | ForEach-Object { $_.ToString('x2') })
$recoveryTask = "outpost-upgrade-recovery-$recoveryTag"
$recoveryScript = Join-Path $installDir 'outpost-upgrade-recovery.ps1'
$recoveryLock = Join-Path $installDir 'outpost-upgrade.lock'
$recoveryLog = Join-Path $installDir 'outpost-upgrade-recovery.log'
function Register-UpgradeRecovery([string]$Previous, [bool]$WasRunning, [bool]$Supervised) {
    $self = Get-Process -Id $PID
    Set-Content -LiteralPath $recoveryLock -Value @($PID, $self.StartTime.ToFileTimeUtc())
    $values = @(
        ('$exe = ' + (Get-Quoted $exe)), ('$previous = ' + (Get-Quoted $Previous)), ('$lock = ' + (Get-Quoted $recoveryLock)),
        ('$log = ' + (Get-Quoted $recoveryLog)), ('$task = ' + (Get-Quoted $recoveryTask)),
        ('$wasRunning = $' + $WasRunning.ToString().ToLower()), ('$sub = ' + $(if ($Supervised) { "'supervisord'" } else { "'start'" }))
    ) -join "`n"
    $body = @'
$ErrorActionPreference = 'Continue'
function Note([string]$Text) { Add-Content -LiteralPath $log -Value ((Get-Date).ToString('s') + ' ' + $Text) }
function Test-Up { @(Get-CimInstance Win32_Process -Filter "Name='outpost.exe'" -ErrorAction SilentlyContinue | Where-Object { $_.ExecutablePath -eq $exe }).Count -gt 0 }
if (Test-Path -LiteralPath $lock) {
$l = @(Get-Content -LiteralPath $lock)
$p = Get-Process -Id ([int]$l[0]) -ErrorAction SilentlyContinue
$age = ((Get-Date) - (Get-Item -LiteralPath $lock).LastWriteTime).TotalMinutes
if ($p -and $p.StartTime.ToFileTimeUtc() -eq [long]$l[1] -and $age -lt 30) { return } # the installer is still at work
}
if (-not (Test-Path -LiteralPath $exe) -and (Test-Path -LiteralPath $previous)) {
Move-Item -LiteralPath $previous -Destination $exe
Note "the installer ended half way: put the previous outpost back ($previous)"
}
if ($wasRunning -and -not (Test-Up)) {
$t = Get-ScheduledTask -TaskName 'outpost' -ErrorAction SilentlyContinue
if ($t -and @($t.Actions | Where-Object { $_.Execute -eq $exe }).Count -gt 0) { Start-ScheduledTask -TaskName 'outpost' -ErrorAction SilentlyContinue; Note 'started the outpost task' }
for ($i = 0; $i -lt 20 -and -not (Test-Up); $i++) { Start-Sleep -Seconds 1 }
if (-not (Test-Up)) { Start-Process -FilePath $exe -ArgumentList $sub -WindowStyle Hidden; Note "started $exe $sub" }
for ($i = 0; $i -lt 15 -and -not (Test-Up); $i++) { Start-Sleep -Seconds 1 }
if (-not (Test-Up)) { Note 'outpost did not start; the next try is in a minute'; return }
}
Note 'outpost is in place; recovery done'
Unregister-ScheduledTask -TaskName $task -Confirm:$false -ErrorAction SilentlyContinue
Remove-Item -LiteralPath $lock, $PSCommandPath -Force -ErrorAction SilentlyContinue
'@
    [IO.File]::WriteAllText($recoveryScript, $values + "`n" + $body, (New-Object Text.UTF8Encoding $true))
    $parseErrors = $null
    $null = [Management.Automation.Language.Parser]::ParseFile($recoveryScript, [ref]$null, [ref]$parseErrors)
    if ($parseErrors.Count) {
        Remove-Item -LiteralPath $recoveryLock, $recoveryScript -Force -ErrorAction SilentlyContinue
        throw "the recovery script did not parse ($($parseErrors[0].Message)), so the running outpost was not touched. Fix: report this installer defect; outpost keeps running as it was."
    }
    $ps = Join-Path $env:SystemRoot 'System32\WindowsPowerShell\v1.0\powershell.exe'
    $action = New-ScheduledTaskAction -Execute $ps -Argument "-NoProfile -NonInteractive -ExecutionPolicy Bypass -File `"$recoveryScript`""
    $trigger = New-ScheduledTaskTrigger -Once -At (Get-Date).AddMinutes(1) -RepetitionInterval (New-TimeSpan -Minutes 1) -RepetitionDuration (New-TimeSpan -Hours 2)
    $settings = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -ExecutionTimeLimit (New-TimeSpan -Minutes 5) -MultipleInstances IgnoreNew
    # S4U runs it with nobody logged on (the case over SSH); a user who may not
    # register S4U gets a task that runs while they are logged on.
    $registered = $false
    foreach ($logon in 'S4U', 'Interactive') {
        try {
            $principal = New-ScheduledTaskPrincipal -UserId $me -LogonType $logon -RunLevel Limited
            $null = Register-ScheduledTask -TaskName $recoveryTask -Action $action -Trigger $trigger -Settings $settings -Principal $principal -Force
            $registered = $true; break
        } catch { }
    }
    if (-not $registered) {
        Remove-Item -LiteralPath $recoveryLock, $recoveryScript -Force -ErrorAction SilentlyContinue
        throw "could not register the recovery task $recoveryTask, so the running outpost was not touched. Fix: run the installer in an elevated PowerShell."
    }
}
function Remove-UpgradeRecovery {
    Unregister-ScheduledTask -TaskName $recoveryTask -Confirm:$false -ErrorAction SilentlyContinue
    Remove-Item -LiteralPath $recoveryLock, $recoveryScript -Force -ErrorAction SilentlyContinue
}
# The outpost task restarts a killed outpost: Task Scheduler's restart-on-failure
# covers only a start that fails, so the task also gets a trigger every minute.
# The task never runs twice, and outpost supervisord refuses a second copy.
# Releases before rc.59 registered the task without it; it is added here.
function Add-OutpostRestartTrigger {
    $ErrorActionPreference = 'Continue'
    $task = Get-MyOutpostTask
    if (-not $task -or @($task.Triggers | Where-Object { $_.Repetition -and $_.Repetition.Interval }).Count -gt 0) { return }
    try {
        $every = New-ScheduledTaskTrigger -Once -At (Get-Date) -RepetitionInterval (New-TimeSpan -Minutes 1)
        $null = Set-ScheduledTask -TaskName 'outpost' -Trigger (@($task.Triggers) + $every) -ErrorAction Stop
        Write-Host 'The outpost task now restarts a stopped outpost within a minute.'
    } catch {
        Write-Host "The outpost task could not be given its restart trigger ($($_.Exception.Message.Trim())). Fix: in an elevated PowerShell, run: & $(Get-Quoted $exe) service install --system"
    }
}
# The installer, when run from inside outpost's own process tree (an outpost SSH
# session, or an agent's tool call over one), is killed half way by the stop below,
# which ends outpost's whole tree. It then continues outside that tree.
function Test-InOutpostTree {
    $ids = @{}
    foreach ($p in @(Get-MyOutpost)) { $ids[$p.Id] = $true }
    if ($ids.Count -eq 0) { return $false }
    $parent = @{}
    foreach ($p in @(CimCmdlets\Get-CimInstance Win32_Process -ErrorAction SilentlyContinue)) { $parent[[int]$p.ProcessId] = [int]$p.ParentProcessId }
    $id = $PID
    for ($i = 0; $i -lt 64; $i++) {
        if ($ids.ContainsKey($id)) { return $true }
        if (-not $parent.ContainsKey($id) -or $parent[$id] -eq $id -or $parent[$id] -eq 0) { return $false }
        $id = $parent[$id]
    }
    $false
}
function Start-DetachedInstall {
    $work = Join-Path ([IO.Path]::GetTempPath()) ('outpost-install-' + [IO.Path]::GetRandomFileName())
    $null = New-Item -ItemType Directory -Path $work
    $script = Join-Path $work 'install.ps1'; $runner = Join-Path $work 'run.ps1'
    $log = Join-Path $work 'install.log'; $rcFile = Join-Path $work 'install.rc'
    $utf8 = New-Object Text.UTF8Encoding $true
    [IO.File]::WriteAllText($script, $selfScript.ToString(), $utf8)
    $argMap = [ordered]@{}
    foreach ($k in $selfParams.Keys) { $argMap[$k] = $selfParams[$k] }
    $argMap['Version'] = $Version # resolved once: the run outside installs the same release
    $argText = @(foreach ($k in $argMap.Keys) {
        $v = $argMap[$k]
        if ($v -is [Management.Automation.SwitchParameter]) { if ($v.IsPresent) { "-$k" } } else { "-$k " + (Get-Quoted ([string]$v)) }
    }) -join ' '
    # A process started through WMI gets the user's stored environment, not this
    # session's: carry the installer's settings over.
    $envText = @(Get-ChildItem Env: | Where-Object { $_.Name -match '^(BASHY_|OUTPOST_)' -or $_.Name -in 'REPO', 'INSTALL_DIR', 'DHNT_BIN_DIR', 'SERVICE', 'NO_SERVICE' } |
        ForEach-Object { '$env:' + $_.Name + ' = ' + (Get-Quoted $_.Value) }) -join "`n"
    $runnerText = @"
`$ErrorActionPreference = 'Continue'
$envText
`$env:OUTPOST_INSTALL_DETACHED = '1'
`$code = 0
try { & $(Get-Quoted $script) $argText *>&1 | ForEach-Object { "`$_" } | Out-File -LiteralPath $(Get-Quoted $log) -Append -Encoding utf8 }
catch { "`$_" | Out-File -LiteralPath $(Get-Quoted $log) -Append -Encoding utf8; `$code = 1 }
Set-Content -LiteralPath $(Get-Quoted $rcFile) -Value `$code
"@
    [IO.File]::WriteAllText($runner, $runnerText, $utf8)
    $hostExe = Join-Path $env:SystemRoot 'System32\WindowsPowerShell\v1.0\powershell.exe'
    $r = CimCmdlets\Invoke-CimMethod -ClassName Win32_Process -MethodName Create -Arguments @{ CommandLine = "`"$hostExe`" -NoProfile -NonInteractive -ExecutionPolicy Bypass -File `"$runner`"" }
    if ($r.ReturnValue -ne 0) { throw "could not start the installer outside outpost's process tree (Win32_Process.Create returned $($r.ReturnValue)). Fix: run the installer from a PowerShell that outpost did not start (the console, or a scheduled task)." }
    Write-Host "This installer was started inside outpost's process tree, and stopping outpost would end it half way. It continues outside that tree (pid $($r.ProcessId)); its log is $log."
    Write-Host "This session may end when outpost stops. Reconnect, then read the log; $rcFile holds its exit code (0 = done)."
    $seen = 0
    $drain = { if (Test-Path -LiteralPath $log) { $lines = @(Get-Content -LiteralPath $log); for (; $seen -lt $lines.Count; $seen++) { Write-Host $lines[$seen] } } }
    while (-not (Test-Path -LiteralPath $rcFile)) {
        . $drain
        if (-not (Get-Process -Id $r.ProcessId -ErrorAction SilentlyContinue) -and -not (Test-Path -LiteralPath $rcFile)) {
            . $drain
            throw "the installer outside outpost's process tree ended without a result; its log is $log"
        }
        Start-Sleep -Seconds 1
    }
    . $drain
    if ([string](Get-Content -LiteralPath $rcFile -Raw).Trim() -ne '0') { throw "the installer outside outpost's process tree failed; its output is above and in $log" }
}
if (-not $env:OUTPOST_INSTALL_DETACHED -and (Test-Path -LiteralPath $exe -PathType Leaf) -and (Test-InOutpostTree)) {
    Start-DetachedInstall
    return
}

$temp = Join-Path ([IO.Path]::GetTempPath()) ('bashy-install-' + [IO.Path]::GetRandomFileName())
$null = New-Item -ItemType Directory -Path $temp
try {
    $archive = Join-Path $temp $asset
    $checksums = Join-Path $temp 'checksums.txt'
    if ($mirror) {
        Get-MirrorFile "$Version/$asset" $archive
        if ($env:BASHY_RELEASE_CHECKSUMS -eq 'github') { Invoke-WebRequest "$base/checksums.txt" -OutFile $checksums -UseBasicParsing }
        else { Get-MirrorFile "$Version/checksums.txt" $checksums }
    } else {
        Invoke-WebRequest "$base/$asset" -OutFile $archive -UseBasicParsing
        Invoke-WebRequest "$base/checksums.txt" -OutFile $checksums -UseBasicParsing
    }
    $matches = @(Get-Content $checksums | Where-Object { $_ -match ('^[0-9a-fA-F]{64}\s+\*?' + [regex]::Escape($asset) + '$') })
    if ($matches.Count -ne 1) { throw 'missing or duplicate archive checksum' }
    $expected = ($matches[0] -split '\s+')[0]
    if ((Get-FileHash $archive -Algorithm SHA256).Hash -ne $expected) { throw 'archive sha256 mismatch' }
    Expand-Archive $archive -DestinationPath $temp
    # Another user's outpost: name it, leave it alone, say how to remove it.
    function Show-OtherOutpost {
        $ErrorActionPreference = 'Continue'
        $found = @(Get-OutpostProcess | Where-Object { $_.Name -eq 'outpost.exe' -and $_.User -ne $me } | ForEach-Object {
            $port = ''
            try { $port = [string](Get-NetTCPConnection -State Listen -OwningProcess $_.Id -ErrorAction Stop | Where-Object { $_.LocalPort -eq [int]$adminPort } | Select-Object -First 1).LocalPort } catch { }
            if (-not $port -and $_.CommandLine -match '--admin-addr[= ]\S*:(\d+)') { $port = $Matches[1] }
            [pscustomobject]@{ User = $_.User; Id = $_.Id; Path = $_.Path; Port = $port }
        })
        $users = Split-Path $env:USERPROFILE -Parent
        # An install in another user's profile. The profile folder names the user: a file's
        # owner does not (an administrator's own files belong to the Administrators group).
        foreach ($file in @(Get-ChildItem -Path (Join-Path $users '*\AppData\Local\outpost\outpost.exe') -ErrorAction SilentlyContinue)) {
            if ($file.FullName.StartsWith($env:USERPROFILE + '\', [StringComparison]::OrdinalIgnoreCase)) { continue }
            $running = @($found | Where-Object { $_.Path -eq $file.FullName })
            if ($running.Count -gt 0) { continue }
            $profileUser = $file.FullName.Substring($users.Length).Trim('\').Split('\')[0]
            $sameUser = @($found | Where-Object { ($_.User -split '\\')[-1] -eq $profileUser } | Select-Object -First 1)
            $name = if ($sameUser.Count -gt 0) { $sameUser[0].User } else { $profileUser }
            $found += [pscustomobject]@{ User = $name; Id = 0; Path = $file.FullName; Port = '' }
        }
        if ($found.Count -eq 0) { return }
        Write-Host "Another user's outpost is on this computer. It was left alone:"
        foreach ($group in @($found | Group-Object User)) {
            $name = if ($group.Name) { $group.Name } else { 'another user (Windows shows the name only to an Administrator)' }
            $ids = @($group.Group | Where-Object { $_.Id } | ForEach-Object { $_.Id })
            $path = [string]($group.Group | Where-Object { $_.Path } | Select-Object -First 1).Path
            $port = [string]($group.Group | Where-Object { $_.Port } | Select-Object -First 1).Port
            $version = if ($path -and (Test-Path -LiteralPath $path)) { Get-OutpostVersion $path } else { 'unknown' }
            $state = 'not running'
            $remove = @()
            if ($ids.Count -gt 0) {
                $state = 'running (pid ' + ($ids -join ' ') + '), admin port ' + $(if ($port) { $port } else { "$adminPort (the default)" })
                $remove += 'Stop-Process -Id ' + ($ids -join ',') + ' -Force'
            }
            if ($path) { $remove += 'Remove-Item -LiteralPath ' + (Get-Quoted $path) + ' -Force' }
            elseif (-not (Get-ScheduledTask -TaskName 'outpost' -ErrorAction SilentlyContinue)) { $remove += "Unregister-ScheduledTask -TaskName outpost -Confirm:`$false" }
            Write-Host ('  user {0}: outpost {1}, {2}{3}' -f $name, $version, $state, $(if ($path) { ", $path" } else { '' }))
            Write-Host ('  To remove it, in an elevated PowerShell: ' + ($remove -join '; '))
        }
    }
    Show-OtherOutpost

    # This user's outpost in the install directory. The old binary is moved aside first,
    # so nothing can relaunch it while it is stopped and replaced; it comes back if the
    # install fails.
    $oldVersion = ''; $previous = ''; $wasRunning = $false; $wasSupervised = $false
    if (Test-Path -LiteralPath $exe -PathType Leaf) {
        $oldVersion = Get-OutpostVersion $exe
        $mine = @(Get-MyOutpost | Where-Object { $_.Name -eq 'outpost.exe' })
        $wasRunning = $mine.Count -gt 0
        $wasSupervised = @($mine | Where-Object { $_.CommandLine -match '\ssupervisord(\s|$)' }).Count -gt 0
        Write-Host "Upgrading this user's outpost $oldVersion in $installDir."
        $previous = "$exe.previous"
        Remove-Item -LiteralPath $previous -Force -ErrorAction SilentlyContinue
        if (Test-Path -LiteralPath $previous) { $previous = "$exe.previous-" + [IO.Path]::GetRandomFileName() }
        Register-UpgradeRecovery $previous $wasRunning $wasSupervised
        Move-Item -LiteralPath $exe -Destination $previous
        if ($wasRunning) {
            Write-Host 'Stopping the running outpost.'
            Stop-MyOutpost
        }
    }
    $installArgs = @('self', 'install', '--dir', $Dir)
    if ($installService) {
        $installArgs += '--service'
        if ($User) { $installArgs += '--user' } else { $installArgs += '--system' }
    }
    # Windows PowerShell 5.1 turns native stderr into a terminating NativeCommandError under ErrorActionPreference 'Stop' when the caller redirects the installer's output (*>&1, as agent tool runners do). bashy writes progress to stderr, so judge this call by its exit code alone (as the helpers above already do), never by its stderr. Capture bashy's merged output instead of letting it stream: on success it is replayed below, and on failure it rides in the thrown error, because a caller capturing *>&1 into a variable loses everything streamed before a throw and would never see why bashy failed.
    $installEAP = $ErrorActionPreference
    $installOut = @()
    try {
        $ErrorActionPreference = 'Continue'
        $installOut = @(& (Join-Path $temp 'bashy.exe') @installArgs 2>&1 | ForEach-Object { "$_" })
        $installCode = $LASTEXITCODE
    } finally {
        $ErrorActionPreference = $installEAP
    }
    if ($installCode -ne 0) {
        $code = $installCode
        $fix = 'Fix: resolve the cause shown in the bashy output, then re-run: & ([scriptblock]::Create((irm https://dhnt.io/install.ps1)))'
        $bashyOut = if ($installOut.Count) { "`nbashy output:`n" + ($installOut -join "`n") } else { '' }
        if ($previous) {
            Remove-Item -LiteralPath $exe -Force -ErrorAction SilentlyContinue
            Move-Item -LiteralPath $previous -Destination $exe
            if ($wasRunning) { $null = Start-MyOutpost $wasSupervised }
            throw "bashy self install failed ($code). The previous outpost $oldVersion is back in place. $fix$bashyOut"
        }
        throw "bashy self install failed ($code). $fix$bashyOut"
    }
    foreach ($line in $installOut) { Write-Host $line }
    $newVersion = if (Test-Path -LiteralPath $exe -PathType Leaf) { Get-OutpostVersion $exe } else { 'missing' }
    $wantVersion = Get-OutpostVersion (Join-Path $temp 'outpost.exe')
    if ($newVersion -ne $wantVersion) { throw "The installed outpost reports $newVersion, not the release that was downloaded ($Version)." }
    if ($previous) {
        # A requested service registration has already started the new outpost itself.
        if ($wasRunning -and -not $installService) {
            if (-not (Start-MyOutpost $wasSupervised)) { throw "outpost $newVersion is installed, but it did not start again. Start it with: & $(Get-Quoted $exe) start" }
            Write-Host "Upgraded outpost $oldVersion to $newVersion and restarted it."
        } else { Write-Host "Upgraded outpost $oldVersion to $newVersion." }
    } else { Write-Host "Installed outpost $newVersion." }
    $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
    if (($userPath -split ';') -notcontains $Dir) { [Environment]::SetEnvironmentVariable('Path', (($userPath, $Dir | Where-Object { $_ }) -join ';'), 'User') }
} finally {
    Remove-Item -Recurse -Force $temp -ErrorAction SilentlyContinue
    if ($previous) {
        # Done, or failed with outpost back as it was: the recovery task is no longer
        # needed. Otherwise it stays armed and finishes the job within a minute.
        $up = @(Get-MyOutpost | Where-Object { $_.Name -eq 'outpost.exe' }).Count -gt 0
        if ((Test-Path -LiteralPath $exe -PathType Leaf) -and ($up -or -not $wasRunning)) { Remove-UpgradeRecovery }
        else {
            Remove-Item -LiteralPath $recoveryLock -Force -ErrorAction SilentlyContinue
            Write-Host "outpost is not back yet; the recovery task $recoveryTask restores and starts it within a minute (log: $recoveryLog)."
        }
    }
    if (Test-Path -LiteralPath $exe -PathType Leaf) { Add-OutpostRestartTrigger }
}
