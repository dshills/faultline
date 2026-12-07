# Account Transfer Service

## Overview

A single teller process moves money between two accounts, A and B, whose
balances are stored durably. The bank holds a fixed total of 2 units:
initially A holds 2 and B holds 0.

## Transfer

A transfer moves exactly 1 unit from A to B. It is permitted only while
A holds at least 1 unit. A transfer debits A and credits B; each balance
is a separate durable record, so updating both takes more than one
durable write.

The teller may record a transfer in a durable journal before touching
the balances. A journal entry holds the post-transfer balances of A and
B. While an entry is present the journaled balances are the committed
balances; the entry is removed once both balances have been written.

On restart the teller MUST complete any journaled transfer by writing
the journaled balances and then removing the entry.

## Guarantees

G1. Money is conserved: the committed balances MUST always sum to 2.
The committed balances are the journaled balances while a journal entry
is present, and the account balances otherwise.

## Failure Model

The teller may crash at any point, including between two durable
writes of one transfer; a crash loses nothing that was durably written.
There is a single process, so a whole-system crash is the same as a
teller crash. The teller does not communicate over a network.
