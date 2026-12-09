# NETCONF target

Implements the `Target`/`Driver` interfaces (see `pkg/datastore/target/`) for southbound NETCONF devices, translating `sdcpb` get/set requests into NETCONF RPCs (`get-config`, `lock`, `edit-config`, `commit`, `discard-changes`, `unlock`) and back.

## Language

**Transport error**:
A failure of the underlying connection to the device *during* an in-flight RPC (e.g. the device restarts mid-`edit-config`) — detected by `isTransportError` — as opposed to a semantic/validation error the device itself returned (e.g. a rejected `edit-config`). Transport errors retire the active session immediately, start a background `reconnect`, and wrap the error in `ErrNotConnected`.

**RPC error**:
An `<rpc-error>` in a reply whose `error-severity` is anything but `warning`, in any namespace prefix and at any depth except inside the reply's `<data>`, which is device content returned by `get`/`get-config`. Every `Driver` method fails on one, the same way; warning-only replies succeed and `Set` returns their warnings (from `edit-config` and `commit`) in `SetDataResponse.Warnings`. Candidate writes run inside `lock`/`unlock`: an RPC error from `edit-config` or `commit` triggers `discard-changes` followed by `unlock`, and if either `discard-changes` or `unlock` fails the poisoned session is retired and reconnected in the background while preserving the primary `Set` outcome.

**Lock-held error** (`ErrLockHeld`, defined in `pkg/datastore/target/netconf/types`):
A `<lock>` `<rpc-error>` carrying `error-info/session-id`, indicating another NETCONF session or non-NETCONF management entity holds the target datastore lock. `ncTarget` retries the `<lock>` with jittered backoff for a bounded budget (a few seconds, cut short by the request context) and never issues `discard-changes` for it; once the budget is spent the `Set` fails with `ErrLockHeld`, which wraps the target-level `ErrDeviceLocked` (`pkg/datastore/target/types`) and reaches gRPC callers as `Aborted`. A `<lock>` failure without `ErrLockHeld` (dirty unlocked candidate) triggers a single `discard-changes` and lock retry.

**Own-session lock** (`ErrLockHeldBySelf`, defined in `pkg/datastore/target/netconf/types`):
A lock-held error whose `session-id` is this session's own id from the `<hello>`. The session holds a lock it believes released, so waiting never resolves it: `ncTarget` retires the session, whose close releases the lock and discards its uncommitted changes, and fails the `Set` with `ErrNotConnected`.

**Session concurrency**:
One `Driver` session carries at most one RPC at a time. The scrapligo driver serializes RPCs internally because scrapligo assigns message-ids and writes frames without synchronization; concurrent RPCs on one session would otherwise share message-ids and receive each other's replies. `Close` is not serialized so it can interrupt an RPC blocked on a dead peer.

**Capabilities-changed error** (`ErrCapabilitiesChanged`, defined in `pkg/datastore/target/netconf/types`):
A device-returned `<rpc-error>` carrying `error-severity=error`, `error-tag=resource-denied`, and `error-app-tag=capabilities-changed`, raised when out-of-band changes alter the device's advertised capability set after the initial `<hello>` exchange and the existing NETCONF session can no longer serve RPCs. Unlike validation RPC errors, `ncTarget` retires the stale session immediately, wraps the failure in `ErrNotConnected`, and schedules a fresh session with a cooldown (`defaultCapabilitiesReconnectCooldown`) between capabilities-triggered dials so a misbehaving peer cannot induce a tight reconnect loop.

**ErrNotConnected** (defined in `pkg/datastore/target/types`, not this package):
Within this context, `ErrNotConnected` is deliberately reused across three scenarios under one sentinel: a **pre-flight** check (the target is not connected when a request starts, via `Status().Err()`), a **mid-flight** transport error (the connection dropped during an in-progress RPC, via `isTransportError`), and a **capabilities-changed** session retirement (`ErrCapabilitiesChanged`). All three are wrapped the same way so `translateInternalToGrpcError` maps them to `codes.Unavailable` and upstream retry logic treats them identically — this is an intentional unification, not an accidental conflation of distinct states.
