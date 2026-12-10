# 0001: No server; each device keeps its own signed, append-only log

**Decided:** Every device is an equal node. Each one writes only to its own hash-chained log, and devices sync by swapping "I have 1..N from each author".

**Why:** The goal is to keep working with no internet and no upkeep, and to have no single device or server that everything depends on. Logs that only one device writes to never conflict, so no merge logic is needed. They also show exactly what is missing (gaps in seq), and syncing just fills the gaps. Duplicates can't happen because `(author, seq)` is unique, and a forged entry fails its signature.

**Rejected:**
- *A central relay (like Beacon's Cloudflare Worker):* one point of failure, and it needs the internet.
- *Flooding with an "already seen this id" check only:* a device that was offline can't tell what it missed.
- *CRDTs or a shared database:* more complicated than needed, because entries never change once written.
