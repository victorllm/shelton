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

Public responses use a stable `session_id` that survives compression/resume;
`conversation_id`, `active_session_id`, `parent_session_id`, segment lineage,
bindings and ACP `conversationId` do not cross public JSON boundaries.
