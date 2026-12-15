# ADR 0001: Keep a single listener per serve process

Status: accepted for v1.19.0.

## Decision

v1.19 keeps one listener per `shelton serve`: either a Unix socket or a
loopback TCP address, selected by `--socket` / `--listen`. Discovery remains a
single-line `<profile>/run/gateway.endpoint`.

## Rationale

- Both transports are already available individually.
- Browser Dashboard needs TCP; CLI/ACP can use discovery and TCP token refresh.
- Dual listener would add two auth matrices, dual lifecycle, multi-endpoint
  discovery, fallback selection and roughly double the test matrix.
- Token reuse and 401 refresh already solve long-lived ACP across restarts.

## Re-evaluate when

A concrete use case requires a local Unix client and a browser TCP client to use
the same profile simultaneously and cannot be solved by choosing one transport.
