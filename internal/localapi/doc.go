// Package localapi exposes the resident runtime over a local HTTP/JSON + SSE
// endpoint. The runtime owns SQLite and every agent turn; frontends such as
// shelton attach are thin clients that only use this API (design.md §2.2).
//
// The default transport is a Unix domain socket whose file mode is 0600. A
// TCP listener is supported for platforms without Unix sockets and for
// debugging; it always requires a bearer token.
package localapi
