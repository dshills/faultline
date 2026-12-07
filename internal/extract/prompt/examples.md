# Worked examples

## Example 1

Documents:

```
SPEC.md
1: # Counter service
2: Two workers increment a shared counter stored in the database.
3: Each increment reads the counter, then writes the value plus one.
4: The counter must equal the number of completed increments.
```

IR:

```json
{
  "version": 1,
  "name": "counter",
  "globals": [
    {"name": "counter", "type": "int[0..4]", "durability": "durable", "refs": ["SPEC.md:2"]},
    {"name": "done", "type": "int[0..4]", "durability": "durable", "refs": ["SPEC.md:4"]}
  ],
  "actors": [
    {
      "name": "worker",
      "count": 2,
      "refs": ["SPEC.md:2"],
      "state": [
        {"name": "read", "type": "int[0..4]", "durability": "volatile"},
        {"name": "reading", "type": "bool", "durability": "volatile"}
      ]
    }
  ],
  "actions": [
    {"name": "Read", "actor": "worker", "guard": "!reading && counter < 4",
     "effect": "read = counter\nreading = true", "refs": ["SPEC.md:3"]},
    {"name": "Write", "actor": "worker", "guard": "reading && read < 4 && done < 4",
     "effect": "counter = read + 1\ndone = done + 1\nreading = false", "refs": ["SPEC.md:3"]}
  ],
  "invariants": [
    {"name": "CounterMatchesIncrements", "expr": "counter == done", "refs": ["SPEC.md:4"]}
  ],
  "assumptions": [
    {"text": "At most four increments are modeled.", "refs": ["SPEC.md:2"]}
  ]
}
```

## Example 2

Documents:

```
SPEC.md
1: # Mailbox
2: A client sends requests to a server over the network.
3: The server records each request id in its durable log and never records an id twice.
4: The network may drop or duplicate messages.
```

IR:

```json
{
  "version": 1,
  "name": "mailbox",
  "types": {"Id": "int[0..2]"},
  "actors": [
    {"name": "client", "count": 1, "refs": ["SPEC.md:2"],
     "state": [{"name": "next", "type": "Id", "durability": "volatile"}]},
    {"name": "server", "count": 1, "refs": ["SPEC.md:2"],
     "state": [{"name": "recorded", "type": "map<Id, int[0..2]>", "durability": "durable"}]}
  ],
  "channels": [
    {"name": "requests", "from": "client", "to": "server", "message": "Id",
     "capacity": 2, "ordering": "fifo", "refs": ["SPEC.md:2"]}
  ],
  "actions": [
    {"name": "Send", "actor": "client", "guard": "next < 2",
     "effect": "choose s in instances(server) { send(requests, s, next) }\nnext = next + 1", "refs": ["SPEC.md:2"]},
    {"name": "Record", "actor": "server", "receive": {"channel": "requests", "as": "id"},
     "guard": "recorded[id] < 2", "effect": "recorded[id] = recorded[id] + 1", "refs": ["SPEC.md:3"]}
  ],
  "invariants": [
    {"name": "NoDuplicateIds",
     "expr": "all(s in instances(server), all(id in Id, recorded@s[id] <= 1))",
     "refs": ["SPEC.md:3"]}
  ]
}
```

In example 2 the documents state the guarantee ("never records an id twice")
but no mechanism that enforces it, so `Record` does exactly what the text
describes and the guarantee becomes the invariant `NoDuplicateIds`. Faultline
then checks whether duplicated messages break it. Had the spec described a
deduplication step, that step would be modeled in the action. Note also that
an invariant reads actor state through a quantifier over `instances(...)`
and `x@inst`.

These examples illustrate the shape of the output; follow the reference below
for the exact syntax of every field.
