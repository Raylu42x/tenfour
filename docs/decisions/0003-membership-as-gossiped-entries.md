# 0003: Membership spreads as signed entries, using one-use invite codes

**Decided:** Accounts and devices are added with `invite` and `join` entries and removed with `revoke` entries. Every device works out the member list from these entries. An invite code holds the network key, a one-time token, and some addresses to dial first.

**Why:** Adding an account shouldn't mean visiting every device. The new device only has to reach *one* member, and its `join` spreads from there. The token only works once, and the first use in `(ts, id)` order wins, so a leaked code can't add a second device. Codes work in one direction: the new device never has to send anything back to the inviter before joining.

**Rejected:**
- *An account master key that signs each device:* it needs a round trip, or the master key has to be copied between devices.
- *A central member list:* that would bring back the single server.
