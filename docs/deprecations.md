# Deprecated Paths

v1.16 introduces the internal `internal/contract` service interfaces. Existing
entry paths remain supported for compatibility and are marked deprecated for a
future removal window.

| Path | Replacement | Removal target |
|---|---|---|
| legacy gateway router (`gateway.control_plane.enabled=false`) | v2/control-plane command + inbox/outbox path | v1.17+ |
| standalone chat duplicate command handling | `contract.CommandService` | v1.17+ |
| attach client-side command fallback branches | Local API command contract | v1.17+ |
| entry-local session key/id mapping | `contract.SessionService.Resolve` | v1.17+ |
| ACP-specific lifecycle business rules | contract services through Local API adapter | v1.17+ |
| model catalog/state logic in individual adapters | `contract.ModelService` | v1.17+ |

Rules for v1.16:

- No deprecated path is deleted in this release.
- External wire formats (Local API REST/SSE, ACP, Telegram, Webhook) remain unchanged.
- New capabilities should be implemented against `internal/contract` first.
- Deprecated paths should be routed through the contract where an adapter is
  already migrated.


## v1.16 migration status

Migrated to `internal/contract`:

- Local API session submit/status/resolve/open/messages/stop/lifecycle;
- Local API events stream and command endpoint;
- Local API model catalog/state/switch;
- gateway control plane session submit/subscribe/history seed.

Still on legacy paths (v1.16 keeps compatibility):

- standalone chat command/session handling;
- attach client-side legacy command fallback;
- legacy gateway router when `gateway.control_plane.enabled=false`;
- older serve feature probing branches.

Differential test: `TestLocalAPIContractMatchesRuntime` compares contract-backed
Local API responses with direct runtime calls.


## Deprecated path metrics

`/local/metrics` exposes fixed-label counters:

```text
shelton_deprecated_path_total{path="legacy_gateway_router"}
shelton_deprecated_path_total{path="attach_legacy_fallback"}
shelton_deprecated_path_total{path="chat_legacy_handler"}
shelton_deprecated_path_total{path="acp_legacy_adapter"}
```

Labels are a fixed enum (no user-controlled values). Unknown labels are ignored.
v1.16 records the legacy gateway router path; other counters remain zero until
their adapters are migrated.

## v1.26 session identity hiding

Public surfaces expose a stable `session_id` (the conversation root segment id)
that survives compression and resume. Internal segment/binding fields are no
longer serialized:

- Local API `SessionStatus` / lifecycle: `conversation_id`, `active_session_id`;
- ACP `shelton/session/fork`: `conversationId`;
- CLI `session list/show` JSON: `conversation_id`, `parent_session_id`,
  `session_keys`, segment lineage, bindings;
- Dashboard sessions: `conversation_id`, `session_key`.

Legacy inputs remain accepted by the resolvers: old segment ids, conversation
ids, session binding keys, and ACP `acp_/sl_/sid_` ids. No schema migration is
required.

### Visibility scope

The field hiding applies to user-facing/public surfaces. Administrative and
audit outputs intentionally retain internal ids for traceability:

| Surface | Internal ids | Reason |
|---|---|---|
| Local API status/submit/messages/lifecycle/SSE/model/command | hidden | public protocol |
| ACP lifecycle responses | hidden (`conversationId` removed) | editor protocol |
| CLI `session list/show` default and JSON | hidden | user-facing view |
| Dashboard sessions/detail JSON | hidden | browser view |
| `session search --json` / `session_search` tool results | retained (`session_id` segment, `conversation_id`) | admin/read-only retrieval granularity |
| audit JSONL / `tool_audit` / delete plan / doctor diagnostics | retained | admin/audit traceability |

`session search` remains segment-granular internally; use `session list/show`
for the stable session view. See `docs/architecture-contracts.md` for the full
visibility table.
