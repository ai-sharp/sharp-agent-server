param(
    [string]$PublicHost = $env:SHARP_PUBLIC_HOST
)

$ErrorActionPreference = 'Stop'
$composeOptions = @()
$previousPublicHost = $env:SHARP_PUBLIC_HOST

if (-not (Get-Command docker -ErrorAction SilentlyContinue)) {
    if ($PublicHost -and $PublicHost -notmatch '^[A-Za-z0-9.-]+$') {
        throw 'Enter a hostname or IPv4 address without a scheme, port or path.'
    }
    $linuxScript = wsl --exec wslpath -a (Join-Path $PSScriptRoot 'keep-running.sh')
    if ($LASTEXITCODE -ne 0) { throw 'WSL is unavailable.' }
    $linuxScript = $linuxScript.Trim()
    $running = Get-CimInstance Win32_Process -Filter "Name='wsl.exe'" |
        Where-Object { $_.CommandLine -and $_.CommandLine.Contains($linuxScript) }
    if (-not $running) {
        $command = 'wsl.exe --exec sh "' + $linuxScript + '"'
        if ($PublicHost) { $command += ' ' + $PublicHost }
        $startup = New-CimInstance -ClassName Win32_ProcessStartup -ClientOnly -Property @{ ShowWindow = [uint16]0 }
        $result = Invoke-CimMethod -ClassName Win32_Process -MethodName Create -Arguments @{
            CommandLine = $command
            ProcessStartupInformation = $startup
        }
        if ($result.ReturnValue -ne 0) { throw "Could not start WSL server. Windows error $($result.ReturnValue)." }
    }
    $port = if ($env:SHARP_PORT) { $env:SHARP_PORT } else { '8080' }
    $origin = if ($PublicHost) { "https://$PublicHost" } else { "http://localhost:$port" }
    $deadline = [DateTime]::UtcNow.AddMinutes(5)
    while ([DateTime]::UtcNow -lt $deadline) {
        try {
            if ((Invoke-WebRequest -Uri "$origin/ready" -UseBasicParsing -TimeoutSec 5).StatusCode -eq 200) {
                Write-Output "Sharp Agent Desktop URL: $origin/api/v1"
                return
            }
        } catch { }
        Start-Sleep -Seconds 2
    }
    throw 'The server is unavailable from Windows. Check .agentai/logs/server.log in the server project.'
}

if ($PublicHost) {
    if ($PublicHost -notmatch '^[A-Za-z0-9.-]+$') {
        throw 'Enter a hostname or IPv4 address without a scheme, port or path.'
    }
    $env:SHARP_PUBLIC_HOST = $PublicHost
    $composeOptions = @('--profile', 'public')
    $url = "https://$PublicHost/api/v1"
}

Push-Location (Split-Path -Parent $PSScriptRoot)
try {
    docker compose @composeOptions up -d --build --wait --wait-timeout 3600
    if ($LASTEXITCODE -ne 0) { throw 'Docker Compose could not start Sharp Agent.' }
    if (-not $PublicHost) {
        $address = docker compose port app 8080
        if ($LASTEXITCODE -ne 0 -or $address -notmatch ':(\d+)$') { throw 'Docker Compose did not report the published port.' }
        $url = "http://localhost:$($Matches[1])/api/v1"
    }
    Write-Output "Sharp Agent Desktop URL: $url"
    Write-Output 'Sign in with email and password to register a new account.'
} finally {
    Pop-Location
    $env:SHARP_PUBLIC_HOST = $previousPublicHost
}
