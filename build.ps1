# Run from PowerShell on Windows. The installed server may stay running.
param(
    [ValidateSet('x64', 'arm64', 'both')]
    [string]$Architecture = 'both',
    [ValidatePattern('^[^\s]+$')]
    [string]$Version = 'dev'
)

$ErrorActionPreference = 'Stop'
if ([Environment]::OSVersion.Platform -ne [PlatformID]::Win32NT) { throw 'FastOps targets Windows only.' }
$priorOS, $priorArch, $priorCGO = $env:GOOS, $env:GOARCH, $env:CGO_ENABLED
Push-Location -LiteralPath $PSScriptRoot
try {
    $env:GOOS = 'windows'
    $env:CGO_ENABLED = '0'
    $targets = if ($Architecture -eq 'both') { 'x64', 'arm64' } else { $Architecture }
    $checksums = foreach ($target in $targets) {
        $env:GOARCH = if ($target -eq 'x64') { 'amd64' } else { 'arm64' }
        $folder = "dist/windows-$target"
        New-Item -ItemType Directory -Force -Path $folder | Out-Null
        $exe = "$folder/fastops.exe"
        go build -mod=readonly -trimpath -buildvcs=false -ldflags "-s -w -X main.version=$Version" -o $exe .
        if ($LASTEXITCODE -ne 0) { throw "Build failed for $target" }
        $binary = [System.IO.File]::ReadAllBytes((Resolve-Path -LiteralPath $exe).Path)
        $pe = [BitConverter]::ToInt32($binary, 60)
        $machine = [BitConverter]::ToUInt16($binary, $pe + 4)
        $expected = if ($target -eq 'x64') { 0x8664 } else { 0xaa64 }
        if ($machine -ne $expected) { throw "Unexpected PE architecture for $target" }
        $name = "fastops-windows-$target.zip"
        Compress-Archive -LiteralPath $exe, 'README.md', 'README.ru.md', 'THIRD-PARTY-NOTICES.txt' -DestinationPath "dist/$name" -Force
        $hash = (Get-FileHash -LiteralPath "dist/$name" -Algorithm SHA256).Hash.ToLowerInvariant()
        "$hash  $name"
    }
    $manifest = if ($Architecture -eq 'both') { 'SHA256SUMS.txt' } else { "SHA256SUMS-$Architecture.txt" }
    $checksums | Set-Content -LiteralPath "dist/$manifest" -Encoding ascii
    $checksums
} finally {
    $env:GOOS, $env:GOARCH, $env:CGO_ENABLED = $priorOS, $priorArch, $priorCGO
    Pop-Location
}
