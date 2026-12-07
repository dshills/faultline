# Cached Key-Value Server

## Overview

A single server stores one value, 0 or 1, in a durable store; the
stored value starts at 0. To serve reads quickly the server keeps an
in-memory cache of the value. The cache is volatile: a crash erases it
and it comes back holding 0. The server also keeps a durable "warm"
flag recording that the cache has been loaded.

## Operations

A write changes the stored value to a new value and writes the same
value through to the cache.

A read on a server whose cache is not warm first loads the cache from
the durable store and marks it warm. A read on a warm server answers
from the cache.

On restart after a crash the server MUST reload the cache from the
durable store before serving any read.

## Guarantees

G1. Every read MUST return the value currently held by the durable
store; a read that returns any other value is a stale read.

## Failure Model

The server may crash and restart at any time; durable state survives a
crash and volatile state does not. A whole-system crash is equivalent
to a server crash. There is no network in this model.
