# 0006: Code card signs every membership change

**Decided:** A network can have a *code card*: 12 random one-time codes (10 Crockford base32 characters, about 50 bits each) kept on paper and stored on no device. Each code is stretched (PBKDF2-SHA256, 600k, salted per network, card and position) into an Ed25519 key. An `admincard` entry publishes only the 12 public keys. Once a card exists:

- An invite or a removal counts only if it carries a signature from an **unused** code of the **current** card. Each code works once: the first entry to use it, in (ts, id) order, spends it.
- Any member device, including the relay VPS, may make an invite or removal *if* it is card-signed. A card-signed device invite may name another account (`for`).
- A new card needs 3 unused codes from the old one. Signatures from an old card stop counting.
- Devices that were members when a card was made are listed in it (`keep`) and stay. Everyone else needs a card-signed invite, whatever the entry's timestamp says.
- The first card is made on the device that created the network.

Relay-role devices: their alerts, receipts, and unsigned invites and removals are ignored everywhere.

**Why:** every device holds the network key and its own signing key, so a stolen laptop or hacked VPS could add devices. With the card, it can't add or remove anyone.

**Why a card instead of a passphrase** (built first, replaced before it was used): a code seen by a keylogger or over a shoulder is already spent, while a passphrase seen once works forever. Random codes also can't be weak. And it doesn't depend on remembering anything.

**Rejected:**
- *Encrypt the network key on each device:* every reboot would need someone to type a key, which breaks unattended Pis and the VPS.
- *Keep the admin key on the Mac:* the Mac can be stolen.
- *Two cards:* more to keep track of, no real gain.

**Costs:** a lost card (or all codes used) means nobody can be added or removed again; make a new card while 3 codes remain. Expect one code per invite: 12 codes, 3 needed to renew, so 9 invites or removals per card. The Node version (`node/`) does not enforce any of this.
