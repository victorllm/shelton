---
name: skill-authoring
description: Write concise, safe Shelton SKILL.md documents and their support files.
version: 1.0.0
metadata:
  shelton:
    tags: [skills, authoring, meta]
    category: meta
---

# Skill Authoring

## When to Use

Use this skill when creating a new Shelton skill or revising an existing one.
Skills are procedural knowledge loaded on demand, not executable plugins.

## Procedure

1. Create `SKILL.md` with YAML frontmatter. `name` must be a short ASCII slug and
   `description` must state what the skill does and when to use it.
2. Put optional discovery fields under `metadata.shelton`: `category`, `tags`,
   `platforms`, `requires_tools`, `requires_toolsets`, `fallback_for_tools` and
   `fallback_for_toolsets`.
3. Keep the body procedural and scannable: When to Use, Procedure, Pitfalls,
   Verification. Prefer short numbered steps over prose.
4. Put detailed material in `references/`, reusable output in `templates/`,
   helpers in `scripts/`, worked examples in `examples/`, and binary resources in
   `assets/`. Reference support files with explicit relative paths so Hub imports
   copy exactly those files.
5. Verify the result with `shelton skills list` and a fresh chat session. Use
   `skill_view` to check that the body and every referenced file load.

## Pitfalls

- Do not put secrets, tokens or private keys in a skill. Shelton scans skills
  and rejects credential material.
- Do not write instructions that try to change the agent's operating rules or
  safety boundaries; those skills are rejected by the injection scanner.
- Do not rely on absolute host paths. Skills may run on another operating
  system or inside a container.
- Do not duplicate large documentation in `SKILL.md`; link to a reference file
  instead so the index stays small.

## Verification

- `shelton skills list` shows the skill with the expected category.
- `skill_view` returns the body, and `skill_view` with each referenced path
  returns the support file.
- `shelton skills verify` still reports an intact Hub lock after editing.
