#!/usr/bin/env bash
# 交叉编译 dbping 到全部常见平台，产物在 dist/ 下，均为静态单文件，
# 并生成 SHA256SUMS.txt 校验和。用法：./build.sh
set -euo pipefail
cd "$(dirname "$0")"
mkdir -p dist

build() {
  local goos=$1 goarch=$2 out=$3
  echo "building $out"
  GOOS=$goos GOARCH=$goarch CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o "dist/$out" .
}

build linux   amd64 dbping-linux-amd64
build linux   arm64 dbping-linux-arm64
build windows amd64 dbping-windows-amd64.exe
build windows arm64 dbping-windows-arm64.exe
build darwin  arm64 dbping-darwin-arm64
build darwin  amd64 dbping-darwin-amd64

cd dist
if command -v sha256sum >/dev/null 2>&1; then
  sha256sum dbping-* > SHA256SUMS.txt
elif command -v shasum >/dev/null 2>&1; then
  shasum -a 256 dbping-* > SHA256SUMS.txt
fi
ls -lh
