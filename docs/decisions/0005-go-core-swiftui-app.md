# 0005: Go core and native SwiftUI Mac app (replaces 0002's Node choice)

**Decided:** The core is rewritten in Go: one static binary per OS, standard library only, wire-compatible with the Node version. On the Mac, the UI is a native SwiftUI menu-bar app that bundles the core, runs it under launchd, and does the alarming. The web page stays only as a kiosk page for browser-only devices (a Pi with Chromium on Pi OS Lite).

**Why:**
- **Installing:** every device gets a single file, with no Node or nvm to install or keep updated. One command cross-compiles for Mac, Pi (arm64 and armv7), Linux, VPS and Windows.
- **Reliability:** no runtime to update. The core is restarted by launchd/systemd. The Go standard library covers all the crypto needed (Ed25519, X25519, HKDF, AES-GCM).
- **Alarms need native code:** idle detection, waking the display, drawing over everything (the red screen), a floating pop-up, and proper notifications with actions. A browser tab can't do these reliably.
- Running the core separately from the app means alerts still relay and ring if the app quits. The core falls back to ringing itself after 60 s.

**Rejected:**
- *Keep Node, add a Swift app:* still needs Node on every Pi and VPS, and the Mac setup depended on the nvm path.
- *Everything in Swift:* poor on Windows and awkward on Linux and Pi.
- *An Electron or Tauri app:* heavy, and it still can't draw over the screen saver or a fullscreen app.

**Compatibility:** Same canonical JSON, keys, handshake and log files. A Go node reads a Node-written `~/.tenfour` folder as-is, and mixed meshes work (tested).
