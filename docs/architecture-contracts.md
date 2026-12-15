# Canonical Core Contracts and Compatibility Boundaries

Core packages accept canonical Shelton types only. Compatibility is converted at
these boundaries:

- `skill/importer`: Hermes/Claude frontmatter normalization + double scan.
- `acp`: legacy `acp_/sl_/sid_` id encoding, protocol errors, permission bridge.
- `localapi`: constructor adapters for legacy Runtime callers; handlers use contract.
- `gateway`: platform event/principal/route normalization.
- `config`: legacy config field normalization and diagnostics.
- client adapters: old-serve feature probing and explicit upgrade errors.
