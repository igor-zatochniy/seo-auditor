# Проходить шлях користувача: встановлює програму, відкриває її, оновлює поверх відкритої та видаляє.
param([Parameter(Mandatory)][string]$Installer)
$ErrorActionPreference = 'Stop'

$program = "$env:LOCALAPPDATA\Programs\SEO Auditor\SEO Auditor.exe"
$data = "$env:LOCALAPPDATA\SEO Auditor"
$registration = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Uninstall\SEO Auditor'
$shortcut = "$([Environment]::GetFolderPath('Programs'))\SEO Auditor.lnk"

function Assert([bool]$Condition, [string]$Message) {
    if ($Condition) { Write-Host "OK    $Message"; return }
    Get-ChildItem "$data\logs" -ErrorAction SilentlyContinue | ForEach-Object { Write-Host "--- $($_.Name)"; Get-Content $_ -Tail 40 }
    throw "FAIL  $Message"
}

function Run([string]$File, [string]$Arguments) {
    $process = Start-Process -FilePath $File -ArgumentList $Arguments -PassThru
    if (-not $process.WaitForExit(180000)) { throw "$File не завершився вчасно" }
    return $process.ExitCode
}

function Get-Processes { @(Get-Process 'SEO Auditor', 'postgres' -ErrorAction SilentlyContinue | Where-Object { $_.Path -like "$env:LOCALAPPDATA\Programs\SEO Auditor\*" }) }

# Відкриває програму й чекає, доки вона почне відповідати.
function Open-Program {
    $started = Get-Date
    Start-Process -FilePath $program
    while (((Get-Date) - $started).TotalSeconds -lt 150) {
        Start-Sleep -Milliseconds 500
        if (-not (Test-Path "$data\settings.json")) { continue }
        $settings = Get-Content "$data\settings.json" -Raw | ConvertFrom-Json
        if (-not $settings.web_port) { continue }
        $address = "http://127.0.0.1:$($settings.web_port)"
        try { if ((Invoke-WebRequest "$address/readyz" -UseBasicParsing -TimeoutSec 3).StatusCode -ne 200) { continue } } catch { continue }
        Write-Host "      готова за $([int]((Get-Date) - $started).TotalSeconds) с"
        return Invoke-RestMethod "$address/api/schema" -Headers @{ Authorization = "Bearer $($settings.access_token)" }
    }
    Assert $false 'програма відкрилася'
}

if (Test-Path $data) { throw "На цьому комп'ютері вже є дані SEO Auditor: $data" }

Assert ((Run $Installer '/S') -eq 0) 'інсталятор завершився без помилки'
Assert (Test-Path $program) 'програму скопійовано'
Assert (Test-Path $shortcut) 'ярлик є в меню «Пуск»'
Assert ((Get-ItemProperty $registration).DisplayName -eq 'SEO Auditor') 'програма є у списку встановлених'

$schema = Open-Program
Assert ($schema.max_urls -gt 0) 'застосунок відповідає'
Assert ($schema.rendering_available) 'браузер для JavaScript знайдено'
$secret = (Get-Content "$data\settings.json" -Raw | ConvertFrom-Json).fingerprint_key

Assert ((Run $Installer '/S') -eq 0) 'оновлення поверх відкритої програми завершилося без помилки'
Assert ((Get-Processes).Count -eq 0) 'перед оновленням програма й база закрилися'
$null = Open-Program
Assert ((Get-Content "$data\settings.json" -Raw | ConvertFrom-Json).fingerprint_key -eq $secret) 'дані пережили оновлення'

Assert ((Run "$env:LOCALAPPDATA\Programs\SEO Auditor\uninstall.exe" "/S _?=$env:LOCALAPPDATA\Programs\SEO Auditor") -eq 0) 'видалення завершилося без помилки'
Assert ((Get-Processes).Count -eq 0) 'після видалення нічого не працює'
Assert (-not (Test-Path $program)) 'програму видалено'
Assert (-not (Test-Path $shortcut)) 'ярлик видалено'
Assert (-not (Test-Path $registration)) 'програми немає у списку встановлених'
Assert (Test-Path "$data\database\PG_VERSION") 'аудити лишилися, бо користувач не просив їх видаляти'
Remove-Item $data -Recurse -Force
