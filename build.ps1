# Run from PowerShell on Windows. The installed server may stay running.
$ErrorActionPreference = 'Stop'
if ($env:OS -ne 'Windows_NT') { throw 'FastOps targets Windows only.' }
$priorOS, $priorArch, $priorCGO = $env:GOOS, $env:GOARCH, $env:CGO_ENABLED
Push-Location -LiteralPath $PSScriptRoot
try {
    $env:GOOS = 'windows'
    $env:CGO_ENABLED = '0'
    $checksums = foreach ($target in 'x64', 'arm64') {
        $env:GOARCH = if ($target -eq 'x64') { 'amd64' } else { 'arm64' }
        $folder = "dist/windows-$target"
        New-Item -ItemType Directory -Force -Path $folder | Out-Null
        $exe = "$folder/fastops.exe"
        go build -mod=readonly -trimpath -buildvcs=false -ldflags '-s -w' -o $exe .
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
    $checksums | Set-Content -LiteralPath 'dist/SHA256SUMS.txt' -Encoding ascii
    $checksums
} finally {
    $env:GOOS, $env:GOARCH, $env:CGO_ENABLED = $priorOS, $priorArch, $priorCGO
    Pop-Location
}
