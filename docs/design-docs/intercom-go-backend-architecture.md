# Architecture Design: intercom-go Backend

> **Revision 2 — 2026-09-04. GOVERNING.**
>
> This revision **supersedes revision 1** ("Architecture Design: Copilot Remote
> Multiplexer (Backend)"), which specified `coder/acp-go-sdk`, an
> application-owned ACP broker over TCP, a headless Copilot CLI managed by this
> process, and an iOS remote client. **All four of those are retired.**
> Revision 1 is preserved verbatim in git history at commit `2a54791`.
>
> Governing decision:
> [`docs/decisions/2026-09-04-intercom-go-architecture-correction-copilot-sdk-deliberation.md`](../decisions/2026-09-04-intercom-go-architecture-correction-copilot-sdk-deliberation.md).
> Where this document and any earlier artifact disagree, the governing
> decision wins.

## 0. What changed from revision 1

| Revision 1 (retired) | Revision 2 (governing) |
|---|---|
| `coder/acp-go-sdk` as the protocol contract | Official `github.com/github/copilot-sdk/go`, pinned `v1.0.11` |
| Application-owned **ACP broker goroutine** holding a TCP connection to the CLI | **No broker.** The SDK owns client/session lifecycle and its own transport |
| Application manages a **headless Copilot CLI** | The **SDK** spawns and manages the Copilot CLI; intercom-go never does |
| Two ports allocated (ACP + WS) | **One** port allocated (HTTP/WS). The SDK's transport is not an externally allocated port |
| **iOS** remote client | **SPA** remote client (framework out of scope) |
| `gorilla/websocket` | WebSocket library choice deferred to implementation; note the SDK already depends on `coder/websocket` |
| In-memory `SessionState` is the system of record | Backend projection is a **cache**; the SDK runtime is the durable event source |
| Slack as an operator surface | **Slack fully retired** |
| Go 1.21+ | **Go 1.24+** (SDK floor) |

---

## 1. System Overview

intercom-go is a per-workspace backend that brokers a GitHub Copilot agent
session between **two co-equal operator surfaces**: a local Bubble Tea
terminal application and a remote SPA reached over a Microsoft Dev Tunnel.

The backend holds the **canonical session state**. Both surfaces are views
onto it. Neither surface talks to the agent directly.

### 1.1 The two boundaries (do not conflate them)

```text
+==========================================================================+
|  APPLICATION BOUNDARY - designed, owned, and tested by intercom-go       |
|                                                                          |
|   Bubble Tea TUI --+                                                     |
|   (local)          |                                                     |
|                    +--> OperatorGateway --> Canonical SessionState       |
|   SPA -------------+    . event envelopes    (single source of truth     |
|    ^                    . hydrate/reconnect   for both surfaces)         |
|    |                    . first-responder               |                |
|  WebSocket              . backpressure                  |                |
|    ^                                                    v                |
|  HTTP/WS listener                              Agent adapter (ACL)       |
|    ^                                           copilot.Client / Session  |
|  Microsoft Dev Tunnels                                  |                |
+=========================================================+================+
                                                          |
   ---------------------  SDK BOUNDARY  -------------------+----------------
                                                           v
        SDK-INTERNAL - NOT owned, NOT re-implemented, NOT depended upon
              JSON-RPC (stdio / TCP)  -->  Copilot CLI (server mode)
```

**Normative statement.** The GitHub Copilot SDK internally communicates with
and manages a Copilot CLI server over JSON-RPC. That is an **SDK
implementation detail**. intercom-go:

* does **not** implement an ACP broker;
* does **not** implement or parse any ACP wire protocol;
* does **not** manage a headless Copilot CLI lifecycle directly;
* does **not** depend on the JSON-RPC framing, method names, or error codes.

This is enforced by the SDK's own design: the codec lives in
`github.com/github/copilot-sdk/go/internal/jsonrpc2` and is **unimportable**
by host applications. `RuntimeConnection` is a sealed interface — hosts select
a provided transport but cannot implement one.

The **one** legitimate application-level concern in this area is *runtime
location*: the Go SDK does not bundle the Copilot CLI, so the operator may
need to tell the SDK where it lives (`[copilot].cli_path` →
`StdioConnection.Path` / `COPILOT_CLI_PATH`). Configuring *where the SDK finds
its runtime* is not the same as *owning the runtime's lifecycle*.

### 1.2 Topology

One isolated Go process per workspace, spawned by autoharness. This gives 1:1
parity between a terminal tab, a repository context, and a UI state, and
isolates workspace lifecycles completely.

---

## 2. Technology Stack

| Concern | Choice | Notes |
|---|---|---|
| Language | **Go 1.25.0+** | Repository `go.mod` floor is `go 1.25.0`, raised in shipment 061-S / 069-F because the security-fixed transitive modules `golang.org/x/sys v0.44.0` and `golang.org/x/text v0.41.0` declare `go 1.25.0`. The SDK floor is unchanged: `github.com/github/copilot-sdk/go` still declares `go 1.24`. (The floor was first raised to `go 1.24` in shipment 004-S / U-A1.) The toolchain pin (currently `go1.26.9`) lives in `go.mod`, which is the source of truth. |
| Agent SDK | `github.com/github/copilot-sdk/go` **v1.0.11** (tag `go/v1.0.11`, commit `a550258d5c37bd662197536992a23d633bfe5804`) | Only stable Go release; GA with SemVer. See §7 for risk controls. |
| TUI | `charmbracelet/bubbletea` + `lipgloss` + `bubbles/viewport` | Elm architecture decouples terminal rendering from asynchronous event streams. `viewport` is required so continuous token streaming does not destroy native scrollback. |
| WebSocket | **Implemented** in `internal/transport` (060-S) with `github.com/coder/websocket` as a direct dependency ([ADR MVP-1](../decisions/2026-10-19-intercom-go-mvp-adr-1-scope-and-session.md)) | The SDK already pulled in `coder/websocket`, so no second WS implementation is in the binary. The write pump owns pings so an idle tunnel is not dropped while the agent is "thinking". |
| Tunnel | Microsoft Dev Tunnels | Outbound TLS relay; no inbound firewall rules. See §6 for the trust-boundary caveat. |
| Config | `BurntSushi/toml` (already shipped) | See §8. |

**Retired:** `coder/acp-go-sdk`, Slack SDKs, Socket Mode, any ACP type
matchers.

---

## 3. Per-Workspace Process Lifecycle (autoharness integration)

1. **Port allocation.** autoharness identifies **one** free local TCP port for
   the Go HTTP/WS listener. *(Revision 1 allocated two; the ACP port is gone —
   the SDK's transport is internal and needs no externally allocated port.)*
2. **Subprocess spawn.** autoharness spawns the intercom-go binary with the
   allocated port, the target workspace directory, and the config path.
3. **SDK client start.** The process constructs `copilot.NewClient(...)` and
   calls `Start(ctx)`. Note `NewClient` returns no error — **validation
   failures surface at `Start`**, so `Start` is the real readiness gate.
4. **Tunnel registration.** autoharness adds the WS port to the persistent Dev
   Tunnel.
5. **Client discovery.** The SPA connects to the tunnel-provided URL.

### 3.1 Shutdown ordering (normative)

Shutdown must run in this order. The naive ordering (stop clients → abort →
disconnect → stop) **deadlocks**: a blocked `PermissionHandlerFunc` is waiting
on a hub channel, so stopping the delivery path first means nothing can ever
answer it, the session never becomes idle, `Disconnect`'s precondition is
unsatisfiable, `Stop()` blocks closing sessions, blows its deadline, and
`ForceStop()` strands the CLI child — the exact outcome this section exists to
prevent.

**Shutdown executor (normative, and load-bearing).** The sequence below runs on
a **dedicated shutdown goroutine — never on the hub goroutine.** Steps 0, 2 and
3 block on results that can only arrive *through* the hub (a permission
resolution, a callback quiesce, an idle signal fed by ingress). Running them on
the hub would stop the select loop draining ingress, which wedges the
blocking-send callback contract (§4.2) and makes the idle signal unproducible —
a hard deadlock ending in `ForceStop` and a stranded CLI child, the exact
outcome this section exists to prevent. **The hub MUST keep draining ingress
through steps 0–5 and stops only at step 6.**

Normative sequence:

0. **Fail all pending permissions first.** Resolve every entry in the pending
   registry to `UserNotAvailable` *through the hub* and broadcast
   `permission.resolved` with a shutdown reason. Until this completes, the
   permission handler goroutines cannot return and the session cannot go idle.
   The same hub step closes admission, drops queued operator prompts/aborts and
   cancels the in-flight one (no operator prompt may start a turn after the
   shutdown abort), and settles any permission decided but not yet acknowledged
   (one the handler had not delivered is revoked to `UserNotAvailable` and the
   request is `permission.aborted`; one the handler already delivered is
   `permission.resolved`, per the handler-reported outcome — §5.4 item 7).
   Credentials are then revoked and the listener closed. The same step cancels
   the operator lanes' context synchronously.
1. **Broadcast `server.shutdown`** so operators learn why the session ended.
   This happens *before* any teardown, not after.
2. **Quiesce SDK callbacks.** Close the callback latch (the adapter registers
   its handler at session creation, so there is no unsubscribe handle), then
   wait (bounded) for in-flight callbacks to drain via a `WaitGroup`/refcount.
   **Never close the ingress channel** — use a separate `done` channel. Closing
   ingress while a callback is in flight panics on an SDK-owned goroutine.
   **Executes after step 3, inside `Agent.Stop`:** latching first would discard
   the very idle event step 3 waits for.
3. **`Session.Abort(ctx)`** any in-flight turn, then wait for a *positive*
   idle signal after ingress quiesces, bounded by a deadline. Do not read a
   stale fold-derived idle flag while events are still queued. **Executes
   before step 2**, so the effective order is abort → positive idle → quiesce
   → stop.
4. **`Client.Stop()`** — the SDK's documented graceful path (close sessions →
   request runtime shutdown → close JSON-RPC → terminate the CLI process it
   spawned). If it exceeds its deadline, **`Client.ForceStop()`**.
   *Note:* `Stop()` already closes sessions, so an explicit
   `Session.Disconnect()` is optional and is omitted here — it adds a race
   (step 3's idleness precondition) and buys nothing. Once the caller's
   context is done or a graceful step fails, the adapter skips the remaining
   graceful steps and goes straight to `ForceStop`. The executor does not
   proceed to step 5/6 until `Agent.Stop` returns or a hard budget (stop +
   force) is spent; a cancelled shutdown context hurries the stop but never
   abandons it, and an unconfirmed stop is reported as an orphan risk. An
   unconfirmed stop is either a stop that outlives the hard budget or one the
   adapter itself could not confirm (its own bounded wait for `ForceStop`
   expired, surfaced as `agent.ErrCleanupIncomplete`); the hub's `Force` budget
   defaults above the adapter's `StopTimeout` so the adapter reports first.
   **Force-stop budget reservation.** The adapter exposes
   `Adapter.ForceStopBudget()`: its `StopTimeout` plus `SDKStopLockTimeout`,
   the worst-case wait for the SDK lifecycle lock held by an in-flight
   `Client.Stop` that `ForceStop` needs (`DefaultSDKStopLockTimeout` =
   `SDKRuntimeShutdownTimeout` + `SDKProcessExitTimeout` = 20 s). `hub.NewShutdown`
   folds that budget into the adapter stop timeout and **reserves it after the
   graceful cutoff**: `Timeouts.Force` MUST be at least `ForceStopBudget()`, a
   smaller explicit value is rejected at construction (`KindConfig`), and a
   zero `Force` defaults to `max(DefaultShutdownForce, budget + 2 s)`. The
   post-graceful-cutoff `Force` window therefore always covers the whole
   `ForceStop` path, so the adapter reports an unconfirmed stop before the hub's
   hard budget expires.
5. **Bounded drain of client write pumps (1-2 s), then abort sockets.** Each client's `done` MUST be closed (via its `sync.Once`) before the abort, per §5.5's drop protocol. An
   unbounded drain can block for minutes on a client with a closed TCP window
   — precisely what §5.5 forbids.
6. **Stop the hub last.** The hub must outlive the SDK, because SDK teardown
   produces events and unblocks handlers that require a live hub.

Every step is `context`-bounded. `Stop()` aggregates errors; they are logged,
never swallowed.

**SQ-a: ANSWERED (2026-09-04, shipment 005-S / B7).** Does `Session.Abort`
unblock an already-blocked `PermissionHandlerFunc`? **NO.** The phase-C2
proving spike (`internal/copilotprobe/shutdown_test.go`) observed
`Session.Abort` return promptly (`err=nil`) while a deliberately-blocked
handler remained parked; `PermissionHandlerFunc`'s signature carries no
`context.Context`, so `Abort` has no channel through which to deliver a
cancellation signal into an in-flight handler call. See
`docs/decisions/2026-09-04-intercom-go-c2-sdk-spike-findings.md` (SQ-a). This
**confirms** the conservative assumption below: step 0 is **not** simplified.
Fail all pending permissions first, exactly as normatively sequenced.

---

## 4. Concurrency Model

Within one workspace process:

1. **Main goroutine — Bubble Tea.** `tea.NewProgram().Run()`. Consumes
   `tea.Msg` only; never touches shared state directly.
   **The TUI is fed through its own buffered channel and pump goroutine, not
   by a synchronous `program.Send` from the hub.** A stalled renderer must not
   block the hub select loop — that would stop ingress draining, backpressure
   SDK event delivery, and strand the permission path. TUI overflow policy is **drop-oldest only — never coalesce**. Coalescing would require re-parsing and merging payloads on the pump goroutine, i.e. off-hub interpretation of envelopes that §5.2 freezes as immutable/pre-marshalled. On overflow the TUI forces re-hydration.
2. **Agent adapter.** Registers `Session.On(handler)` — the SDK delivers
   events by **callback**, not by channel or iterator. The handler normalises
   the event and hands it to the hub. See §4.2 for the normative blocking rule.
3. **HTTP/WS listener.** On upgrade, spawns two goroutines per client:
   `wsReadPump` (operator actions inbound) and `wsWritePump` (envelopes
   outbound, one buffered channel per client).
4. **Hub.** A single `select` loop owning the canonical state. All mutation
   happens here, so the state needs no mutex for writes — **the hub goroutine
   is the sole writer**.

### 4.1 Sole-writer invariants (normative)

* **The hub NEVER performs a blocking send.** Every hub-side send is either
  to a buffered channel with a `select`/`default` fallback, or to a capacity-1
  reply channel. A blocking hub send halts envelope production for every
  surface and is the root cause of the wedge described in §5.4.
* **Local TUI actions mutate nothing directly.** A Bubble Tea `tea.Cmd`
  goroutine sends onto the hub ingress channel; `Update` never calls
  `session.Send` or resolves a permission itself. Otherwise the TUI becomes a
  second writer and the no-mutex model is void.
* **No sequenced envelope is constructed off-hub.** See §5.2.
* **"Immutable snapshot" means pre-marshalled bytes or a deep-copied,
  pointer-free value** — a shallow copy of `SessionState` leaks slice backing
  arrays and maps, and races the hub's next append. Marshal inside the hub.

### 4.2 SDK callback contract (normative)

The SDK callback "must not block" and "must push onto hub ingress" are in
tension when ingress is full. Resolve it explicitly rather than leaving it to
the implementer:

* Ingress is **buffered**, and the callback performs a **blocking send** —
  this is the single contract; there is no "bounded wait" variant.
* This is safe **only** because of the companion invariant "the hub never
  blocks" (§4.1) — the hub therefore always drains. Note the invariant is
  about blocking *sends*; it does **not** by itself bound hub *latency*. See
  §5.3's cost budget, which is what keeps a hub stall from becoming
  unbounded SDK backpressure.
* **Silent drop is forbidden.** Dropping an event corrupts the §5.1 fold and
  breaks `seq` continuity.
* **Degraded-path signalling is out-of-band.** If the adapter must report a
  fault on this path, it MUST NOT construct an envelope itself (§5.2 forbids
  off-hub sequenced envelopes) and MUST NOT route through ingress (which is by
  definition the unavailable resource). It signals on a dedicated capacity-1
  `degraded` channel that the hub selects on; the **hub** then produces the
  `error` envelope and forces full re-hydration.

**Callback quiescing requires a latch, not a bare `WaitGroup`.** Because
re-entrancy is empirically serialised at the pinned SDK version but carries
no documented guarantee (determined below), `wg.Add(1)` inside a callback
races `wg.Wait()` in the shutdown path — Go requires a positive-delta `Add`
that starts from zero to happen-before `Wait`. Use a one-way "no new
entrants" latch (an atomic closed-flag checked and incremented under a
mutex, or an equivalent refcount with a close latch), so `Unsubscribe`
composes safely with an already-entered callback.

**Re-entrancy is DETERMINED (2026-09-04, shipment 005-S / B7).** `Session.On`
callback invocation is **serialised** at the pinned SDK version
(`github.com/github/copilot-sdk/go@v1.0.11`): the phase-C2 proving spike
(`internal/copilotprobe`) instrumented the callback with an atomic in-flight
counter across a token-streaming turn and observed a maximum concurrent
in-flight count of **1** across 62 sampled invocations — no overlapping
invocation occurred. See
`docs/decisions/2026-09-04-intercom-go-c2-sdk-spike-findings.md` (SQ-b).

> **Normative adapter rule.** The adapter MAY rely on `Session.On` delivering
> events to a single callback instance one at a time (no concurrent
> invocation to guard against at this pin). This is an **empirical
> observation of the pinned version's current behaviour, not a documented SDK
> guarantee** — the SDK's own API surface still carries no serialisation
> contract in its type signatures or documentation. The adapter MUST NOT
> silently assume this holds across a future SDK version bump; re-verify
> empirically (re-run the B5 probe, or an equivalent) before or alongside any
> `copilot-sdk/go` version upgrade, and revert to the conservative
> concurrent-safe posture if re-verification is not performed: guard every
> callback-local accumulator with its own mutex (or an equivalent
> synchronization primitive) rather than assuming exclusive access, exactly
> as if invocation were concurrent — i.e. the pre-amendment §4.1
> sole-hub-writer / blocking-send discipline, applied defensively at the
> callback boundary rather than relied upon as already safe by construction.
> Regardless of serialisation, the adapter still MUST NOT rely on callback
> ordering *across* `Unsubscribe`/re-subscribe boundaries, and the
> "no new entrants" latch above remains required — serialisation within one
> subscription does not eliminate the shutdown race the latch guards against.

**`session.shutdown` is informational.** The SDK's `session.shutdown` event is
runtime lifecycle bookkeeping, not an operator-visible state change, so the
adapter classifies it as informational: it is dropped at debug level and never
surfaces as an `unknown_event` error. The hub-owned `server.shutdown` (§3.1
step 1) remains the only shutdown signal operators see.

**Post-quiesce terminal `session.idle` is delivered without blocking.** Step 3
waits for a *positive* idle signal, but that terminal `session.idle` can arrive
after the callback latch has closed (between quiesce and `Disconnect`). The
adapter then closes out the turn on its permission bridge (clearing, or on an
abort-idle aborting, the turn) and, unless the hub is gone, offers the event to
ingress with a **non-blocking** send: it is delivered only if ingress has room
and is otherwise abandoned, never blocking the SDK goroutine during shutdown.
Every other event arriving after quiesce is discarded with a warning.

**C2 closure status: CLOSED for SQ-b.** This amendment satisfies design
§4.2's closure condition ("C2 may not close until the design has been amended
with the chosen fallback").

### 4.3 Event-union safety (normative)

`SessionEvent.Data` is a **sealed, code-generated discriminated union**. New
variants can appear in a patch release **without any compile error**. Every
type switch over `event.Data` MUST have a `default:` branch that logs the
unhandled `event.Type()` at warn level. Silently dropping unknown events is
prohibited.

**Unmapped-event logging is rate-limited per event type.** A chatty SDK must
not flood the log, so the first occurrence of each unhandled event type is
logged at **warn** and every repeat at **debug**. The adapter's normalizer
(`unmappedLogGate`) and the hub's `handleEvent` each keep a bounded set (256
types) keyed by the sanitized, length-bounded type name; types beyond the cap
log at debug only. The event is still normalized to `KindUnknown`, folded and
published as an `error` envelope on every occurrence — only the log line is
rate-limited, never the event.

**Event strings are bounded rune-safely.** The adapter bounds every string it
puts on an `agent.Event` in a single pass that never splits a UTF-8 rune: `Text`
at `MaxEventTextBytes` (16 KiB) and identifiers at `MaxEventIdentBytes` (128
bytes). When anything was shortened it sets `agent.Event.Truncated`, which the
hub propagates to the fold and to the envelope's `truncated` flag.

---

## 5. Shared-State Architecture (Bubble Tea + SPA)

### 5.1 Canonical state and the durability model

The hub owns a `SessionState` projection built by **folding SDK events**. It
is a **cache for fast hydration and arbitration — not the system of record.**
The SDK runtime is the durable event source: `Session.GetEvents(ctx)` returns
the session's event history, and `Client.ResumeSession(ctx, id, ...)`
reattaches to a persisted session.

**Bootstrap (D4a).** `ResumeSession` needs a `sessionID`, and `GetEvents` is a
method on a `*Session` that exists only after a successful resume. The session
ID therefore cannot live only in the in-memory projection or it dies with the
process. intercom-go persists a **minimal durable session pointer** per
workspace — `session_id`, workspace path, protocol version, and nothing else.
This is a pointer to someone else's durable store, not a durable store; D7
(full persistence) remains deferred.

> **MVP cut (decided 2026-10-19, ADR MVP-1 / MVP-D8).** The D4a session
> pointer is **cut from the MVP**. The MVP runs one session per process (MVP-D7)
> and keeps no persistence: a restart starts a fresh session, and the changed
> `gen` forces every client to a full re-hydrate. The pointer, `ResumeSession`,
> and the resume-path de-duplication re-verification below remain post-MVP
> items (H6, C11). See
> [`docs/decisions/2026-10-19-intercom-go-mvp-adr-1-scope-and-session.md`](../decisions/2026-10-19-intercom-go-mvp-adr-1-scope-and-session.md).

**Resume must not duplicate or gap at the SDK boundary.** Registering the live
callback and calling `GetEvents` is the same race §5.3 solves for clients.
Duplicates here are **not** benign: `seq` is assigned *after* normalisation, so
the same SDK event folded twice receives two different `seq` values and the
`seq`-keyed idempotence rule cannot detect it. Normative order:
**register the callback first, then call `GetEvents`, then de-duplicate while
folding.**

**De-duplication key: PROVISIONALLY DETERMINED (2026-09-04, shipment 005-S /
B7) — primary branch adopted, fallback branch RETAINED pending resume-path
re-verification.** `SessionEvent` carries a stable identity: `SessionEvent.ID`
(`rpc.SessionEvent.ID`) is a non-empty, unique-per-event UUID v4, generated
when the event is emitted — the phase-C2 proving spike observed 76/76 unique
IDs with zero duplicates across one continuous **live-callback** probe
session, and `ParentID` additionally provides a linked-chain ordering signal.
See `docs/decisions/2026-09-04-intercom-go-c2-sdk-spike-findings.md` (SQ-d).
This **refutes** this section's prior prediction that no stable identity
exists for live callback delivery. However, per the untested-scope caveat
below, the spec is **not** collapsed to a single branch; both remain
specified, with the first now designated primary:

* **Primary (adopt now): de-duplicate on `SessionEvent.ID`.** The adapter
  normalises it to an opaque, intercom-go-owned `source_event_id` **inside
  the ACL** — the hub never sees or interprets an SDK field, preserving §7.1
  and keeping the envelope free of SDK wire types.
* **Fallback (retained, use if the resume-path re-verification below finds ID
  stability does not hold across resume/replay): buffer live callback events
  without folding them until `GetEvents` returns, then reconcile by
  prefix/content-hash and fold exactly once.** This was this section's
  original specification for the "no stable identity" branch; it is kept
  verbatim here rather than deleted, because the live-callback proof below
  does not cover the resume/replay path this fallback exists for.

> **Scope of this finding (hedged consistently with §4.2's SQ-b amendment).**
> `SessionEvent.ID` uniqueness is validated against the
> `github.com/github/copilot-sdk/go@v1.0.11` pin only, for one continuous
> live-callback streaming session — it is an **empirical observation of the
> pinned version's current behaviour, not a documented SDK guarantee** (the
> field's doc comment states it is "generated when the event is emitted",
> which is suggestive but not a contractual uniqueness guarantee across SDK
> versions). Re-verify empirically before or alongside any `copilot-sdk/go`
> version upgrade, consistent with §7.2's pinning policy and §4.2's SQ-b
> re-verification requirement.
>
> **Untested scope, called out explicitly.** The spike validated ID
> uniqueness only for live callback delivery within one session; it did
> **not** exercise the specific `Client.ResumeSession` / `Session.GetEvents`
> race this section itself identifies as the actual motivating risk for
> de-duplication ("Registering the live callback and calling `GetEvents` is
> the same race §5.3 solves for clients"). Whether `SessionEvent.ID` remains
> stable and non-duplicated across a resume-then-replay sequence (not just
> within one live stream) MUST be probed specifically before or during C3/C4,
> before the primary branch above is relied upon for the resume path. Use the
> fallback branch above for the resume path until that probe runs, or if it
> finds ID stability does not hold.

C2 spike question (d) is answered; the blocking gate on C4 (alongside H6) is
lifted for this question, subject to the resume-path re-verification above.

### 5.2 Event envelope

One envelope type flows to both surfaces. It is **intercom-go-owned and newly
authored** — it deliberately does *not* mirror SDK wire types, so an SDK
change does not become a client-visible protocol change.

```jsonc
{
  "v": 1,                        // envelope schema version
  "gen": "01JC…",                // process generation; changes every start
  "seq": 1421,                   // monotonic within (gen); the resume cursor
  "ts": "2026-09-04T19:12:03Z",
  "kind": "agent.message.delta", // intercom-go vocabulary, NOT the SDK's
  "session_id": "...",
  "payload": { }                 // kind-specific
}
```

**The resume cursor is the pair `(gen, seq)`, never `seq` alone.** A restarted
process re-folds `GetEvents` from zero, so `seq` numbering restarts. A client
presenting a pre-restart `seq` against a new hub would be replayed from a
*different* numbering — silent transcript corruption with no detection path. A
cursor whose `gen` does not match the hub's forces **full re-hydration**, never
a replay.

**`gen` MUST never repeat across process lifetimes** — "changes every start" is
too weak, because an in-memory counter reset to 1 each start, or a
second-granularity timestamp under fast crash-restart, satisfies the letter and
reproduces the corruption. `gen` MUST be drawn from a random or
monotonic-time-plus-entropy source (ULID / UUIDv7), MUST NOT be a resettable
counter, and MUST be captured once at hub construction.

**Normative production rules:**

* `seq` assignment **and** enqueue-to-all-clients are a **single hub step**.
  No sequenced envelope may be constructed off-hub — including
  `server.shutdown`, WS-layer `error` envelopes, and timeout-path
  `permission.resolved`. *Design rule: if `seq` needs `atomic`, the invariant
  is already broken* — atomic assignment guarantees monotonic numbers but not
  matching broadcast order, so a client can receive 102 before 101 and
  silently drop 101.
* **Envelopes are immutable after publication.** One envelope is shared by the
  TUI pump and N write pumps; any consumer stamping a per-client field creates
  an N-way data race. Freeze at `seq` assignment; broadcast pre-marshalled
  bytes or an immutable value.

**Envelope kinds (initial set):** `session.hydrate`, `agent.message`,
`agent.message.delta`, `agent.turn.start`, `agent.turn.end`, `agent.idle`,
`permission.requested`, `permission.resolved`, `permission.aborted`,
`tool.started`, `tool.ended`, `error`, `server.shutdown`, plus the reasoning
kinds `agent.reasoning` and `agent.reasoning.delta` (listed in the payload notes
below).

**Reasoning and tool-result payloads (hub-mapped from agent events):**

* `agent.reasoning` and `agent.reasoning.delta` carry the same payload as
  `agent.message` / `agent.message.delta` (`message_id` = the SDK reasoning id,
  bounded; `text`; `truncated`). A delta carries exactly the text the fold
  accepted, so live and hydrated state agree. The fold keeps them as
  `reasoning` entries (streaming, then complete), and surfaces render them as
  model "thinking" distinct from the answer.
* `tool.ended` additionally carries an optional `text`: the tool's result text
  (or its error message on failure), bounded to the entry text cap with
  `truncated` set when clipped. Surfaces sanitize it before rendering, and the
  fold records it on the tool entry so hydration matches the live stream.

**Permission and shutdown payloads (hub-produced; closed vocabularies):**

* `permission.requested`: `request_id`, `tool_call_id` (bounded identifier),
  `permission_kind` (`shell` | `write` | `read` | `url` | `other` | `unknown`),
  `summary` (sanitized, bounded), `remaining_ms` (time left before the
  hub-owned timeout, measured at the envelope's `ts`; see §5.3).
  The `summary` of a shell request is the command followed by a `urls:` line
  listing any URLs the command may access; that of a write request is the file
  name followed by the proposed diff (or the new file contents when there is no
  diff). A write preview too large for the summary is clipped and ends with the
  in-text notice `[write preview truncated]`. This is a deliberate, documented
  exception to the deny-when-`Truncated` rule: a clipped write preview does
  **not** set `Truncated`, so the request is still put to the operator, who is
  shown the notice but not the clipped tail. (A file name that alone fills the
  summary still sets `Truncated` and is denied.) The in-text notice is plain text
  and can be imitated by file content, so it is informational only. The
  structured, out-of-band signal is the optional boolean `preview_clipped`
  (omitted when `false`): the adapter sets it exactly when the write preview was
  clipped, the hub carries it on `permission.requested` and on every
  `session.hydrate` `pending_permissions` entry, and the local TUI renders a
  column-0 `warning: write preview clipped — full content not shown` header
  (summary lines are indented, so content cannot forge it) and replaces the
  approve hints with `APPROVE CLIPPED WRITE?` wording. Approval stays two-key
  (`y` then Enter) after the whole request has been scrolled into view. A shell
  summary's `urls:` line is adapter-owned: each possible URL has whitespace,
  commas, control, format, and line/paragraph-separator runes replaced with
  `U+FFFD`, and any command line whose trimmed text starts with `urls:`
  (case-insensitive) is indented two spaces. The same indent applies to lines
  that start with a lookalike of `urls:` (after leading whitespace or blank
  filler). `indentURLsFraming` uses `hasURLsLookalikePrefix` with bounded,
  single-codepoint NFKC-compatible conservative folding in
  `nfkcFoldURLsRune`: fullwidth ASCII, mathematical Latin letters/digits,
  enclosed Latin, selected modifier/subscript letters, single-letter Roman
  numerals, and colon lookalikes. Fixed UTS #39-style confusable-skeleton
  tables then fold selected lookalikes of `u`, `r`, `l`, `s`, and `:`.
  This is neither a full Unicode NFKC normalizer nor a complete UTS #39
  engine; unrelated runes and multi-letter Roman numerals remain unchanged.
  Interior invisible, blank filler, format, replacement, and combining
  (`Mn`/`Me`) runes are skipped when matching. Interior ASCII spaces are
  not skipped: they break the prefix match. Summary sanitization also replaces
  visually blank non-space filler runes (`U+2800`, `U+3164`, `U+115F`,
  `U+1160`, `U+FFA0`, `U+034F`, `U+17B4`, `U+17B5`, private-use, and variation
  selectors) with `U+FFFD`. The fail-closed summary policy intentionally
  replaces variation selectors, including emoji selectors `U+FE0E`/`U+FE0F`
  and supplementary selectors `U+E0100..U+E01EF`; format (`Cf`) runes
  including ZWJ (`U+200D`) and ZWNJ (`U+200C`); and `Co` private-use (PUA)
  glyphs. The Copilot agent emits `U+FFFD`; the TUI renders escaped
  `<U+XXXX>` codepoint markers (with more digits for supplementary runes),
  rather than preserving emoji joining or private-use rendering.
  A write request with `preview_clipped: true` is
  local-TUI-only for approval: a remote approver is refused with
  `destructive_remote_refused` even when `remote_approve_destructive` is true.
* `permission.resolved`: `request_id`, `decision` (`allow_once` | `deny` |
  `unavailable`), `actor` (`local-tui` | `remote-approver` | `hub`), `reason`
  (empty when an operator answered; `timeout` | `shutdown` | `no_surface` when
  the hub decided). **`unavailable` means the SDK's `UserNotAvailable`: nobody
  could answer in time or at all — it is not a user denial** and surfaces must
  not render it as one.
* `permission.aborted`: `request_id`, `reason` (`handler_gone` |
  `reply_unavailable` | `ack_timeout` | `shutdown`): the agent did not receive a
  decision, so no surface may render one.
* `server.shutdown`: `reason`, a short free-form string (the executor's reason,
  default `shutdown`; the hub's own stop uses `stopped` or `context cancelled`).
  Published once, by the hub step, whether the executor or the hub's stop
  announces it first.

### 5.3 Hydration and reconnect

* **Connect.** Snapshot construction, `(gen, seq)` high-water capture, and
  registration into the broadcast set are **ONE indivisible hub step**.
  Splitting them picks a failure mode: hydrate-then-register loses every
  envelope produced in between *permanently and undetectably* (the client's
  cursor was already set to the high-water mark), whereas register-then-hydrate
  yields duplicates, which the idempotence rule below already handles.
  Duplicates are recoverable; gaps are not.
* **Snapshot cost (stated, not asserted).** Marshal **inside** the hub against an explicitly **bounded** projection. The projection is a fold over an unbounded event history, so it MUST be capped (by entry count and serialized bytes) with the cap declared in the C4 exit contract, and the hub MUST cap **concurrent hydrations per select iteration** — otherwise N clients reconnecting after one tunnel blip marshal serially inside the select loop. Preferred implementation: maintain the snapshot as incrementally pre-marshalled bytes so hydration is a copy, not a marshal. Building it outside the hub
  means a reference escaped and races the next fold write; building an
  unbounded snapshot inside the hub stalls the select loop and starves both
  ingress and the permission reply path.
* **Reconnect.** The client sends its last-seen `(gen, seq)`. If `gen` differs
  → full hydrate. If `gen` matches and the ring still covers `seq` → replay
  `seq+1…HEAD`. Otherwise → full hydrate. **Coverage check, slice copy, and
  registration are one hub step**, or the ring can wrap mid-replay, or live
  envelopes can interleave with replayed ones.
* **Idempotence and gap detection.** Clients key on `(gen, seq)` and discard
  anything already applied — **and must additionally detect gaps**. "Discard
  what you've already applied" alone silently converts out-of-order delivery
  into permanent loss (receive 105 then 99 → 99 discarded forever). A detected
  gap forces re-hydration.
* Never block to serve a replay; drop to full hydrate instead.
* **Pending permissions in `session.hydrate`.** The hydrate payload carries a
  `pending_permissions` array beside the fold snapshot: one object per
  *unresolved* request (decided-but-unacknowledged and finished requests are
  absent), each shaped exactly like a `permission.requested` payload
  (`request_id`, `tool_call_id`, `permission_kind`, `summary`, optional
  `preview_clipped`, `remaining_ms`),
  in registration order, always present (empty array when none). Its size is
  bounded by the hub's pending-permission cap and the summary cap. `remaining_ms` is
  computed by the hub when the envelope is built, so it is anchored to that
  envelope's `ts`: a client derives the deadline as `ts + remaining_ms` and
  must not count from its own receipt time.

### 5.4 First-responder action arbitration

Both surfaces may answer a pending permission request. The backend is
authoritative. The SDK's `PermissionHandlerFunc` is **synchronous** — it blocks
an SDK goroutine until a decision is returned — which makes the ordering rules
below load-bearing rather than stylistic.

1. **Register the pending request in the hub registry BEFORE broadcasting**,
   both inside a single hub select-loop iteration. This ordering is mandatory.
   Broadcast-first admits this interleaving: hub broadcasts at T0 → a fast
   operator answers at T1 → the hub finds no unresolved entry and *rejects* the
   answer → registration lands at T2 → nothing ever answers → the handler times
   out to `UserNotAvailable`. **The agent is denied a permission the operator
   granted.**
2. The `permission.requested` envelope is then broadcast to all surfaces.
3. The first inbound action matching an **unresolved** entry wins, by
   compare-and-swap inside the hub goroutine. Later actions are rejected with
   an explicit reason — never silently ignored.
4. **The hub owns the timeout, not the handler.** The handler must not run its
   own deadline and return independently. Two clocks in two goroutines produce
   a silent authorization divergence: the handler's deadline fires at T and
   returns `UserNotAvailable` to the SDK, an operator action arrives at T+ε,
   the hub — unaware the handler gave up — CASes a winner and broadcasts
   `permission.resolved{allow}`. Both surfaces render "allowed" while the agent
   was told "user not available". The mirror case is worse. Therefore: the
   timeout is a hub message, the hub is the **sole writer** of the decision,
   and the handler returns **only** the value the hub sends it.
5. **The reply channel has capacity 1**, and the hub sends with
   `select`/`default`. An unbuffered reply channel whose handler has already
   gone away blocks the hub select loop **forever**, halting all envelope
   production, starving every write pump, and timing out every subsequent
   permission — one slow operator wedges the whole process.
   **The handler always has an exit path:** it selects on the reply channel
   **and** a hub-`done` channel, defaulting to `UserNotAvailable` if the hub
   goes away. "The handler returns only what the hub sends" must not mean "the
   handler blocks forever if the hub never sends".
6. The winner's decision is converted by the adapter (§7.1) into an
   `rpc.PermissionDecision`.
7. **Finality is the hand-off, not the CAS.** The hub broadcasts
   `permission.resolved` (carrying the **winning actor**) only after the
   handler has acknowledged receipt. If the capacity-1 send takes the
   `default` branch, or the handler is known gone, the hub MUST instead emit
   `permission.aborted` — otherwise both surfaces render "allowed" while the
   SDK received nothing, which is the original dual-owner defect in miniature.
   A third party can also abandon the request (SDK `Abort`, `Stop`/`ForceStop`,
   or a CLI-side RPC timeout); those paths resolve through the same
   `permission.aborted` envelope. The handler-reported outcome is the evidence,
   not the reply buffer: each ask carries a one-shot outcome the handler records
   (the exact decision it returns to the SDK) *before* it returns, and the hub
   revokes it when it stops waiting. Exactly one of "handler delivered" and "hub
   revoked" wins, so there is no window in which a consumed decision looks
   undelivered. When the acknowledgement is overdue (or shutdown step 0 begins)
   a decision the handler had not delivered is revoked (the handler can then
   only return `UserNotAvailable`) and the hub publishes `permission.aborted`;
   one it did deliver is published `permission.resolved` when it is the decision
   the hub issued, and `permission.aborted` when the handler downgraded it (an
   allow after shutdown began). A hub-issued `UserNotAvailable` the handler
   returned is `resolved` with the hub's reason. A request whose hub deadline
   has passed is expired before any later action is processed, so a late
   approval cannot win a race with the timer.

**Pending permissions are arbitration state, not fold state.** `session.hydrate`
MUST carry unresolved pending permissions with their remaining deadlines —
otherwise a reconnecting SPA never re-renders the modal and the request dies by
timeout with an operator watching it. **Membership is explicit: the local TUI counts as a permanent member of the broadcast set** (it is never dropped for backpressure — §5.5 — only overflowed and re-hydrated). So "last surface gone" means the last *remote* surface disconnected **and** the TUI has exited. When the broadcast set empties by that definition, resolve immediately to `UserNotAvailable` rather than
burning the full deadline waiting for an answer that is definitionally
unobtainable.

**SQ-c: ANSWERED (2026-09-04, shipment 005-S / B7).** Whether permission
dispatch is independent of event dispatch is **YES** — no head-of-line
blocking observed. The phase-C2 proving spike
(`internal/copilotprobe/concurrency_test.go`) held a `PermissionHandlerFunc`
genuinely blocked and observed 42 further session events arrive strictly
after the block began (62 total vs. 21 before blocking started); event
delivery was not frozen by the blocked handler. See
`docs/decisions/2026-09-04-intercom-go-c2-sdk-spike-findings.md` (SQ-c) for
the authoritative captured run and a footnote on the two-counter
measurement mechanism behind these figures.
**This is an empirical observation of the pinned SDK version's
(`v1.0.11`) current dispatch behaviour, not a documented guarantee** — the
SDK's own API surface makes no contractual claim about dispatch
independence. A UI MAY now be designed to expect streaming to continue
behind a modal at this pin, but this must be re-verified empirically before
or alongside any `copilot-sdk/go` version upgrade (consistent with §4.2's
SQ-b re-verification requirement); revert to the "assume head-of-line
blocking" conservative posture if re-verification is not performed.

**Authorization, not just authentication.** Any *connected* surface can approve
an agent shell command. Connection-time authentication alone is therefore not
sufficient; an explicit authorization model (who may approve what) MUST be
decided before phase C5. See §6. *Decided for the MVP (2026-10-19):* see
[ADR MVP-3](../decisions/2026-10-19-intercom-go-mvp-adr-3-authorization-roles.md).

### 5.5 WebSocket ownership and backpressure

* **Ownership.** Exactly one goroutine writes to a given socket
  (`wsWritePump`). The hub never writes to a socket directly; it writes to the
  client's buffered channel. **Keep-alive pings are writes**, so the ping
  ticker MUST fire as a `case` inside the write pump's own `select` — a
  separate ping goroutine or library keep-alive is a second writer and
  corrupts frames. `Write`, `Ping`, and `Close(status, reason)` are forbidden
  from the hub, the read pump, and the shutdown path; only a socket **abort**
  (`CloseNow`-style) is permitted cross-goroutine, and only after `done`.
* **Backpressure.** If a client's buffer is full, that client is **dropped**,
  not blocked. One slow remote operator must never stall the agent event
  stream, the local TUI, or other clients.
* **Drop protocol (normative).** Each client has a `done` channel closed
  exactly once via `sync.Once`. The hub drops a client by closing `done` and
  **never** closes the client's send channel — otherwise a hub drop racing a
  read-pump failure produces a double-close or send-on-closed-channel panic.
  The **write pump alone** writes the close frame and closes the socket.
  Unregistration is an idempotent hub step.
* A dropped client reconnects and rehydrates via §5.3 — which is why the
  reconnect path must be correct.
* **Local TUI is not a WebSocket client.** It receives envelopes through its
  own buffered channel and pump (§4). It is subject to the same arbitration
  rules but not to socket backpressure.
* **Wire-contract reference.** The package documentation of
  `internal/transport/wsclient` (the reference Go client) is the executable
  description of the wire protocol: carriages, statuses, frames, replies, close
  codes and idle semantics.
* **Accepted exception to pump-only writes.** The `coder/websocket` library
  itself emits the 1009 (message too big) close frame and the pong and
  close-echo frames from inside `Read`; these library-serialised writes are
  not application writes. Every application write (frames, pings, replies,
  close) still goes through the write pump.

---

## 6. Dev Tunnel Boundary, Auth, and Authorization

* Dev Tunnels provide an **outbound** TLS relay; no inbound firewall change.
* **Assumption (not operator-confirmed, tracked as Q3 in the governing
  decision):** the tunnel is created with anonymous access disabled
  (`--allow-anonymous false`) and gates on GitHub identity at the Azure edge.
  *Recorded for the MVP (2026-10-19) as the default confirmation in
  [ADR MVP-2](../decisions/2026-10-19-intercom-go-mvp-adr-2-credentials-and-origin.md);
  it is a runbook requirement, not something the backend can verify.*
* **Normative regardless of the above:** the backend treats the tunnel as an
  **untrusted** boundary and performs its own authentication on every
  WebSocket upgrade. Edge gating is defence in depth, never the only control.
  A misconfigured tunnel must not equal an open agent.
* The listener binds **loopback** only. Exposure is exclusively via the tunnel.
* Copilot credentials never traverse the tunnel. The SPA authenticates to
  *intercom-go*; intercom-go authenticates to *Copilot* independently
  (`ClientOptions.GitHubToken`, or the logged-in CLI user).

### 6.1 Controls that MUST be specified before C6/C10 (decided for the MVP)

**Decided 2026-10-19 for the MVP** (shipment 056-S). The controls below are
**implemented in `internal/transport` (060-S)** and **wired into the composition
root (`internal/app`, `cmd/intercom`) in 062-S**. They are specified by three ADRs:

* [ADR MVP-2: credentials, carriage, Origin, Host](../decisions/2026-10-19-intercom-go-mvp-adr-2-credentials-and-origin.md)
  covers Origin/CSWSH, credential carriage per client type, token replay and
  expiry, and the tunnel anonymous-access-off confirmation.
* [ADR MVP-3: authorization role matrix](../decisions/2026-10-19-intercom-go-mvp-adr-3-authorization-roles.md)
  covers the observer/approver model, destructive-approval policy, and
  per-message re-validation. It unblocks C5.
* [ADR MVP-1: scope and session](../decisions/2026-10-19-intercom-go-mvp-adr-1-scope-and-session.md)
  records the scope cut that these controls apply to.

Controls the ADRs defer (identity-provider token validation, single-use upgrade
tickets, automatic rotation, rate limiting beyond the connection cap) are listed
in ADR MVP-2. The ADRs were ratified as recommended defaults while the operator
was away; an operator override supersedes them by a new ADR.

Authentication alone is insufficient here, because §5.4 lets **any connected
surface approve an agent shell command**. The decided controls are:

* **Origin / CSWSH.** A WebSocket upgrade is not subject to the same-origin
  policy and browsers attach cookies cross-origin. `Origin` must be validated
  on upgrade, and the SPA must authenticate with a bearer credential rather
  than an ambient cookie. *Decided (ADR MVP-2):* exact-match allowlist
  `[remote].allowed_origins`, default empty; a missing `Origin` is accepted
  only with a valid credential; `Host` is validated against loopback plus
  `[remote].allowed_hosts`.
* **Authorization model.** Who may approve *what*. At minimum, distinguish an
  observer from an approver, and decide whether a remote surface may approve
  destructive shell commands at all, or only the local TUI may. **Blocks C5.**
  *Decided (ADR MVP-3):* `observer` and `approver` roles; the local TUI is
  always an approver; remote approval of the modeled destructive kinds
  (`shell`, `write`, `url`) is refused unless `[remote].remote_approve_destructive`
  is true. Unknown or unmodeled kinds (`other`, `unknown`, any unrecognized
  kind) are local-TUI-only: a remote approval is always refused with
  `destructive_remote_refused`, even when the opt-in is true, because the
  summary of such a request carries only its raw kind. Remote denial is always
  allowed (074-S amendment). A write whose preview was clipped
  (`preview_clipped`) is likewise local-TUI-only for approval, and operator
  denial feedback is bounded to 1024 bytes (076-S amendment). The hub
  sanitizes deny feedback (`Decision.Feedback`) in `resolvePermission`
  through `sanitizeFeedback`: control runes (including newline, carriage
  return, tab, C0, DEL, C1), line/paragraph separators (`U+2028`/`U+2029`),
  format/bidi runes (`Cf`), invisible filler, and invalid UTF-8 bytes become
  `?`. Variation selectors and `Co` private-use runes are also replaced.
  Output is valid single-line UTF-8, bounded to
  `MaxDecisionFeedbackBytes = 1024` bytes without splitting a rune.
  The Copilot adapter's `rejection(feedback)` sanitizes again as defense
  in depth, using `U+FFFD` replacements and the same rune-safe 1024-byte
  bound before returning SDK feedback. Summary display policy is in
  [§5.2](#52-event-envelope).
* **Per-message authorization, not connection-time only.** A long-lived socket
  authorized once at upgrade grants approval rights for the socket's whole
  lifetime. Re-validate on privileged actions. *Decided (ADR MVP-3):* each
  privileged action re-checks credential, expiry, `gen`, role, and kind class.
* **Token replay and expiry.** Bind the credential to the connection and bound
  its lifetime. *Decided (ADR MVP-2):* per-role 256-bit `crypto/rand` bearer
  credentials with a fixed lifetime, bound to `gen` and the connection,
  revoked on re-issue and at shutdown. Native clients use `Authorization`;
  browsers use a handler-selected WebSocket subprotocol; never the URL.
  Credentials come from the process, never from `config.toml`.

### 6.2 Copilot CLI resolution is a security-relevant path

`[copilot].cli_path` selects a binary that is **spawned as a child process and
given agent capabilities**. Empty `cli_path` bypasses explicit resolution
in `pathsafe.ResolveCLIPath` via its early return (the callers still invoke
the helper). No explicit SDK connection path is supplied. At the pinned
SDK version, child-process resolution uses `COPILOT_CLI_PATH` from the
effective environment, otherwise the embedded CLI when available, otherwise
`copilot` on `PATH`. These SDK-owned paths do not receive intercom's explicit
path validation. `Adapter.Start` calls `GetStatus` and `assertRuntime` to
check the version floor and protocol pin, not path provenance; see
[§7.2](#72-version-pinning). Resolution remains a trust decision.

**Classification predicate (normative).** "Bare name" and "relative path" are
otherwise indistinguishable, and `filepath.IsAbs` alone cannot separate them,
so the discriminator is stated explicitly:

```text
cli_path == ""                              -> valid  (SDK-owned resolution; no explicit path checks)
starts with \\, //, \/, /\ or \??\          -> ERROR  (UNC or Windows device-namespace path, rejected on every GOOS)
filepath.IsAbs(cli_path)                    -> candidate for canonical local executable validation
matches ^[A-Za-z]: and not absolute         -> ERROR  (Windows drive-relative, e.g. "C:copilot")
contains '/' or '\' (and not absolute)      -> ERROR  (relative path; "." and ".." are relative too)
otherwise (no separator, no drive prefix)   -> bare name: resolved once via exec.LookPath to an
                                               canonical local executable; unresolvable at config time is a
                                               non-fatal advisory, unresolvable at adapter construction
                                               is a fail-closed error
```

The shared `pathsafe.ResolveCLIPath` in `internal/pathsafe` owns classification
(`ClassifyCLIPath`) and filesystem checks for both `internal/config`
(`validateCLIPath`) and `internal/agent/copilot` (`resolveCLIPath`).
`canonicalizeReparse` resolves symlinks, Windows junctions, and mapped-drive
targets. Lookup/resolved and canonical paths must be local absolute paths;
canonical UNC or device-namespace targets are rejected. NTFS ADS and
extra-colon spellings are rejected in the resolved and canonical paths
(only a Windows drive-prefix colon is allowed). Case-insensitive extension
checks cover original, resolved/lookup, and canonical paths: `.bat` and
`.cmd` batch scripts are refused even through aliases. Files must be regular
before and after canonicalization; Unix requires at least one execute bit
(`mode & 0o111 != 0`). These checks are not workspace containment or a
guarantee against replacement between validation and spawn.

Caller policy differs: an unresolved bare name is a config warning but a
fatal adapter error. Config preserves its fixed diagnostic text; the adapter
wraps lookup, absolute-resolution, and stat/canonicalization causes with `%w`
so `errors.Is` can inspect them. Both use
`pathsafe.SanitizeCLIPathForMessage` for control-safe single-quoted path
diagnostics. See [configuration Rule 5](../config-reference.md#validation-rules).
UNC and device prefixes are matched lexically ahead of `filepath.IsAbs` so the
result does not depend on `GOOS`. Lexically rejected inputs incur no filesystem
or network access; a local-looking alias needs filesystem access to discover
and reject a non-local canonical target. A bare name that
resolves is committed to `Copilot.CLIPath` as an absolute path only after every
validation rule passes, so `copilot.New` sees an absolute path and does not
search `PATH` a second time (it still revalidates the explicit path).

Both separators are tested regardless of `GOOS`, following the existing
`containsDotDotSegment` precedent in `internal/config`, because `config.toml`
is portable text that may be authored on a different platform than it runs on.

**The drive-prefix branch is not redundant, and omitting it is a real bypass.**
`C:copilot` is non-absolute *and* contains no separator, so a naive predicate
would classify it as a bare name and pass it through with only an advisory.
But Go's `exec.LookPath` on Windows treats any string containing `:` as a
**path** rather than a `PATH` search, and `StdioConnection.Path` would then
spawn it drive-relative to the process working directory — exactly the
unchecked, CWD-relative execution the relative-path rejection exists to
prevent. It is therefore rejected explicitly, ahead of the separator test.
UNC and device-namespace paths are rejected by the explicit prefix branch ahead
of the `IsAbs` branch.

Rationale per branch:

* **Absolute** — validated as a canonical local regular executable, not a
  batch script or ADS path.
* **Relative** (`./bin/copilot`, `..\x\copilot`) — **rejected**. It is neither
  existence-checked nor containment-checked and resolves against the process
  working directory, which is attacker-influenceable in a way an operator is
  unlikely to reason about.
* **Bare name** — resolves through ambient `PATH`, so search-order hijacking
  remains an **accepted residual risk** on Windows and POSIX. A successful
  lookup receives the local executable checks, not a provenance check.
  Failed lookup produces a config advisory and a fatal adapter error.
  Empty configuration instead leaves the SDK's environment/embedded/PATH
  selection intact as described in [§7.2](#72-version-pinning).

This whole contract occupies **one** validation rule slot (rule 5), so the
compensating control does not become an unenumerated eighth check.

### 6.3 Config-sourced prompt content

`[commands]` values are operator-authored strings that become **prompts sent
to an agent**. Config is therefore a prompt-injection surface. Treat
`config.toml` as a trusted operator artifact with the same handling as code,
and never populate `[commands]` from a remote or untrusted source.

---

## 7. SDK Integration Rules (normative)

### 7.1 Anti-corruption layer

All SDK types are confined to one adapter package.

* `rpc.PermissionDecision` is documented **"Experimental: ... may change or be
  removed"**, yet it is the mandatory return type of the permission handler.
  It is therefore converted to and from an intercom-go-owned domain type in
  **exactly one file**.
* No package outside the adapter imports
  `github.com/github/copilot-sdk/go/rpc`.
* Event normalisation into §5.2 envelopes happens only in the adapter.

### 7.2 Version pinning

* Pin the module to `v1.0.11`.
* **Pinning the module does not pin the Copilot CLI, and the CLI is not
  necessarily operator-installed.** The SDK declares `SDKProtocolVersion = 3`.
  **Correction (2026-09-04, shipment 005-S / B6/B7):** the prior assumption
  that the CLI is "an unbundled, operator-installed dependency" and that
  embedding is "a deferred option" is **outdated** at the pinned version --
  the phase-C2 proving spike's `client.GetStatus(ctx)` call succeeded against
  a real runtime with no `cli_path`/`PATH` configuration supplied by the
  probe at all, and the SDK's own `ClientOptions.BaseDirectory` doc comment
  states the Go SDK "extracts the embedded CLI binary" independently of
  `PATH` resolution, configurable via the SDK's own `embeddedcli.Config.Dir`.
  Embedding is therefore **available today at this pin**, not a future
  option. The validated CLI/runtime version (`1.0.84-1`, SDK protocol `3` --
  see `docs/decisions/2026-09-04-intercom-go-c2-sdk-spike-findings.md`) must
  still be recorded and asserted at startup regardless of which resolution
  path (embedded vs. `[copilot].cli_path`) a given deployment uses; §6.2's
  `cli_path` validation contract is unaffected and remains a valid
  configuration surface for deployments that need to point at a specific,
  separately-installed CLI.
* **Version-floor semantics (057-S review).** The CLI's `-N` suffix (as in
  `1.0.84-1`) is treated with semver prerelease precedence: the final
  `1.0.84` satisfies a `1.0.84-1` floor, `1.0.84-0` does not, and a leading
  `v` or `+build` metadata is tolerated. Any other suffix fails closed as
  unparseable. The protocol pin (`3`) is a literal in the adapter, not the SDK
  constant, so an SDK bump cannot silently move it.

### 7.3 Multi-tenant hygiene

Because each process is workspace-scoped, evaluate
`ClientOptions.Mode = ModeEmpty` (no built-in tools, no
`environment_context`, telemetry off) with an explicit
`SessionConfig.AvailableTools`. `ModeEmpty` requires `BaseDirectory`,
`SessionFS`, or a `URIConnection` for persistent session state.

### 7.4 Surfaces to avoid until de-flagged

`InProcessConnection`, `Providers`/`Models` BYOK, `EnableCitations`,
`SessionLimits`, `EnableMCPApps`, `ExpAssignments`.

### 7.5 Known documentation drift

`Session.SendAndWait`'s doc comment describes a `timeout` parameter that
**does not exist**. Always pass a deadline-bearing `context`. Trust
signatures over prose.

### 7.6 C3 exit criteria and tracked divergences (011.020-T)

**C3 phase entry criteria (explicit).** Before C3 (the real production SDK
adapter) begins, both of the following must be true:

> **Status (2026-10-19, shipment 057-S / 065.007-T): DONE.** The real adapter
> now lives in `internal/agent/copilot` (domain types and the `Agent`
> interface in `internal/agent`), `internal/copilotprobe` is deleted, and the
> `copilot-sdk-boundary` depguard rule exempts exactly
> `internal/agent/copilot/*.go`. The `INTERCOM_LIVE_SDK_TESTS` convention below
> now has its consumer in `internal/agent/copilot/live_test.go` (default-deny,
> `strconv.ParseBool`, deny on parse error).

* **`internal/copilotprobe` is deleted.** It is a disposable phase-C2
  proving spike (see its own package doc); C3 supersedes it with the real
  anti-corruption-layer adapter described in §7.1. Its deletion is a C3
  entry action, not a C3-owned residual to carry forward.
* **The `depguard` Copilot-SDK-boundary allowlist is tightened.** The
  `copilot-sdk-boundary` rule in `.golangci.yml` currently exempts
  `internal/copilotprobe/*.go` specifically because that package is the
  probe's own non-test, genuine SDK importer (see
  `internal/copilotprobe/client.go`'s doc comment). Once C3's real adapter
  package exists and `internal/copilotprobe` is deleted, the allowlist
  must be re-pointed at the real adapter package (never left pointing at a
  deleted directory, and never widened to `internal/**`).

**Live-SDK test opt-in convention survives copilotprobe's deletion.** The
`INTERCOM_LIVE_SDK_TESTS` default-deny opt-in gate (011.002-T, resolves
`A0A2D049`) is a workspace-wide testing CONVENTION, not a
`copilotprobe`-owned mechanism: any future package that makes real Copilot
SDK connections in its tests (including C3's own adapter) is expected to
gate those tests behind the same environment variable and the same
default-deny semantics (`strconv.ParseBool`, deny on parse error). This
convention is recorded here -- a package-independent, durable location --
specifically so it is not lost when `internal/copilotprobe` (today's only
consumer) is deleted at C3.

**Tracked divergences (recorded, not fixed -- from 011.008-T's dropped
items).** Three findings from `8472E0A1` were dropped from 011.008-T's
scope as over-reach or unfalsifiable, and are recorded here instead as
deliberate, tracked divergences with no fix obligation attached:

* **`hasWindowsDrivePrefix` (`internal/config/validate.go`) is
  deliberately NOT GOOS-gated.** `internal/pathsafe.isRooted` IS
  GOOS-gated for its leading-backslash check (see `pathsafe.go`'s own doc
  comment), but `hasWindowsDrivePrefix` guards PORTABLE config text
  (`copilot.cli_path`), which may be authored on a different platform than
  the one that loads it. GOOS-gating it would make `cli_path = "C:evil"`
  *accepted* on Linux -- a verdict LOOSENING, not a no-op refactor (J11:
  no `Validate()` verdict becomes more permissive on any GOOS). The
  originating finding itself calls this "an inconsistency, not a defect."
* **`os.Stat` argument-order note.** Call-site argument ordering around
  `os.Stat` in `internal/pathsafe` was flagged as a minor stylistic
  inconsistency in the original finding. No functional defect was
  identified, and no fix is authorized by this note -- recorded so it is
  not silently re-discovered as new.
* **`internal/pathsafe/lexical.go` file-organization note.** The
  originating finding suggested `lexical.go`'s contents might be
  reorganized (e.g. split or relocated) for readability. No definition of
  done was ever specified for this suggestion, and reorganizing exported
  API surface without one risks an unbounded, unreviewable diff -- deferred
  indefinitely, recorded here as a documented, tracked divergence rather
  than an open action item.

---

## 8. Configuration Impact

The shipped `internal/config` package encodes the retired architecture and is
remediated by the corrective shipment. Full per-surface classification is in
the governing decision's *Shipped P2 Audit*. Summary:

* **Removed:** `[slack]`, **the entire `[acp]` section (all four fields)**,
  `host_cli_args`, `ipc_name`, `[[workspace]].channel_id`; validation rules 4
  and 8; the channel-routing API in `internal/config/workspace.go`
  (`ResolveChannelID`, `ResolveWorkspaceByChannelID`, and
  `WorkspaceRootForChannel` re-founded on `workspace_id`). `acp.max_sessions`
  is **deleted** (its semantics are already covered by
  `max_concurrent_sessions`, Q6); `acp.startup_timeout_seconds` is **deleted in
    C1** and re-introduced **in C3** with its first real consumer (the SDK
    `Client.Start` deadline).
    > **Amended 2026-09-04 (005-S / A2).** Previously scheduled for
    > re-introduction in C2. C2 (the Copilot SDK proving spike, shipment 005-S)
    > produces **no production consumer** — `internal/copilotprobe` is
    > explicitly disposable per its Non-Goals — so re-introducing this field in
    > C2 would ship a config surface with no reader, reproducing exactly the
    > kind of coupling C1 removed. Deferred one phase to C3, where the first
    > real `Client.Start` call exists to read it. See
    > `docs/plans/2026-09-04-intercom-go-c2-sdk-spike-plan.md` (Decisions and
    > Rationale) and
    > `docs/decisions/2026-09-04-intercom-go-implementation-design-reconciliation-deliberation.md`.
* **Renamed:** `slack_detail_level` → `operator_detail_level`.
* **Migrated:** `host_cli` → `[copilot].cli_path`. Empty bypasses explicit
  resolution in `pathsafe.ResolveCLIPath` through an early return, leaving
  SDK child-process selection to `COPILOT_CLI_PATH`, then the embedded CLI
  when available, then `copilot` on `PATH`. `Adapter.Start` uses `GetStatus`
  and `assertRuntime` for the version/protocol gates, not path validation;
  see [§7.2](#72-version-pinning).
  Non-empty values use shared `pathsafe.ResolveCLIPath`:
  `canonicalizeReparse` resolves symlinks, Windows junctions, and mapped-drive
  targets. Resolved paths must be local absolute paths; canonical UNC and
  device targets are rejected. NTFS ADS and extra-colon spellings are refused
  in resolved and canonical paths. Original, resolved/lookup, and canonical
  extensions are checked for `.bat` and `.cmd`; Unix requires an execute bit
  (`0o111`) on a regular file. An unresolved bare name is a config advisory
  but a fatal adapter error. The adapter preserves underlying I/O causes for
  `errors.Is`; both callers sanitize quoted diagnostics. See
  [§6.2](#62-copilot-cli-resolution-is-a-security-relevant-path) and
  [configuration Rule 5](../config-reference.md#validation-rules).
* **Retained:** workspace root, workspace mappings (minus `channel_id`),
  timeouts, stall, commands, `http_port`, tolerant-decode reporting.
* **Deferred:** `database`, `retention_days` — pending the persistence
  decision (D7), which this revision deliberately does not make. Note D4a's
  session pointer is **not** this store.

**Post-change validation contract: exactly 7 rules** — (1)
`max_concurrent_sessions` non-zero; (2) `default_workspace_root` set and
canonicalizes; (3) `workspace_id` non-empty; (4) `workspace_id` unique; (5)
**`cli_path` well-formed** (empty | resolvable bare name or advisory |
canonical local regular executable; UNC/device-namespace, relative,
ADS/extra-colon, and batch paths rejected — one rule, resolved per §6.2); (6) `[[workspace]].path`
canonicalizes; (7) `database.path` has no `..` segment. Rules 4 and 8 are
removed and rule 6's presence check is **eliminated** (not relaxed), so it
drops out of the enumeration entirely: 10 − 2 − 1 = 7.

**New `[remote]` validation rule group (decided 2026-10-19, ADR MVP-2 and
MVP-3; implemented in `internal/config` by shipment 058-S).** The seven-rule
contract above is unchanged. `[remote]` is a separate group run inside
`Validate()` after rule 7, in the order `token_lifetime_seconds`,
`allowed_origins`, `allowed_hosts`, `max_connections`. Fields:
`token_lifetime_seconds` (integer, 60 to 86400, default 14400);
`allowed_origins` (list of exact `scheme://host[:port]` origins, default empty,
wildcards rejected); `allowed_hosts` (list of hosts with an optional port,
default empty, wildcards rejected); `max_connections` (integer from 1 to 1024,
default 8); `remote_approve_destructive` (boolean, default `false`). Entries
must be in canonical form (lowercase, no trailing dot, default port omitted
from origins) and validation rejects any other spelling, so duplicate
detection is exact. Config also rejects any credential-shaped key under
`[remote]`, because credentials never come from `config.toml`; that screen
needs the raw key set, so it runs in `Decode`/`Load` before `Validate` and
fails closed. `[remote]` is a closed section: after the credential screen,
`Decode` rejects any other unknown key at or below `[remote]` (still reported
in `Report.UnknownKeys`, never echoing values). `allowed_hosts` and
`allowed_origins` reject hexadecimal IPv4 forms (`0x7f.0x1`, `0x7f000001`) as
well as octal and abbreviated ones; only canonical dotted-quad IPv4 is
accepted. `DefaultRemoteMaxConnections` (8) is exported and locked by test to
`hub.DefaultMaxRemote`.

**Security note carried forward:** the shipped example contains
`host_cli_args = ["--dangerously-skip-permissions"]`. Under this architecture
permission handling is a core product responsibility (§5.4). That example is
removed as part of the remediation.

---

## 9. Non-Goals

> **MVP pointer (2026-10-19).** The MVP primary scenario and its scope cut are
> recorded in [`docs/product-specs/intercom-go-mvp-primary-scenario.md`](../product-specs/intercom-go-mvp-primary-scenario.md)
> and [ADR MVP-1](../decisions/2026-10-19-intercom-go-mvp-adr-1-scope-and-session.md).
> Non-goals below apply to the MVP as written; the SPA remains a non-goal and the
> MVP remote surface is the documented authenticated WebSocket protocol plus a Go
> reference client.

* SPA framework selection or SPA implementation.
* Any ACP protocol implementation.
* Slack support of any kind.
* A persistence schema (deferred).
* Parity with the Rust `agent-intercom` implementation. That repository is
  **historical reference only**, not a behavioural oracle for operator UI,
  transport, configuration, or credentials.
* **RC-2 — Sidecar process supervision over Named Pipes / IPC.** Rejected for
  now (deferred as **Q7**, see §9.1 below): inverts the decided supervision
  topology, spans three repositories with no authorization, and is
  Windows-only against a cross-platform posture.
* **RC-3 — React / iOS / VAPID web-push re-introduction.** Rejected: directly
  contradicts the 2026-09-04 correction's UI and transport decisions.
* **RC-5 — Clean-room ephemeral `_stage`/`_ship` delegation engine.** Deferred
  to ≥ C9 (tracked as Q6): presumes an unresolved sessions-per-process
  decision.
* **RC-6 — Fail-closed circuit breaker performing automated `git reset` /
  stash writes against the operator's checkout.** Deferred, with the risk
  flagged as **R8** (see §9.1): if revived, any automated convergence
  remediation must target a dedicated worktree or branch, never the
  operator's own checkout.

### 9.1 Deferred and adoptable material register

Recorded here (rather than left to survive only in the IMPL-DESIGN
candidate document,
`docs/design-docs/intercom-architecture-implementation-design.md` --
untracked at the time this register was first written, now tracked and
preserved per A1, but still non-governing per D11) per decision D14:

| ID | Item | Disposition | Source |
|---|---|---|---|
| **Q7** | How intercom reaches workspace tooling (`agent-engram`, `graphtor-docs`, `backlogit`) — transport undecided (Named Pipes / IPC was proposed via RC-2 and rejected for now) | Open question, future deliberation | RC-2; IMPL-DESIGN §2 |
| **R8** | An automated fail-closed circuit breaker performing `git reset` or stash writes could destroy operator work if revived | Risk, flagged; deferred with RC-6 | RC-6; IMPL-DESIGN §4.2 |
| Event bus (adoptable) | Central unidirectional fan-out event bus: strict payload typing, buffered channels, `context.Context` cancellation, timeout thresholds so a dropped mobile connection never stalls the SDK loop | **Adoptable** — carries forward into design rev 3 (C5–C11 planning); materially consistent with and sharpens §4 (Concurrency), §5.2 (event envelope), and §5.5 (WebSocket backpressure) | IMPL-DESIGN §7, Phase 3 "Telemetry & State Bus", step 8 |
| TUI layout (adoptable) | Bubble Tea Elm architecture (`tea.Model`/`Update`/`View`), `lipgloss` 2D layout, intervention modals | **Adoptable** — consistent with and adds useful layout detail beyond §2's stack (`bubbletea` + `lipgloss` + `bubbles/viewport`) | IMPL-DESIGN §6.1 |

### 9.2 Terminology (D12)

The acronym **"ACP"** is retired as a product term **in both expansions** —
*Agent Client Protocol* and *Agent Control Plane* — per decision D12
(`docs/decisions/2026-09-04-intercom-go-implementation-design-reconciliation-deliberation.md`).
Use "control plane" in prose where needed; the acronym itself must never
appear as a Go identifier, a TOML key, or any other code/config surface in a
governing artifact. The retired term survives only inside the preserved,
non-governing IMPL-DESIGN candidate document (its title and body predate this
decision and are left unmodified per D11).
