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
