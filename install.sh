#!/usr/bin/env bash
# Install the Shelton CLI and a per-user profile from this checkout.
#
# The installer is intentionally conservative:
#   - it never overwrites an existing config.yaml or .env;
#   - it creates the profile, logs, run, memories and skills directories 0700;
#   - it writes config.yaml and .env with 0600 permissions;
#   - it does not install or start a systemd/launchd service.
#
# Usage:
#   bash install.sh [options]
#
# Options:
#   --home DIR       Profile home (default: $SHELTON_HOME or ~/.shelton)
#   --bin-dir DIR    Directory for the shelton binary (default: ~/.local/bin)
#   --binary FILE    Install a prebuilt binary instead of building from source
#   --no-build       Use the existing ./bin/shelton instead of rebuilding
#   --skip-check     Skip the post-install `shelton config check`
#   -h, --help       Show this help
set -euo pipefail

umask 077

script_dir=$(CDPATH= cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
repo_root=$script_dir

usage() {
	cat <<'EOF'
Install the Shelton CLI and a per-user profile.

Usage:
  bash install.sh [options]

Options:
  --home DIR       Profile home (default: $SHELTON_HOME or ~/.shelton)
  --bin-dir DIR    Directory for the shelton binary (default: ~/.local/bin)
  --binary FILE    Install a prebuilt binary instead of building from source
  --no-build       Use the existing ./bin/shelton instead of rebuilding
  --skip-check     Skip the post-install `shelton config check`
  -h, --help       Show this help

The script creates missing files only. Existing config.yaml and .env files are
kept as-is. It does not install a background service; run `shelton serve`
manually if you want the resident runtime.
EOF
}

die() {
	printf 'install.sh: %s\n' "$*" >&2
	exit 1
}

note() {
	printf '==> %s\n' "$*"
}

expand_path() {
	case "$1" in
	"~") printf '%s\n' "$HOME" ;;
	"~/"*) printf '%s/%s\n' "$HOME" "${1#~/}" ;;
	/*) printf '%s\n' "$1" ;;
	*) printf '%s/%s\n' "$PWD" "$1" ;;
	esac
}

: "${HOME:?HOME is not set}"
profile_home=${SHELTON_HOME:-$HOME/.shelton}
bin_dir=${XDG_BIN_HOME:-$HOME/.local/bin}
binary=
build=1
skip_check=0

while (($# > 0)); do
	case "$1" in
	--home)
		[[ $# -ge 2 ]] || die "--home requires a directory"
		profile_home=$2
		shift 2
		;;
	--bin-dir)
		[[ $# -ge 2 ]] || die "--bin-dir requires a directory"
		bin_dir=$2
		shift 2
		;;
	--binary)
		[[ $# -ge 2 ]] || die "--binary requires a file"
		binary=$2
		shift 2
		;;
	--no-build)
		build=0
		shift
		;;
	--skip-check)
		skip_check=1
		shift
		;;
	-h | --help)
		usage
		exit 0
		;;
	*)
		die "unknown option: $1 (try --help)"
		;;
	esac
done

[[ -f "$repo_root/config.example.yaml" ]] ||
	die "config.example.yaml not found; run this script from the Shelton checkout"
[[ -f "$repo_root/.env.example" ]] ||
	die ".env.example not found; run this script from the Shelton checkout"

profile_home=$(expand_path "$profile_home")
bin_dir=$(expand_path "$bin_dir")
if [[ -n "$binary" ]]; then
	binary=$(expand_path "$binary")
fi

if [[ -n "$binary" ]]; then
	[[ -x "$binary" ]] || die "binary is not executable: $binary"
	source_bin=$binary
elif ((build)); then
	command -v make >/dev/null 2>&1 ||
		die "make is required to build Shelton (or use --binary/--no-build)"
	command -v go >/dev/null 2>&1 ||
		die "Go is required to build Shelton (or use --binary/--no-build)"
	note "building Shelton from source"
	(cd "$repo_root" && make build)
	source_bin="$repo_root/bin/shelton"
else
	source_bin="$repo_root/bin/shelton"
fi
[[ -x "$source_bin" ]] ||
	die "binary not found or not executable: $source_bin"

ensure_dir() {
	local dir=$1 mode=$2
	if [[ ! -d "$dir" ]]; then
		mkdir -p "$dir"
		chmod "$mode" "$dir"
		note "created $dir ($mode)"
	fi
	[[ -w "$dir" ]] || die "directory is not writable: $dir"
}

ensure_dir "$profile_home" 0700
for sub in logs run memories skills; do
	ensure_dir "$profile_home/$sub" 0700
done
ensure_dir "$bin_dir" 0755

install_file() {
	local src=$1 dst=$2 mode=$3
	if [[ -e "$dst" ]]; then
		note "keeping existing $dst"
		return 0
	fi
	install -m "$mode" "$src" "$dst"
	note "created $dst ($mode)"
}

install_file "$repo_root/config.example.yaml" "$profile_home/config.yaml" 0600
install_file "$repo_root/.env.example" "$profile_home/.env" 0600

tmp_bin=$(mktemp "$bin_dir/.shelton.XXXXXX")
trap 'rm -f "$tmp_bin"' EXIT
install -m 0755 "$source_bin" "$tmp_bin"
mv -f "$tmp_bin" "$bin_dir/shelton"
trap - EXIT
installed="$bin_dir/shelton"
note "installed $installed"

"$installed" version

if ((!skip_check)); then
	SHELTON_HOME="$profile_home" "$installed" config check --home "$profile_home"
fi

case ":$PATH:" in
*":$bin_dir:"*) ;;
*) note "add $bin_dir to PATH before using the 'shelton' command" ;;
esac

cat <<EOF

Shelton CLI installed.
  binary:  $installed
  profile: $profile_home
  config:  $profile_home/config.yaml
  env:     $profile_home/.env

No background service was installed. Next steps:
  1. Put your provider key in $profile_home/.env, for example:
       OPENROUTER_API_KEY=...
     Then run: chmod 600 $profile_home/.env
  2. From your project directory, run:
       shelton chat
  3. After adding the key, run:
       shelton doctor --connectivity
EOF
