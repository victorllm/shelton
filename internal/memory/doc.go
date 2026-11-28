// Package memory implements Shelton's bounded file memory: MEMORY.md for the
// agent's durable notes and USER.md for stable facts about the user. Files are
// human-editable and are the source of truth; the memory tool mutates them
// under a process-local lock with atomic writes.
package memory
