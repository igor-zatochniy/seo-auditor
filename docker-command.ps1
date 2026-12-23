# Windows PowerShell 5.1 за ErrorActionPreference=Stop перетворює stderr нативної
# команди на фатальну помилку, коли вивід скрипта перенаправлено або його запускає
# інший процес. Docker пише туди звичайний прогрес, тому результат визначає лише
# $LASTEXITCODE.
function Invoke-DockerCommand {
    $ErrorActionPreference = 'Continue'
    & docker @args
}
