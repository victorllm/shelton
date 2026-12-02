#!/usr/bin/env bash
# Upgrade smoke test for the v1.0 release.
#
# Verifies, on the host platform:
#   1. a synthetic previous release installs into an empty profile;
#   2. the v1.0.0 archive upgrades the profile in place via install.sh;
#   3. the binary and version change while config.yaml, .env and memories
#      survive byte-for-byte;
#   4. the upgraded profile still passes doctor;
#   5. backup/restore after the upgrade preserves the memory marker.
#
# Usage: bash scripts/upgrade-smoke.sh
#
# Environment: DIST, UPGRADE_SMOKE_OLD_VERSION, UPGRADE_SMOKE_NEW_VERSION.
set -euo pipefail

cd "$(dirname -- "${BASH_SOURCE[0]}")/.."

old_version=${UPGRADE_SMOKE_OLD_VERSION:-v0.9.0-upgrade-smoke}
new_version=${UPGRADE_SMOKE_NEW_VERSION:-v1.0.0}
dist=${DIST:-dist}
root=$(mktemp -d "${TMPDIR:-/tmp}/shelton-upgrade-smoke.XXXXXX")

cleanup() {
	rm -rf -- "$root"
}
trap cleanup EXIT

die() {
	printf 'upgrade-smoke: %s\n' "$*" >&2
	exit 1
}

note() {
	printf '==> %s\n' "$*"
}

sha256_of() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | awk '{print $1}'
	else
		shasum -a 256 "$1" | awk '{print $1}'
	fi
}

case "$(uname -s)" in
Linux) goos=linux ;;
Darwin) goos=darwin ;;
*) die "unsupported OS: $(uname -s)" ;;
esac
case "$(uname -m)" in
x86_64 | amd64) goarch=amd64 ;;
arm64 | aarch64) goarch=arm64 ;;
*) die "unsupported architecture: $(uname -m)" ;;
esac

ensure_release() {
	local version=$1 dir=$2 archive
	archive="$dir/shelton_${version}_${goos}_${goarch}.tar.gz"
	if [[ -f "$archive" && -f "$dir/SHA256SUMS" ]]; then
		return 0
	fi
	note "building $version into $dir"
	bash scripts/release.sh --version "$version" --commit upgrade-smoke \
		--date "$(date -u +%Y-%m-%dT%H:%M:%SZ)" --out "$dir" >/dev/null
	[[ -f "$archive" && -f "$dir/SHA256SUMS" ]] ||
		die "release build did not produce $archive"
}

ensure_release "$new_version" "$dist"
old_dist="$root/dist-old"
new_dist=$(CDPATH= cd -- "$dist" && pwd)
ensure_release "$old_version" "$old_dist"
old_dist=$(CDPATH= cd -- "$old_dist" && pwd)

cp install.sh "$root/install.sh"
home="$root/home"
bin_dir="$root/bin"
[[ ! -e "$home" ]] || die "clean home already exists"
mkdir -p "$root/workspace"

note "installing $old_version into a clean profile"
HOME="$root/fake-home" bash "$root/install.sh" \
	--version "$old_version" \
	--base-url "file://$old_dist" \
	--home "$home" \
	--bin-dir "$bin_dir" >/dev/null
[[ -x "$bin_dir/shelton" ]] || die "old release did not install a binary"
old_out=$("$bin_dir/shelton" version)
[[ "$old_out" == *"$old_version"* ]] ||
	die "expected $old_version before upgrade, got: $old_out"
SHELTON_HOME="$home" "$bin_dir/shelton" doctor --home "$home" >/dev/null

printf '\n# upgrade-smoke-preserved\n' >>"$home/config.yaml"
printf '\n# upgrade-smoke-preserved\n' >>"$home/.env"
mkdir -p "$home/memories"
printf '# MEMORY\n\nupgrade smoke memory marker\n' >"$home/memories/MEMORY.md"
chmod 600 "$home/config.yaml" "$home/.env" "$home/memories/MEMORY.md"

config_before=$(sha256_of "$home/config.yaml")
env_before=$(sha256_of "$home/.env")
memory_before=$(sha256_of "$home/memories/MEMORY.md")

note "upgrading to $new_version"
HOME="$root/fake-home" bash "$root/install.sh" \
	--version "$new_version" \
	--base-url "file://$new_dist" \
	--home "$home" \
	--bin-dir "$bin_dir" >/dev/null
new_out=$("$bin_dir/shelton" version)
[[ "$new_out" == *"$new_version"* ]] ||
	die "expected $new_version after upgrade, got: $new_out"

[[ "$(sha256_of "$home/config.yaml")" == "$config_before" ]] ||
	die "upgrade modified config.yaml"
[[ "$(sha256_of "$home/.env")" == "$env_before" ]] ||
	die "upgrade modified .env"
[[ "$(sha256_of "$home/memories/MEMORY.md")" == "$memory_before" ]] ||
	die "upgrade modified memories/MEMORY.md"
for path in "$home/config.yaml" "$home/.env" "$home/memories/MEMORY.md"; do
	mode=$(stat -c %a "$path" 2>/dev/null || stat -f %Lp "$path")
	[[ "$mode" == "600" ]] || die "$path mode = $mode, want 600 after upgrade"
done
SHELTON_HOME="$home" "$bin_dir/shelton" doctor --home "$home" >/dev/null

note "checking backup and restore after upgrade"
backup="$root/upgraded-profile.tar.gz"
SHELTON_HOME="$home" "$bin_dir/shelton" backup --home "$home" --out "$backup" >/dev/null
restored="$root/restored"
mkdir -p "$restored"
SHELTON_HOME="$restored" "$bin_dir/shelton" restore --home "$restored" --from "$backup" --yes >/dev/null
SHELTON_HOME="$restored" "$bin_dir/shelton" doctor --home "$restored" >/dev/null
grep -q 'upgrade smoke memory marker' "$restored/memories/MEMORY.md" ||
	die "restore did not preserve memories/MEMORY.md"
grep -q 'upgrade-smoke-preserved' "$restored/config.yaml" ||
	die "restore did not preserve config.yaml"

printf 'upgrade-smoke: PASS (%s/%s, %s -> %s)\n' "$goos" "$goarch" \
	"$old_version" "$new_version"
