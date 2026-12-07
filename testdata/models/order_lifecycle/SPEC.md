# Order Lifecycle

## Overview

The order service stores one order durably. Its status is one of
pending, paid, shipped or cancelled, and starts as pending. The order
also records whether its payment is currently captured (initially not).

## Payment

The payment gateway confirms payment of a pending order by sending a
confirmation message to the order service. On a confirmation for a
pending order the service sets the status to paid and captures the
payment; a confirmation for an order in any other status is ignored.

## Cancel and Retry

A customer may cancel a pending or paid order; cancelling refunds any
captured payment and sets the status to cancelled. A customer may retry
a cancelled order, which returns it to pending so that it can be paid
again.

## Shipping

The warehouse ships in two steps. It first picks a paid order, then
ships the picked order. The order MUST still be paid at the moment it is
shipped; if it is not, the warehouse abandons the pick.

## Guarantees

G1. An order MUST NOT be shipped unless its payment is captured: a
shipped order always has a captured payment.

## Failure Model

Confirmation messages may be lost or duplicated, but not reordered.
The warehouse may crash and restart, losing its pick. The order service
and the gateway do not crash, and a simultaneous crash of every process
is out of scope.
