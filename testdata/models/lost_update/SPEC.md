# Shared Counter Service

## Overview

A counter is stored in a shared durable database. Two servers
each accept exactly one "increment" request and apply it to the counter.

## Increment Protocol

An increment is performed as two separate steps. In the read step the
server reads the current counter value into its local memory. In the
write step the server stores a new counter value computed from the value
it read.

The database supports a conditional write: the write is applied only if
the counter still holds a given expected value; otherwise it is rejected.

A server whose conditional write is rejected MUST discard the value it
read and restart the increment from the read step.

## Guarantees

G1. The counter MUST always equal the number of increments that have
completed. No completed increment may be lost.

G2. Each server completes at most one increment.

## Failure Model

Servers do not crash, and there is no message passing between servers;
the only concurrency is the interleaving of read and write steps of
different servers. Crash recovery is out of scope for this service.
