# Architecture

## Files

The Go core (`core/`) is the main implementation. The Node version (`node/`) uses the same wire format, and the two have been tested together in one mesh.

| Go (`core/internal/…`) | Node (`node/src/…`) | Role |
|---|---|---|
| `wire/wire.go` | `crypto.js` | Canonical JSON, Ed25519, X25519, HKDF, AES-256-GCM, multi-recipient sealing |
| `store/store.go` | `store.js` | Append-only JSONL log per author device, fsync on every write |
| `mesh/membership.go` | `membership.js` | Builds the list of accounts and devices from entries; `ShareMode` holds the carry rules |
| `mesh/transport.go` | `transport.js` | Encrypted, authenticated TCP channel |
| `mesh/discovery.go` | `discovery.js` | UDP broadcast on port 47470 |
| `mesh/node.go` | `node.js` | Accept/verify/forward, sync, presence, alerts, receipts, escalation |
| `mesh/view.go` | `node.js view()` | Read model for `/api/state` |
| `mesh/guard.go` | — | Notices: unread escalation, device watchdog, clock checks, flood control, webhook |
| `mesh/prune.go` | — | Replaces old expired alerts and their receipts with stubs |
| `mesh/alarm.go` | `alarm.js` | Built-in ringer (osascript/afplay/say, notify-send, `onAlert` hook) |
| `api/api.go` | `web.js` | Local API on 127.0.0.1, plus the kiosk page |
| `cmd/tenfour` | `bin/tenfour.js` | CLI |

The Mac app (`mac/Sources/Tenfour`) is only a client of the local API. `Core.swift` handles the API, the SSE stream and the launchd agent. `Alarm.swift` handles notifications, the corner pop-up, the red screen and away detection.

## Ringer modes

Each device has a setting for who makes noise when an alert arrives (`tenfour ringer …` or `--ringer`):

- `builtin`: the core rings by itself. Used on headless Macs and Linux.
- `app`: Tenfour.app rings. The core marks only `received`, and the app marks `shown` once it has actually alerted you. The core knows the app is alive while it holds `/api/events` open with `X-Tenfour-Client: app`. If no app has been connected for 60 s, the core switches to `builtin`, so an alert is never silent.
- `none`: relays only (for example a VPS).

## Local API

`GET /api/state`, `GET /api/events` (SSE), and `POST /api/send|receipt|invite|revoke`.
- It listens on 127.0.0.1 only and checks the Host header.
- POST requests need `X-Tenfour: 1`.
- Every response carries `X-Tenfour-Device`. The CLI and the app check it, so they never act on a different node that happens to use the same port.

## Data model

Each device has its **own append-only log**. An entry looks like this:

```
{ v, author, seq, prev, ts, type, audience, carry, expires, body, sig, id }
```

- `author` is the device id, `base64url(sha256(signing pubkey))[:22]`. It is self-certifying.
- `seq` counts 1, 2, 3, … per author, and `prev` is the id of the author's previous entry (a hash chain).
- `sig` is Ed25519 over the canonical JSON of everything except `sig` and `id`.
- `id` is the sha256 of the canonical JSON of everything except `id`.
- Seq 1 is always `genesis` (the founder) or `join`, and it carries the device's public keys. This lets anyone verify all of that author's later entries.

How duplicates and missing entries are handled: a device knows exactly what it has from each author by `(author, seq)`. Sync swaps "I have 1..N of each author" and sends only the gaps. A forged entry fails the signature check. Two different entries with the same `(author, seq)` (a fork) are rejected and logged. A missing seq is a visible gap that the next sync fills.

### Entry types

| type | body | notes |
|---|---|---|
| `genesis` | accountName, deviceName, keys | the network's founder; its id = network genesis id |
| `invite` | kind (device/account), role, accountName, tokenHash, expires | `account` invites need an admin |
| `join` | invite, token, deviceName, accountName, keys | always seq 1; valid if it is the first use of a live invite |
| `revoke` | device | by the same account or an admin |
| `alert` | sealed | encrypted `{author, title, message, priority, sentAt}` |
| `receipt` | alert, level | received, shown, read or 10-4; copies the alert's audience and carry |

**Membership is not stored anywhere**. Every device works it out by replaying the membership entries in `(ts, id)` order. It makes repeated passes, because a join can arrive before its invite. Every device runs the same rules on the same entries, so they all reach the same answer.

### Who gets what (`shareMode`)

1. Membership entries go to anyone in full. They are needed to verify everything else.
2. Unknown or removed peers get nothing else.
3. An alert with `carry: 'any'` goes to every member in full. Only the recipients can decrypt it.
4. An alert with `carry: 'audience'` (strict) goes in full only to devices whose account is in `audience`. Everyone else gets a **stub** `{author, seq, id, prev, withheld:true}`, which keeps the numbering gap-free but has no content.
5. A device holding stubs lists them in its `hello`. Any peer that has the full entry and may share it sends it, which upgrades the stub.

## Sync protocol

These messages travel inside the encrypted channel:

- `hello {reply, have:{author:contiguousSeq}, withheld:[[author,seq]]}`: the other side answers with `entries` for whatever is missing (filtered by `shareMode`). If `reply` is false, it also sends its own hello back.
- `entries {list}`: each entry is verified and stored, then forwarded to every other link right away (flooding, with duplicates dropped by `(author, seq)`).
- `presence {p}`: signed `{dev, ts, links, addrs}`, flooded and kept latest-only. Not stored in logs, so it doesn't grow forever.
- `ping` / `pong` keep the link alive. A link is dropped after 75 s of silence.

A device sends a fresh hello on every new link, every 60 s, and whenever membership changes.

## Transport

The channel is TCP. The handshake works like this:

1. The dialer sends `{v, net: HMAC(networkKey)[:16], eph, n}`.
2. The listener replies with `{eph, n}`.
3. Both sides derive the keys with `HKDF(X25519(eph, eph'), salt = networkKey, info = transcript)`.
4. Each side sends its device id, public key and a signature over the transcript, all encrypted.

Without the network key you can't derive the session keys. The signature proves which device is on the other end. Then every frame is AES-256-GCM with a counter nonce.

## Encryption of alerts

A random content key encrypts the payload once. For each recipient device, the content key is wrapped with `HKDF(X25519(ephemeral, device box key))`. The payload names its author, and the reader checks that against the signed entry, so nobody can re-post someone else's encrypted message as their own.

## Known limits / next steps

- Devices that join *after* an alert was sent can't read it. The keys are wrapped per device at send time.
- In carry-`any` mode, carriers can see which device ids an alert is for, and receipts are readable by anyone carrying them. Use strict mode if that matters.
- Presence `addrs` lists LAN IPs. Dialing them from another network just times out (5 s, retried every 60 s).
- Pruning is Go-only. Node peers keep everything, and may offer pruned entries back; Go nodes refuse them.
- Notices (watchdog, unread, clock) are per device and never synced. Two devices with the same webhook both call it.
- Clock offsets come from presence timestamps, so they include network delay (milliseconds on a LAN or tailnet).
- Two simultaneous links between the same pair of devices are resolved by keeping the link started by the smaller device id.
- iPad/iPhone: no app yet. With a free Apple account, an app has to be reinstalled from Xcode every 7 days, and it can't receive push notifications (those need the paid developer program).
