$ErrorActionPreference = "Stop"
. (Join-Path $PSScriptRoot "start-auditor.ps1")
$temp = Join-Path ([IO.Path]::GetTempPath()) ("seo-web-launcher-" + [Guid]::NewGuid().ToString("N"))
$null = New-Item -ItemType Directory -Path $temp
$oldToken = $env:WEB_ACCESS_TOKEN
$oldPort = $env:WEB_PORT
try {
    $env:WEB_ACCESS_TOKEN = $null
    $env:WEB_PORT = $null
    Copy-Item -LiteralPath (Join-Path $PSScriptRoot ".env.example") -Destination (Join-Path $temp ".env.example")
    $settings = Initialize-AuditorEnvironment -Directory $temp
    $before = [IO.File]::ReadAllText((Join-Path $temp ".env"))
    if ([Environment]::OSVersion.Platform -eq [PlatformID]::Win32NT) {
        $acl = Get-Acl -LiteralPath (Join-Path $temp '.env')
        if (-not $acl.AreAccessRulesProtected -or @($acl.Access | Where-Object IsInherited).Count -ne 0) { throw 'Private .env inherits permissions.' }
        $allowed = @([Security.Principal.WindowsIdentity]::GetCurrent().User.Value, 'S-1-5-18', 'S-1-5-32-544')
        foreach ($entry in $acl.Access) {
            if ($entry.IdentityReference.Translate([Security.Principal.SecurityIdentifier]).Value -notin $allowed) { throw 'Unexpected .env reader.' }
        }
    }
    if ($settings["WEB_ACCESS_TOKEN"] -notmatch '^[0-9a-f]{64}$') { throw "Access token was not generated." }
    if ($before.Contains("change-me-locally") -or $before.Contains("local-development-only-fingerprint-key")) { throw "Placeholder secrets remain." }
    $again = Initialize-AuditorEnvironment -Directory $temp
    $after = [IO.File]::ReadAllText((Join-Path $temp ".env"))
    if ($before -ne $after -or $again["WEB_ACCESS_TOKEN"] -ne $settings["WEB_ACCESS_TOKEN"]) { throw "Existing credentials were overwritten." }
    $env:WEB_PORT = "8088"
    $override = Initialize-AuditorEnvironment -Directory $temp
    if ($override["WEB_PORT"] -ne "8088") { throw "Environment precedence differs from Compose." }

    # Windows PowerShell 5.1 reads a script without BOM in the ANSI code page.
    foreach ($script in Get-ChildItem -LiteralPath $PSScriptRoot -Filter '*.ps1' -File) {
        $bytes = [IO.File]::ReadAllBytes($script.FullName)
        $hasBom = $bytes.Length -ge 3 -and $bytes[0] -eq 0xEF -and $bytes[1] -eq 0xBB -and $bytes[2] -eq 0xBF
        if (-not $hasBom -and @($bytes | Where-Object { $_ -gt 127 }).Count -gt 0) { throw "$($script.Name) needs a UTF-8 BOM for Windows PowerShell 5.1." }
    }

    & {
        $dockerCalls = New-Object System.Collections.Generic.List[string]
        $previousExitCode = $global:LASTEXITCODE
        $previousRestart = $env:AUDITOR_RESTART
        $env:AUDITOR_RESTART = $null
        function docker {
            $dockerCalls.Add(($args -join ' ') + '|' + $env:AUDITOR_RESTART + '|' + $env:AUDITOR_MODE)
            $global:LASTEXITCODE = 0
            if ($args[1] -eq 'up') { $global:LASTEXITCODE = 1 }
        }
        function Initialize-AuditorEnvironment { return @{ WEB_PORT = '8080'; WEB_ACCESS_TOKEN = 'test' } }
        try {
            $failed = $false
            try { Start-Auditor } catch { $failed = $true }
            if (-not $failed) { throw 'The launcher ignored a failed docker compose up.' }
            if ($dockerCalls[$dockerCalls.Count - 1] -ne 'compose up -d --build --wait --wait-timeout 180|unless-stopped|serve') { throw 'Scheduled audits would not survive a reboot.' }
            if ($env:AUDITOR_RESTART) { throw 'The launcher did not restore AUDITOR_RESTART.' }
        } finally {
            $global:LASTEXITCODE = $previousExitCode
            $env:AUDITOR_RESTART = $previousRestart
        }
    }
    Write-Host "Windows web launcher tests passed."
} finally {
    $env:WEB_ACCESS_TOKEN = $oldToken
    $env:WEB_PORT = $oldPort
    $resolved = [IO.Path]::GetFullPath($temp)
    $root = [IO.Path]::GetFullPath([IO.Path]::GetTempPath())
    if (-not $resolved.StartsWith($root) -or [IO.Path]::GetFileName($resolved) -notlike "seo-web-launcher-*") { throw "Unexpected cleanup directory." }
    Remove-Item -LiteralPath $resolved -Recurse -Force
}
