# Leader-Served Register

## Overview

Two nodes replicate a register through a durable coordination service.
The service holds the current epoch number, starting at 0, and the
index of the latest committed write, starting at 0. At most one write
is committed in this model and at most two elections take place.

## Leadership

A node that is not a leader may become leader: it increments the epoch,
remembers the new epoch as its leader epoch, and loads the latest
committed index into its local view. A leader whose epoch is no longer
the current epoch is stale. A node forgets its leadership when it
crashes.

## Writes

A leader commits a write by incrementing the committed index and
updating its local view. The coordination service MUST reject a write
from a stale leader, and the stale leader then steps down.

## Reads

A client sends a read request to a node of its choice and records the
committed index at that moment as its read floor. A leader answers from
its local view. A non-leader answers with a redirect, after which the
client may retry. Before answering, a leader MUST confirm that its epoch
is still current; a stale leader steps down and redirects.

## Guarantees

G1. Reads are linearizable: a read MUST return a value at least as new
as the read floor, i.e. every write committed before the read was sent.

## Failure Model

Nodes may crash and restart; a restarted node is a follower. The
network between clients and nodes is reliable: messages are neither
lost, duplicated, nor reordered. Clients do not crash, and a
simultaneous crash of all nodes is out of scope.
