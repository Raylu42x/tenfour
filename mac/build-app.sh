#!/bin/sh
# Builds Tenfour.app (SwiftUI app + Go core inside) and installs it to
# ~/Applications. Usage: mac/build-app.sh [--no-install]
set -eu
cd "$(dirname "$0")"
ROOT=$(cd .. && pwd)
OUT="$PWD/build/Tenfour.app"
VERSION=$(git -C "$ROOT" describe --always --dirty 2>/dev/null || echo dev)

echo "• building Go core (universal)"
( cd "$ROOT/core"
  GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o "$ROOT/mac/build/tenfour-arm64" ./cmd/tenfour
  GOOS=darwin GOARCH=amd64 go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o "$ROOT/mac/build/tenfour-amd64" ./cmd/tenfour )
lipo -create -output build/tenfour build/tenfour-arm64 build/tenfour-amd64

echo "• building Swift app"
swift build -c release --arch arm64 --arch x86_64 >/dev/null
BIN=$(swift build -c release --arch arm64 --arch x86_64 --show-bin-path)/Tenfour

rm -rf "$OUT"
mkdir -p "$OUT/Contents/MacOS" "$OUT/Contents/Resources"
cp "$BIN" "$OUT/Contents/MacOS/Tenfour"
cp build/tenfour "$OUT/Contents/Resources/tenfour"
cat > "$OUT/Contents/Info.plist" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>CFBundleIdentifier</key><string>com.raylu42x.tenfour</string>
  <key>CFBundleName</key><string>tenfour</string>
  <key>CFBundleDisplayName</key><string>tenfour</string>
  <key>CFBundleExecutable</key><string>Tenfour</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>CFBundleShortVersionString</key><string>0.2</string>
  <key>CFBundleVersion</key><string>$VERSION</string>
  <key>LSMinimumSystemVersion</key><string>14.0</string>
  <key>LSUIElement</key><true/>
  <key>NSLocalNetworkUsageDescription</key><string>tenfour finds your other devices on this network so alerts work without the internet.</string>
</dict></plist>
EOF

# Sign with your Apple Development identity if Xcode has one, else ad-hoc.
IDENT=$(security find-identity -v -p codesigning 2>/dev/null | awk -F'"' '/Apple Development/{print $2; exit}')
codesign --force --options runtime --sign "${IDENT:--}" "$OUT/Contents/Resources/tenfour"
codesign --force --options runtime --sign "${IDENT:--}" "$OUT"
echo "• signed with: ${IDENT:-ad-hoc}"

if [ "${1:-}" != "--no-install" ]; then
  mkdir -p "$HOME/Applications"
  pkill -x Tenfour 2>/dev/null || true
  rm -rf "$HOME/Applications/Tenfour.app"
  cp -R "$OUT" "$HOME/Applications/Tenfour.app"
  echo "• installed to ~/Applications/Tenfour.app"
  # Restart the core so it runs the new binary (no-op if not installed yet).
  launchctl kickstart -k "gui/$(id -u)/com.tenfour.node" 2>/dev/null && echo "• restarted core" || true
fi
