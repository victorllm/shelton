#!/usr/bin/env bash
# Verify documentation consistency, links, and stale claims.
set -euo pipefail
cd "$(dirname "$0")/.."

command -v python3 >/dev/null 2>&1 || {
  echo "check-docs: python3 is required" >&2
  exit 1
}

python3 - <<'PY'
from pathlib import Path
import re
import sys
from urllib.parse import unquote

root = Path.cwd()
errors = []

def fail(message: str) -> None:
    errors.append(message)

required = [
    "README.md",
    "CHANGELOG.md",
    "PLAN.md",
    "docs/README.md",
    "docs/architecture-contracts.md",
    "docs/limitations.md",
    "docs/release.md",
    "docs/doc-governance.md",
    "docs/archive/README.md",
]
for name in required:
    if not (root / name).is_file():
        fail(f"required document missing: {name}")

readme = (root / "README.md").read_text()
docs_readme = (root / "docs/README.md").read_text()
plan = (root / "PLAN.md").read_text()
changelog = (root / "CHANGELOG.md").read_text()

def match(pattern: str, text: str, name: str) -> str:
    found = re.search(pattern, text, re.MULTILINE)
    if not found:
        fail(f"cannot determine current version from {name}")
        return ""
    return found.group(1)

v_readme = match(r"当前状态：\*\*v(\d+\.\d+\.\d+)\s*已发布\*\*", readme, "README.md")
v_docs = match(r"当前版本：v(\d+\.\d+\.\d+)", docs_readme, "docs/README.md")
v_plan = match(r"当前版本基线：v(\d+\.\d+\.\d+)", plan, "PLAN.md")
v_changelog = match(r"^## \[(\d+\.\d+\.\d+)\]", changelog, "CHANGELOG.md")
versions = {v_readme, v_docs, v_plan, v_changelog}
versions.discard("")
if len(versions) > 1:
    fail(f"current version mismatch: README={v_readme} docs/README={v_docs} PLAN={v_plan} CHANGELOG={v_changelog}")

current = v_readme or v_changelog
if current:
    short = current[:-2] if current.endswith(".0") else current
    candidates = [f"docs/release-notes-v{current}.md", f"docs/release-notes-v{short}.md"]
    latest_note = next((name for name in candidates if (root / name).is_file()), "")
    if not latest_note:
        fail(f"latest release notes missing: one of {candidates}")
    elif Path(latest_note).name not in docs_readme:
        fail(f"docs/README.md does not index {Path(latest_note).name}")

# Stale claims in current docs. Archive, release notes and the governance audit
# document intentionally quote historical wording and are excluded.
excluded = {"docs/doc-governance.md", "design.md"}
stale_patterns = [
    (re.compile(r"正在实现"), "stale implementation status"),
    (re.compile(r"当前版本没有 ACP"), "stale ACP claim"),
    (re.compile(r"适用版本：v1\.|适用版本：M"), "stale version header"),
    (re.compile(r"schema 仍 v5|schema 仍为 v5"), "stale schema claim"),
]
doc_files = [root / "README.md", root / "CLAUDE.md", root / "ARCH.md", root / "design.md"] + sorted((root / "docs").glob("*.md"))
for path in doc_files:
    rel = path.relative_to(root).as_posix()
    if rel in excluded or rel.startswith("docs/release-notes-") or rel.startswith("docs/archive/"):
        continue
    text = path.read_text()
    for pattern, label in stale_patterns:
        if pattern.search(text):
            fail(f"{label} in {rel}: {pattern.pattern}")

# Canonical contract navigation must stay wired.
arch = (root / "docs/architecture-contracts.md").read_text()
for needle in ["Public field visibility", "Public field whitelist", "session_id", "conversation_id"]:
    if needle not in arch:
        fail(f"architecture-contracts.md missing canonical section/keyword: {needle}")
for architecture_doc in ["CLAUDE.md", "ARCH.md"]:
    text = (root / architecture_doc).read_text()
    if current and f"v{current}" not in text:
        fail(f"{architecture_doc} does not reference current version v{current}")
for link in [
    "./architecture-contracts.md",
    "./doc-governance.md",
    "./archive/README.md",
]:
    if link not in docs_readme:
        fail(f"docs/README.md missing required navigation link: {link}")

# Relative Markdown link validation across current and archived docs.
link_re = re.compile(r"!?\[[^\]]*\]\(([^)]+)\)")
for path in sorted(list(root.glob("*.md")) + list((root / "docs").rglob("*.md"))):
    rel_path = path.relative_to(root).as_posix()
    if rel_path.startswith("docs/archive/") and rel_path != "docs/archive/README.md":
        # Historical archive bodies keep their original relative prose; only
        # the generated archive index is link-checked.
        continue
    text = path.read_text()
    in_fence = False
    for number, line in enumerate(text.splitlines(), 1):
        if line.lstrip().startswith("```"):
            in_fence = not in_fence
            continue
        if in_fence:
            continue
        for raw_target in link_re.findall(line):
            target = raw_target.strip().strip("<>").split()[0] if raw_target.strip() else ""
            if not target or target.startswith("#") or target.startswith("/"):
                continue
            if re.match(r"^[A-Za-z][A-Za-z0-9+.-]*:", target):
                continue
            target = target.split("#", 1)[0]
            if not target:
                continue
            resolved = (path.parent / unquote(target)).resolve()
            try:
                resolved.relative_to(root.resolve())
            except ValueError:
                fail(f"link escapes repository in {path.relative_to(root)}:{number}: {raw_target}")
                continue
            if not resolved.exists():
                fail(f"broken link in {path.relative_to(root)}:{number}: {raw_target}")

if errors:
    for error in errors:
        print(f"check-docs: {error}", file=sys.stderr)
    sys.exit(1)
print(f"check-docs: PASS (v{current})")
PY
