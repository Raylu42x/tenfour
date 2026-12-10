# tenfour

An alert system with no central server. Messages go straight from one device to another, so it keeps working with no internet. Everything is end-to-end encrypted, and every "got it" reply spreads to every device too.

Every device runs the same **core**: one Go binary with no dependencies. It stores and passes along everything it is allowed to carry, and it raises an alarm when an alert is for it. Devices find each other on the same network automatically. They also connect over Tailscale, through a relay on a VPS or NAS, or through any device that carries alerts from one network to another.

| Folder | What |
|---|---|
| `core/` | The Go core and CLI (`tenfour`). Runs on Mac, Linux, Raspberry Pi and Windows. |
| `mac/` | **Tenfour.app**: a native SwiftUI menu-bar app with the core bundled inside |
| `node/` | The original Node.js version. Wire-compatible, kept for reference and interop tests |
| `docs/` | Architecture and decision records |

## Status

This is a personal project, built for personal use. It works for that, but it has not been audited, the wire format may change, and there is no support. Do not rely on it as your only way to get safety-critical alerts.

## Building and testing

Requirements: Go 1.24+ for the core; macOS 14+ with Xcode command-line tools (Swift 5.10) for the Mac app; Node 20+ only for the old Node version.

```bash
cd core && go test ./...  # run the core tests
core/build-all.sh         # cross-compile the core into core/dist/
mac/build-app.sh          # build the Mac app (add --no-install to skip copying to ~/Applications)
```

`mac/build-app.sh` signs with an Apple Development identity if one is in your keychain, otherwise ad-hoc. Change `CFBundleIdentifier` in that script to your own reverse-DNS id.

## Mac

```bash
mac/build-app.sh          # builds and installs ~/Applications/Tenfour.app
```

Open it once. It creates or joins a network, keeps the core running under launchd, and starts at login. It sits in the menu bar.

How alarms work (the app handles them; the core takes over if the app isn't running for a minute):

| Priority | At the Mac | Away (no input for 2 min, adjustable) |
|---|---|---|
| low | menu bar count | same |
| normal | notification | notification |
| high | notification + sound, repeats every 2 min | **screen tints red**: "N urgent messages, click to read" |
| critical | corner pop-up + sound every 20 s until read | **red screen** + sound every 20 s |

The app wakes a sleeping display or screen saver. On the lock screen you only get sound and a notification, because macOS doesn't allow drawing over it.

## Other devices (Pi, VPS, NAS, Windows)

```bash
core/build-all.sh         # → core/dist/tenfour-<os>-<arch>
```

Copy the right file to the device, then:

```bash
./tenfour join '<code>' --device kitchen-pi        # code from the app: People → Invite
./tenfour peer add 100.x.y.z:47474                 # optional: a Tailscale IP to always try
./tenfour public-addr vps.example.com:47474        # on a relay that others can reach
sudo ./tenfour install                             # systemd service (Linux) / launchd (Mac)
```

Windows: `tenfour install` registers a logon task that runs the windowless `tenfourd.exe` (keep it next to `tenfour.exe`). Alerts show as Windows notifications with beeps for high and critical. A Linux device with no screen rings using `notify-send`, or with `tenfour on-alert 'CMD'`. A Pi with only Chromium can open `http://127.0.0.1:47480` in kiosk mode for the built-in page.

## CLI

```bash
tenfour send "Smoke alarm" "kitchen" -p critical
tenfour send "Pick up" "at 5" --to mom --strict
tenfour status
tenfour card                                   # make the code card
tenfour invite [--account NAME [--admin|--relay]]
tenfour remove DEVICE-ID
tenfour invite --account emergency --sender     # then, on the VPS:
tenfour emergency setup '<code>' && sudo tailscale funnel --bg 47481
tenfour ringer builtin|app|none
tenfour webhook https://ntfy.sh/your-topic      # also send notices here (titles stay private unless --text)
tenfour watch rpi,vps                           # report these when offline (default: Linux devices)
```

## Ideas

| | |
|---|---|
| **Receipts** | Each device reports received, then shown, then **read**, then **10-4**. Receipts spread everywhere, so every device knows who got what. |
| **Recipients** | `--to` limits who can decrypt. Other devices still carry the alert, but can't read it. |
| **Code card** | `tenfour card` (or People → Make code card): 12 one-time codes on paper, stored on no device. After that, every invite and removal needs one code, so a stolen or hacked device can't add or remove anyone. A new card needs 3 codes. |
| **Emergency link** | A secret web page (on the VPS, through Tailscale Funnel) for sending alerts from any phone or browser: unlock key, 5-minute countdown, big Terminate button, limited messages. See docs/decisions/0007. |
| **Relay role** | `tenfour invite --account relay --relay`: that account's devices carry and store alerts but are never given keys, even for "everyone" alerts, and anything they write except presence is ignored. Use it for a VPS. |
| **Strict** | Other accounts' devices never get the content, only a placeholder. |
| **Membership** | Join and remove entries are signed and spread like everything else. They only need to reach one device. |
| **Join markers** | The alert list shows "mom joined — alerts below this line were never sent to them". |
| **On the network** | Every device: online or offline, and how it's reachable (directly over Wi-Fi, Tailscale or internet, or "via vps → mac"), plus its system and tenfour version. |
| **Guards** | Nobody has read a critical alert after 5 min (high: 15 min)? The sender is told. A Pi or VPS silent for 30 min? You get "rpi is offline", then "rpi is back". Clocks that disagree are flagged. More than 6 alarms a minute become one "N more alerts". Each device sends at most 20 alerts a minute. Optional webhook (ntfy format) for all of these. See docs/decisions/0008. |
| **Pruning** | Expired alerts shrink to small stubs after 7 days (high and critical: 90 days), and sooner if the log passes 50 MB. Membership is never pruned. |
| **Network map** | Shows devices and their links (same network, Tailscale or internet), and how far a selected alert got. |

Tests: `cd core && go test -race ./...` (plus `cd node && npm test` for the Node version).

## Security notes

- The design is in [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) and [docs/decisions/](docs/decisions/). Known limits are listed at the end of the architecture doc.
- Crypto is Ed25519, X25519, HKDF and AES-256-GCM from the Go standard library (and Node's built-in crypto). No custom primitives, but the protocol around them is home-made and unreviewed.
- Invite codes contain the network key. Treat them, the code card, the emergency unlock key and the `~/.tenfour` folder as secrets. Never commit them.
- If you find a problem, please open an issue (without exploit details for anything serious) or contact the owner through GitHub.

## License

MIT. See [LICENSE](LICENSE).
