# 0002: Plain Node.js with zero npm dependencies (superseded by 0005)

**Decided:** Plain JavaScript on Node 20+. It uses only built-in modules (crypto, net, dgram, http, fs). No build step and no npm packages.

**Why:** The requirement is "reliable without maintenance for long times". The other repos keep needing `deps-fix-npm-audit` branches, and zero dependencies removes that whole category of work. Node's built-in crypto module covers Ed25519, X25519, HKDF and AES-GCM. Node was already installed, and the Beacon daemon already uses it.

**Rejected:**
- *Go (single static binary):* attractive, but it isn't installed here. It's worth looking at again if a no-install binary for a Pi or VPS becomes important.
- *libp2p, or mDNS and SQLite libraries:* each one adds dependencies that need updates. UDP broadcast plus JSONL files are enough at personal scale.
