// Package prompt assembles the cache-stable system prompt from identity,
// memory, skills, project context, and tool/model guidance. It also discovers
// SOUL.md and project instruction files, scans them for prompt injection, and
// encodes frozen snapshots for session persistence.
package prompt
