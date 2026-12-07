# Transfer Service Plan

## Phase 1 — Journal

Write the journal entry with the post-transfer balances in a single
durable write, then write bal_a, then bal_b, then clear the entry.

## Phase 2 — Recovery

On restart, if a journal entry is present, rewrite both balances from
it and clear it before serving any new transfer.
