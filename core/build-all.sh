#!/bin/sh
# Builds the tenfour core for every device type into core/dist/.
# Each file is the whole program: copy it to the device and run it.
set -eu
cd "$(dirname "$0")"
VERSION=$(git describe --always --dirty 2>/dev/null || echo dev)
mkdir -p dist
build() { # os arch [arm-version] name
  echo "• $4"
  GOOS=$1 GOARCH=$2 GOARM=${3:-} CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o "dist/$4" ./cmd/tenfour
}
build darwin arm64 "" tenfour-mac-arm64
build darwin amd64 "" tenfour-mac-intel
build linux arm64 "" tenfour-linux-arm64      # Raspberry Pi OS 64-bit, ARM VPS
build linux arm 7 tenfour-linux-armv7         # Raspberry Pi OS 32-bit
build linux amd64 "" tenfour-linux-amd64      # most VPSes, NAS (x86)
build windows amd64 "" tenfour-windows-amd64.exe
echo "• tenfourd-windows-amd64.exe (no console window, used at startup)"
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -H=windowsgui -X main.version=$VERSION" -o dist/tenfourd-windows-amd64.exe ./cmd/tenfour
ls -lh dist
