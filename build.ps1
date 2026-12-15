# 交叉编译 dbping 到全部常见平台，产物在 dist/ 下，均为静态单文件，
# 并生成 SHA256SUMS.txt 校验和。用法（PowerShell）：.\build.ps1
$ErrorActionPreference = "Stop"
Set-Location $PSScriptRoot
New-Item -ItemType Directory -Force dist | Out-Null

function Build-Target($goos, $goarch, $out) {
    Write-Host "building $out"
    $env:GOOS = $goos
    $env:GOARCH = $goarch
    $env:CGO_ENABLED = "0"
    go build -trimpath -ldflags="-s -w" -o "dist/$out" .
    if ($LASTEXITCODE -ne 0) { throw "build failed: $out" }
}

Build-Target linux   amd64 dbping-linux-amd64
Build-Target linux   arm64 dbping-linux-arm64
Build-Target windows amd64 dbping-windows-amd64.exe
Build-Target windows arm64 dbping-windows-arm64.exe
Build-Target darwin  arm64 dbping-darwin-arm64
Build-Target darwin  amd64 dbping-darwin-amd64

Remove-Item Env:GOOS, Env:GOARCH, Env:CGO_ENABLED -ErrorAction SilentlyContinue

Get-ChildItem dist/dbping-* | ForEach-Object {
    $hash = (Get-FileHash $_.FullName -Algorithm SHA256).Hash.ToLower()
    "$hash  $($_.Name)"
} | Set-Content -Encoding ascii dist/SHA256SUMS.txt

Get-ChildItem dist | Format-Table Name, Length
