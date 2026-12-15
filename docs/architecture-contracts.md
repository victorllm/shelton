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
