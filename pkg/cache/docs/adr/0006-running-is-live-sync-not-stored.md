# Running is served from live `syncTree`, not read back from cache

**Status:** accepted

**Supersedes in part:** [ADR 0001](0001-config-server-backed-cache-client.md) (removes `InstanceRunningGet`/`RunningGet` and `ConfigServerCache`'s in-memory `running` map; records that `replaceIntent` reads `syncTree`).

Running is the datastore's live view of on-device configuration: last observed by target sync and updated optimistically on accepted pushes until the next sync corrects it. Nothing in production reads Running back from `pkg/cache` — `GetIntent` and `replaceIntent` read the live in-memory `syncTree`, cold-start recovery replays last-applied intents against a connected device (`RecoverConfigs`), and `sdc-lite` does not import `pkg/cache`.

We remove `InstanceRunningGet`/`RunningGet` and `ConfigServerCache`'s in-memory `running` map, keep `InstanceRunningModify`/`RunningModify` as a write-only persistence seam renamed to `RunningPersister` (leaving `RunningStore` exclusively for `pkg/datastore/target/types.RunningStore`), and unify sync and transaction updates behind one copy-then-swap Running projection module in `pkg/datastore`.

## Considered options

- **Keep `RunningGet` for disconnected reads or cold-start bring-up.** Rejected: recovery requires a connected device anyway, and serving disconnected running reads is not a current requirement; a future per-target running resource in config-server can introduce its own read path if needed.
- **Drop `RunningModify` as well.** Rejected: keeping the narrow write-only `RunningPersister` seam preserves the hook for writing running to a future dedicated per-target resource in config-server without keeping dead read machinery.
- **Keep sync mutating `syncTree` in place while transactions copy-then-swap.** Rejected: unifying both paths on copy-then-swap eliminates partial-mutation states on error and keeps one Running policy (measure `DeepCopy` cost under `syncTreeMutex` on large trees before optimizing).

## Consequences

- `pkg/cache.Client` and `CacheClientBound` drop `InstanceRunningGet`/`RunningGet`. `ConfigServerCache` keeps a per-instance registry for lifecycle (`initCache` and `Delete` depend on `InstanceExists`/`InstanceCreate`/`InstanceDelete`), drops its running payload, and makes `InstanceRunningModify` an existence check that discards the intent.
- `pkg/cache.RunningStore` / `BoundRunningStore` rename to `RunningPersister` / `BoundRunningPersister`, resolving the name collision with `pkg/datastore/target/types.RunningStore`.
- Sync commits now persist running through `RunningPersister`. Previously only transactions wrote it. Under `Cache.Type: local` this adds one full running-intent disk write per sync commit.
- Sync mutates a copy and swaps it in only after the persist succeeds. A failing sync leaves `syncTree` unchanged; previously it could be left partially mutated.
- Writers (sync and transactions) are serialized by `runningWriteMutex`. `syncTreeMutex` is held as a reader only for the copy and as a writer only for the swap, so the export, marshal, and persist never block `GetIntent` or other readers.
- Each sync commit now makes two full `DeepCopy`s of `syncTree`: one for the mutation and one for the revert copy. Cost is not yet measured on large trees.
- Northbound Running reads (`GetIntent` and any future config-server subresource) continue to be served by `Datastore` from `syncTree`.
