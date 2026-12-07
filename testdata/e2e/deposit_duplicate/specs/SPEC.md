# Deposit Service

## Overview

A client deposits money into an account held by a single server. The
account balance is stored durably on the server and starts at 0.

## Protocol

The client issues exactly one deposit of 1 unit. It records the deposit
as requested in a durable request log and sends a deposit message,
carrying the request id, to the server.

When the server receives a deposit message it credits the account by
the deposit amount.

The server MAY keep a durable set of request ids it has already applied.
A deposit whose request id is in that set MUST NOT be credited again.

## Guarantees

G1. Each requested deposit MUST be credited at most once: the balance
never exceeds the number of requested deposits.

G2. Once every deposit message has been processed, the balance equals
the number of requested deposits.

## Failure Model

The network provides at-least-once delivery: a message may be delivered
more than once, but is never lost. Message order is irrelevant because
there is a single request. The server may crash and restart; its
durable state survives. Clients do not crash. Instances fail
independently; a simultaneous crash of all instances is out of scope.
