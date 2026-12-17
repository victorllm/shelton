# Canonical Core Contracts and Compatibility Boundaries

Core packages accept canonical Shelton types only. Compatibility is converted at
these boundaries:

- `skill/importer`: Hermes/Claude frontmatter normalization + double scan.
- `acp`: legacy `acp_/sl_/sid_` id encoding, protocol errors, permission bridge.
- `localapi`: constructor adapters for legacy Runtime callers; handlers use contract.
- `gateway`: platform event/principal/route normalization.
- `config`: legacy config field normalization and diagnostics.
- client adapters: old-serve feature probing and explicit upgrade errors.

## Session identity boundary

Session segments and session bindings are internal storage details. The
canonical public identity is the stable session id (the conversation root
session segment id):

- `internal/store/sqlite` owns root/segment/binding resolution (`PublicSessionID`,
  `StableSessionIDForEvent`, `ActiveSegment`);
- `internal/contract.SessionRef` exposes only stable/public session fields
  (`ID`, `Key`, workspace/model/status/queue/approval metadata);
- Local API, ACP, CLI, Dashboard and gateway adapters never interpret segment
  or binding fields; legacy segment ids, conversation ids, binding keys and
  `acp_/sl_/sid_` inputs are accepted only by boundary resolvers;
- `internal/app` owns the internal session state (`ActiveSegmentID`,
  `ConversationID`, parent segment/binding details) and converts it once at
  the contract/public DTO boundary.

## Public field visibility

| Layer | Internal ids visible? | Examples |
|---|---|---|
| Public/user output | No | Local API public responses, SSE, Dashboard JSON, ACP responses, default CLI text |
| Admin/audit output | Yes, intentionally | audit JSONL, doctor/debug diagnostics, session delete plan, internal search JSON |
| Internal storage | Yes | SQLite sessions/session_bindings, gateway route keys, event delivery segment ids |

Public responses use a stable `session_id` (the conversation root segment id)
that survives compression/resume; fork creates a new conversation and stable id.
`conversation_id`, `active_session_id`, `parent_session_id`, segment lineage,
bindings and ACP `conversationId` do not cross public JSON boundaries.

### Public field whitelist (v1.27.0)

| Surface | Allowed public fields |
|---|---|
| Local API session status | `key`, `session_id`, `state`, `queue_mode`, `queued`, `model`, `workspace`, `status`, `messages`, `pending_approvals` |
| Local API resolve | `session_id`, `session_key`, `source`, `status`, `active` |
| Local API submit | `key`, `session_id`, `queued` |
| Local API messages | `key`, `session_id`, `messages` |
| Local API lifecycle | `session_id`, `session_key`, `created`, `followed_compression`, `message_count`, `archived` |
| Local API model | `model`, `session_id`, `provider`, `source`, `busy`, `archived`, `model_info`, `last_turn` |
| Local API command | `key`, `session_id`, `outcome`, `name`, `text`, `rejection`, `error_code`, `retry_after_ms`, `queued`, `queue_mode` |
| SSE event | `type`, `at`, `session_id`, `turn_id`, `tool_call_id`, `tool_name`, `text`, `status`, `usage`, `error`, `data` |
| ACP lifecycle | `sessionId`, `sessionKey`, `workspace`, `followedCompression`; fork also `messages`; archive/unarchive `archived` |
| Dashboard session list/detail | `id`, `conversation_kind`, `conversation_title`, `live`, `archived`, `source`, `model`, `status`, `started_at`, `ended_at`, `end_reason`, `message_count`, `tool_call_count`, `usage`, `queue`, `messages`, `truncated` |
| CLI `session list` JSON | `id`, `conversation_kind`, `title`, `source`, `model`, `status`, `started_at`, `ended_at`, `end_reason`, `message_count`, `tool_call_count`, `usage` |

These sets are enforced by whitelist tests in `internal/localapi`,
`internal/app`, `internal/acp`, and `cmd/shelton`.

### Legacy input compatibility

Legacy identifiers remain accepted at boundary resolvers:

- old active/compressed segment ids (`sess-*`);
- conversation ids;
- session binding keys (`cli:local:*`, `acp:local:*`, gateway route keys);
- ACP id schemes `acp_`, `sl_`, `sid_`.

New clients should use the stable `session_id` (or session key where a routing
key is required).


## v1.35 Target Correctness and Boundary Contracts

This section freezes the architectural invariants that v1.35 must enforce. It is
normative for the implementation tasks in `docs/v1.35-plan.md`.

### TurnDelivery state machine

A gateway delivery is a durable record created before an external inbound item
is acknowledged as handled. It survives process restarts and is not derived
from the in-memory session event bus.

States:

- `accepted` — inbound message accepted and linked to a durable session queue id.
- `running` — the queued message was claimed and its turn started.
- `result_ready` — the turn reached a terminal state and recorded the final
  message or deterministic failure summary.
- `outbox_queued` — the outbound reply was written to `gateway_outbox`.
- `delivered` — the outbox row reached a terminal successful state.
- `failed` / `canceled` — terminal states with a bounded, redacted summary.

Invariants:

- `queue_message_id` is unique per delivery; replay must be idempotent.
- A delivery must never move backwards; every transition is a conditional SQL
  update with the expected previous state.
- Persisting the final assistant message and `result_ready` happen in one
  SQLite transaction.
- The session event bus may wake workers and drive UI updates, but losing an
  event must not lose a reply or skip an outbox row.
- Recovery scans non-terminal deliveries and is safe to run concurrently with a
  new runtime start.

### Capability policy contract

Tool execution has one policy decision point. A `CapabilityRequest` carries the
session, principal/origin, workspace, tool name, normalized arguments and the
execution backend capability. The policy returns one of `allow`, `deny`,
`require_approval` or `blocked`.

Invariants:

- Individual tools do not call the approval broker directly.
- Hard blacklists and protected-path rules are evaluated by the policy gate.
- Execution backends advertise `host`, `container` or `ssh` isolation; the
  policy decides whether isolation substitutes for host approval.
- Every decision records the config revision and produces one audit event.

### Resource scope hierarchy

Resources have explicit ownership: profile -> workspace -> session -> turn.
Process managers and interactive state are session-owned; execution
environments, checkpoints and tool stacks are workspace- or stack-owned with
reference counting; MCP configuration is process-wide and exposed through
versioned, immutable tool snapshots. A session may not list, signal or mutate
another session's processes or checkpoints merely because both use the default
workspace.

### Package dependency rules

- Domain packages (`agent`, `session`, `tool`, `gateway`, `contract`, `model`)
  do not import `store/sqlite`.
- Application service packages depend on consumer-side ports, not concrete
  SQLite types.
- Entry adapters (`localapi`, `acp`, dashboard) do not import `internal/app`.
- `internal/app` is the only composition root; runner/tool-stack construction
  happens in one execution-stack factory.
- Compatibility wrappers may not be reintroduced to hide boundary violations.


## v1.36 Delivery, Audit and Ownership Contracts

- TurnDelivery and gateway_outbox are linked by durable ids (`delivery_id`/`outbox_id`).
  A delivery is claimable with a lease and reaches `delivered`, `failed` or `canceled`
  only through an atomic outbox terminal transition.
- Approval notifications have a durable route/state record; external channels deliver
  them from the database, not from an in-memory session subscription.
- Audit writes use one canonical SQLite transaction. JSONL is an asynchronous export
  with a cursor and never a read source or a request-path dependency.
- Session lifecycle transitions have a single owner (`SessionLifecycle`) and all
  identifier resolution passes through one `SessionResolver`.
- Persistence ports are consumer-side interfaces. Production app service packages do
  not import `store/sqlite`; only the composition root and an explicit storage adapter
  may reference concrete SQLite types.
- The tool Registry requires a policy authorizer; tools do not invoke the approval
  broker directly. Profile-mutating commands acquire the profile lock.


## v1.37 Policy V2 Contract

Policy V2 makes one PolicyEngine the only allow/deny decision point.

- Tools describe facts through immutable `Descriptor` and `Resources`; they do
  not return RiskSafe/RiskDangerous or RequiresApproval conclusions.
- Every tool implements `Prepare`, producing a normalized resource set plus a
  private execution closure bound to a stable `RequestHash`.
- `ExecutionScope` (session, turn, principal, origin, workspace, config
  revision, tool snapshot and backend capabilities) is passed explicitly and
  injected by the execution stack, never forged by a tool.
- Evaluators return independent constraints; aggregation is monotonic:
  `blocked > deny > require_approval > allow`. An allow rule cannot clear a
  hard block or deny.
- `PolicyEngine` returns only final `allow`, `deny` or `blocked`. Approval is
  an internal stage; the approval service only handles UI, waiting, timeout and
  grant state.
- Docker isolation may waive only host-approval constraints marked waivable.
  Hard blacklists, protected paths, network blocks and explicit denies are
  never waived.
- PathGuard, NetGuard and process ownership checks are execution-time
  enforcement. They may only narrow a policy allow and must fail closed on a
  resource mismatch; they are not a second allow-rule engine.
- Every decision is persisted with a rule ID, request hash, config revision,
  tool snapshot version and approval ID when applicable, without secrets or
  raw command/URL payloads.

### v1.37 Final Enforcement

- `tool.Registry.Register` rejects tools without `PolicyDescriptor` or `Prepare`;
  `tool.NewRegistry` substitutes an explicit fail-closed `DenyAllAuthorizer` when
  no PolicyEngine is supplied.
- `internal/tool/**` and `internal/mcp` production code do not import
  `internal/approval`; approval UI is reached only through `PolicyEngine`'s
  `ApprovalDecider` port after an aggregated `require_approval`.
- `ExecutionBinding` carries the authorized `Resources`, `SessionID`,
  `RequestHash` and `ConfigRevision` into the private execution closure. Each
  prepared closure verifies the binding; resource/session mismatches return
  `SECURITY_VIOLATION` and increment the hash-mismatch counter.
- PathGuard, NetGuard, process ownership checks and hard-blacklist rechecks may
  only narrow an allow; they cannot create a second permit rule.
- Each `PolicyEngine.Authorize` call records exactly one `policy.decision` in the
  canonical SQLite audit projection, and `tool_audit.decision_id` links to it.
  CLI audit query, Local API and Dashboard read the same canonical source.
