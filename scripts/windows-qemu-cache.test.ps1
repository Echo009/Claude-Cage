#requires -Version 7.0
. (Join-Path $PSScriptRoot 'windows-common.ps1')

function New-QemuCacheFixture {
    param([string]$Directory, [string]$Fingerprint)
    [void][IO.Directory]::CreateDirectory($Directory)
    $files = foreach ($name in @('qemu-system-x86_64.exe', 'qemu-img.exe', 'build-packages.txt', 'build-source-packages.txt')) {
        $path = Join-Path $Directory $name
        [IO.File]::WriteAllText($path, "$name $Fingerprint")
        @{ name = $name; sha256 = (Get-FileHash -LiteralPath $path -Algorithm SHA256).Hash }
    }
    @{ fingerprint = $Fingerprint; files = @($files) } | ConvertTo-Json -Depth 4 |
        Set-Content -LiteralPath (Join-Path $Directory 'cage-build.json')
}

$root = Join-Path (Get-WindowsWorkbenchTestBase) ('cage-qemu-cache-test-' + [guid]::NewGuid().ToString('N'))
[void][IO.Directory]::CreateDirectory($root)
try {
    $first = 'a' * 64
    $second = 'b' * 64
    $cached = Join-Path $root 'qemu-cache'
    $candidate = Join-Path $root 'candidate'
    New-QemuCacheFixture $cached $first
    New-QemuCacheFixture $candidate $second
    $lock = Enter-WindowsQemuOutputLock $cached
    try {
        $busy = $false
        try { [IO.File]::Open("$cached.lock", 'Open', 'ReadWrite', 'None').Dispose() }
        catch [IO.IOException] { $busy = $true }
        if (-not $busy) { throw 'The cache lock permitted a concurrent writer.' }

        $rejected = $false
        try { Publish-WindowsQemuRuntime -StagedDirectory "$candidate-missing" -Directory $cached -ManagedCache }
        catch [IO.IOException] { $rejected = $true }
        if (-not $rejected -or -not (Test-WindowsQemuBuildManifest $cached $first)) {
            throw 'A failed publish did not restore the previous verified runtime.'
        }

        # Simulate interruption after copying the new manifest over the old files.
        Copy-Item -LiteralPath (Join-Path $candidate 'cage-build.json') -Destination $cached -Force
        if (Test-WindowsQemuBuildManifest $cached $second) { throw 'A mixed cache passed manifest validation.' }
        Publish-WindowsQemuRuntime -StagedDirectory $candidate -Directory $cached -ManagedCache
        if (-not (Test-WindowsQemuBuildManifest $cached $second) -or (Test-Path -LiteralPath $candidate)) {
            throw 'The cache did not recover by publishing the verified candidate directory.'
        }
        $unowned = Join-Path $root 'unowned'
        [void][IO.Directory]::CreateDirectory($unowned)
        $notes = Join-Path $unowned 'notes.txt'
        [IO.File]::WriteAllText($notes, 'keep')
        New-QemuCacheFixture $candidate $first
        $rejected = $false
        try { Publish-WindowsQemuRuntime -StagedDirectory $candidate -Directory $unowned }
        catch { $rejected = $_.Exception.Message -like 'Choose an empty directory*' }
        if (-not $rejected -or [IO.File]::ReadAllText($notes) -ne 'keep') { throw 'A custom QEMU output replaced an unrelated directory.' }
    } finally { $lock.Dispose() }
    (Enter-WindowsQemuOutputLock $cached).Dispose()

    $downloads = Join-Path $root 'downloads'
    $script:downloadContent = 'truncated payload'
    # Exercise the built-in download path offline: without Node on the lookup,
    # Get-VerifiedDependency uses the Invoke-WebRequest stub below instead of
    # fetch-build-artifact.mjs, whose behavior fetch-build-artifact.test.mjs covers.
    function Get-BuildCommand {
        param([string[]]$Names, [switch]$Optional)
        if ($Names -contains 'node') { return $null }
        throw "Unexpected build tool lookup in the dependency test: $($Names -join ', ')"
    }
    function Invoke-WebRequest {
        param($Uri, $OutFile, $TimeoutSec, $MaximumRedirection)
        [IO.File]::WriteAllText($OutFile, $script:downloadContent)
    }
    $verifiedContent = 'verified payload'
    $dependency = @{
        url = 'https://example.com/keymaps.tar.gz'
        file = 'keymaps.tar.gz'
        algorithm = 'SHA256'
        hash = [Convert]::ToHexString([Security.Cryptography.SHA256]::HashData([Text.Encoding]::UTF8.GetBytes($verifiedContent)))
    }
    $rejected = $false
    try { $null = Get-VerifiedDependency $dependency $downloads }
    catch { $rejected = $_.Exception.Message -like 'Downloaded dependency checksum mismatch*' }
    if (-not $rejected -or @(Get-ChildItem -LiteralPath $downloads -Force).Count) { throw 'A failed download left an unverified cache entry.' }
    $script:downloadContent = $verifiedContent
    $archive = Get-VerifiedDependency $dependency $downloads
    if ([IO.File]::ReadAllText($archive) -ne $verifiedContent) { throw 'The verified download was not published on retry.' }

    # #517: SUBST and directory link resolution for QEMU build directory length warnings.
    $substMap = @{
        'Q:' = '\??\C:\Users\alice\Documents\projects\claude-cage\deep-build-dir'
        'R:' = '\??\Q:\nested'
        'S:' = '\??\C:\t'
        'U:' = '\??\UNC\fileserver\share\very\long\network\path\for\build'
        'C:' = '\Device\HarddiskVolume3'
    }
    $queryStub = { param([string]$Drive) $substMap[$Drive.ToUpperInvariant()] }
    $expandedLong = Expand-WindowsSubstPath -Path 'Q:\cage-qemu-1234567890ab' -QueryDosDevice $queryStub
    if (-not $expandedLong.SubstExpanded -or $expandedLong.Path -ne 'C:\Users\alice\Documents\projects\claude-cage\deep-build-dir\cage-qemu-1234567890ab') {
        throw "Unexpected SUBST expansion: $($expandedLong | ConvertTo-Json -Compress)"
    }
    $substWarning = Get-WindowsQemuStagePathWarning -StagePath 'Q:\cage-qemu-1234567890ab' -ResolvedPath $expandedLong.Path -SubstExpanded $expandedLong.SubstExpanded
    if (-not $substWarning -or $substWarning -notlike '*SUBST*' -or $substWarning -notlike "*$($expandedLong.Path)*") {
        throw "Expected explicit SUBST warning for long target, got: $substWarning"
    }
    $expandedChained = Expand-WindowsSubstPath -Path 'R:\cage-qemu-1234567890ab' -QueryDosDevice $queryStub
    if (-not $expandedChained.SubstExpanded -or $expandedChained.Path -ne 'C:\Users\alice\Documents\projects\claude-cage\deep-build-dir\nested\cage-qemu-1234567890ab') {
        throw "Unexpected chained SUBST expansion: $($expandedChained | ConvertTo-Json -Compress)"
    }
    $expandedShort = Expand-WindowsSubstPath -Path 'S:\cage-qemu-1234567890ab' -QueryDosDevice $queryStub
    $shortSubstWarning = Get-WindowsQemuStagePathWarning -StagePath 'S:\cage-qemu-1234567890ab' -ResolvedPath $expandedShort.Path -SubstExpanded $expandedShort.SubstExpanded
    if ($shortSubstWarning) {
        throw "Unexpected warning for SUBST drive with short target: $shortSubstWarning"
    }
    $expandedUnc = Expand-WindowsSubstPath -Path 'U:\cage-qemu-1234567890ab' -QueryDosDevice $queryStub
    if (-not $expandedUnc.SubstExpanded -or $expandedUnc.Path -ne '\\fileserver\share\very\long\network\path\for\build\cage-qemu-1234567890ab') {
        throw "Unexpected UNC SUBST expansion: $($expandedUnc | ConvertTo-Json -Compress)"
    }
    $physicalTarget = Join-Path $root 'very-long-physical-target-directory-name-exceeding-limit'
    [void][IO.Directory]::CreateDirectory($physicalTarget)
    $linkPath = Join-Path $root 'lnk'
    if ($IsWindows) {
        & cmd.exe /c mklink /J $linkPath $physicalTarget | Out-Null
        if ($LASTEXITCODE -ne 0) { throw 'Could not create directory junction fixture.' }
    } else {
        [void][IO.Directory]::CreateSymbolicLink($linkPath, $physicalTarget)
    }
    $resolvedLink = Resolve-WindowsPhysicalPath -Directory $linkPath -QueryDosDevice { param($d) $null }
    if ($resolvedLink.Path -notlike '*very-long-physical-target-directory-name-exceeding-limit*') {
        throw "Resolve-WindowsPhysicalPath did not resolve directory link: $($resolvedLink.Path)"
    }
    $junctionWarning = Get-WindowsQemuStagePathWarning -StagePath 'C:\lnk\cage-qemu-1234567890ab' -ResolvedPath 'C:\Users\alice\very\deep\directory\cage-qemu-1234567890ab' -SubstExpanded $false
    if (-not $junctionWarning -or $junctionWarning -notlike '*resolves to long physical path*') {
        throw "Expected resolved path warning for junction, got: $junctionWarning"
    }
    if (Get-WindowsQemuStagePathWarning -StagePath 'C:\t\cage-qemu-1234567890ab' -ResolvedPath 'C:\t\cage-qemu-1234567890ab' -SubstExpanded $false) {
        throw 'Short physical path triggered an unexpected warning.'
    }

    # #448: Resumable download & Save-ReleaseSourceTar behavior.
    $noSleep = { param($ms) }
    $sourceBytes = [Text.Encoding]::UTF8.GetBytes('synthetic qemu source tar payload for resumable download test')
    $gzipStreamBuffer = [IO.MemoryStream]::new()
    try {
        $gz = [IO.Compression.GZipStream]::new($gzipStreamBuffer, [IO.Compression.CompressionMode]::Compress, $true)
        try { $gz.Write($sourceBytes, 0, $sourceBytes.Length) } finally { $gz.Dispose() }
        $gzipBytes = $gzipStreamBuffer.ToArray()
    } finally { $gzipStreamBuffer.Dispose() }

    # 1) Interrupted transfer resumes from partial bytes and decompresses cleanly.
    $resumedTar = Join-Path $root 'resumed.tar'
    $resumeFlags = [Collections.Generic.List[bool]]::new()
    $chunkSize = [Math]::Max(1, [int][Math]::Floor($gzipBytes.Length / 5))
    $saved = Save-ReleaseSourceTar -Uri 'https://example.com/qemu-source.tar.gz' -Tar $resumedTar -Transfer {
        param($uri, $dest, $resume)
        $resumeFlags.Add($resume)
        $have = if ($resume -and (Test-Path -LiteralPath $dest)) { (Get-Item -LiteralPath $dest).Length } else { 0 }
        $next = [Math]::Min($gzipBytes.Length, $have + $chunkSize)
        $fs = [IO.File]::Open($dest, [IO.FileMode]::OpenOrCreate, [IO.FileAccess]::Write, [IO.FileShare]::None)
        try {
            $fs.Seek($have, [IO.SeekOrigin]::Begin) | Out-Null
            $fs.Write($gzipBytes, $have, $next - $have)
        } finally { $fs.Dispose() }
        if ($next -ge $gzipBytes.Length) { return [pscustomobject]@{ Code = 0; Http = '206' } }
        return [pscustomobject]@{ Code = 18; Http = '206' }
    } -SleepAction $noSleep
    if (-not $saved -or $resumeFlags.Count -lt 5 -or $resumeFlags[0] -ne $false -or $resumeFlags[1] -ne $true) {
        throw "Save-ReleaseSourceTar did not resume across >4 progressing chunks (saved=$saved, flags=$($resumeFlags -join ','))."
    }
    if ([Text.Encoding]::UTF8.GetString([IO.File]::ReadAllBytes($resumedTar)) -ne [Text.Encoding]::UTF8.GetString($sourceBytes)) {
        throw 'Resumed Save-ReleaseSourceTar output did not match original bytes.'
    }

    # 2) Range-refusal (curl exit 33) resets partial and retries from byte 0.
    $rangeResetFile = Join-Path $root 'range-reset.bin'
    $rangeCalls = [Collections.Generic.List[bool]]::new()
    Invoke-ResumableDownload -Uri 'https://example.com/archive.tar.gz' -Destination $rangeResetFile -Transfer {
        param($uri, $dest, $resume)
        $rangeCalls.Add($resume)
        if ($rangeCalls.Count -eq 1) {
            [IO.File]::WriteAllBytes($dest, $gzipBytes[0..3])
            return [pscustomobject]@{ Code = 18; Http = '200' }
        }
        if ($resume) { return [pscustomobject]@{ Code = 33; Http = '200' } }
        if (Test-Path -LiteralPath $dest) { throw 'Partial file was not cleared after Range refusal.' }
        [IO.File]::WriteAllBytes($dest, $gzipBytes)
        return [pscustomobject]@{ Code = 0; Http = '200' }
    } -SleepAction $noSleep
    if (($rangeCalls -join ',') -ne 'False,True,False') {
        throw "Unexpected Range-refusal sequence: $($rangeCalls -join ',')."
    }

    # 3) Permanent HTTP 404 fails immediately without retrying and falls back to Git.
    $missingTar = Join-Path $root 'missing.tar'
    $missingCalls = 0
    $missingResult = Save-ReleaseSourceTar -Uri 'https://example.com/missing.tar.gz' -Tar $missingTar -Transfer {
        param($uri, $dest, $resume)
        $script:missingCalls++
        return [pscustomobject]@{ Code = 22; Http = '404' }
    } -SleepAction $noSleep
    if ($missingResult -ne $false -or $missingCalls -ne 1) {
        throw "Expected immediate fallback on 404, got result=$missingResult calls=$missingCalls."
    }

    # 4) Four consecutive stalled attempts without new bytes fail and clean up partial.
    $stalledFile = Join-Path $root 'stalled.bin'
    $stallCalls = 0
    $stallFailed = $false
    try {
        Invoke-ResumableDownload -Uri 'https://example.com/stalled.tar.gz' -Destination $stalledFile -Transfer {
            param($uri, $dest, $resume)
            $script:stallCalls++
            if ($script:stallCalls -eq 1) { [IO.File]::WriteAllBytes($dest, $gzipBytes[0..3]) }
            return [pscustomobject]@{ Code = 28; Http = '206' }
        } -SleepAction $noSleep
    } catch { $stallFailed = $_.Exception.Message -like 'Could not download*' }
    if (-not $stallFailed -or $stallCalls -ne 5 -or (Test-Path -LiteralPath $stalledFile)) {
        throw "Stalled download did not fail cleanly (failed=$stallFailed calls=$stallCalls exists=$(Test-Path -LiteralPath $stalledFile))."
    }

    # 5) Corrupted gzip fails decompression cleanly and falls back to Git.
    $corruptTar = Join-Path $root 'corrupt.tar'
    $corruptResult = Save-ReleaseSourceTar -Uri 'https://example.com/corrupt.tar.gz' -Tar $corruptTar -Transfer {
        param($uri, $dest, $resume)
        [IO.File]::WriteAllText($dest, 'not a gzip stream')
        return [pscustomobject]@{ Code = 0; Http = '200' }
    } -SleepAction $noSleep
    if ($corruptResult -ne $false -or (Test-Path -LiteralPath $corruptTar) -or (Test-Path -LiteralPath "$corruptTar.gz")) {
        throw 'Corrupt gzip did not clean up and fall back.'
    }

    Write-Output 'PASS: QEMU cache locking, rollback, interrupted rebuild recovery, custom output ownership, dependency retry, SUBST/link path check, and resumable release source tar.'
} finally { Remove-Item -LiteralPath $root -Recurse -Force }
