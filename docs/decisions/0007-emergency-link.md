# 0007: Emergency link (Beacon replacement)

**Decided:** A node, normally the VPS, can host one extra identity: an `emergency` device in an account with the new role `sender`. That role can send alerts and is never a recipient. Its signing key is stored only encrypted, with AES-GCM under PBKDF2(unlock key), in `emergency.json`. A page at `/e/<random 24-char path>/` on 127.0.0.1:47481 is published with Tailscale Funnel (public HTTPS on the machine's ts.net name).

On the page you type the unlock key. That opens a session of a few minutes (default 5) with a countdown, a big **Terminate session** button, and a cap on alerts per session (default 5). Ending the session, or the timer running out, wipes the key from memory.

**Why:** you need to raise an alarm from a phone or a borrowed computer with no tenfour on it. It still has to be safe if the VPS is hacked: without the unlock key, the VPS can't send anything.

**Guessing:** the path is random and everything else is a 404. 5 wrong keys lock the page for 15 minutes, doubling each time, up to about 16 hours. The key is required to be 10+ characters, because a stolen `emergency.json` could be attacked offline. Use a long one.

**Rejected:**
- *Run the page on the Mac or a Pi:* they aren't always on or reachable from outside.
- *Let the relay device itself send:* that would undo "a hacked VPS can't send".
- *A separate public server with its own domain:* more to maintain. Funnel is a setting on Tailscale, which is already in use.

**Limit:** if Tailscale's service or the VPS is down, the link is down. The devices still alert each other directly.
