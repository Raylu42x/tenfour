# 0004: Strict alerts send stubs to other accounts' devices

**Decided:** An alert can be `carry: 'audience'`. Devices outside the audience accounts get only a stub (author, seq, id), never the encrypted content. Receipts for it follow the same rule.

**Why:** Some alerts shouldn't even pass through another person's devices in encrypted form. The stub keeps seq numbers gap-free, so sync doesn't keep asking for that entry. Devices list the stubs they hold in their `hello`, so the full entry is sent as soon as an allowed path exists.

**Tradeoff:** A strict alert only arrives if a chain of allowed devices connects the sender and the recipient. Non-strict alerts (the default) are still end-to-end encrypted, but any member can carry them.
