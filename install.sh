#!/usr/bin/env bash
# Install the Shelton CLI and a per-user profile.
#
# Two install modes are supported:
#   - release download: fetch a verified release archive by version;
#   - local checkout: build from source, reuse ./bin/shelton, or install a
#     prebuilt binary.
#
# The installer is intentionally conservative:
#   - every downloaded archive is checked against SHA256SUMS (or --sha256);
#   - it never overwrites an existing config.yaml or .env;
#   - it creates profile directories 0700 and files 0600;
#   - it does not start a systemd/launchd service.
#
# Usage:
#   bash install.sh [options]
#   curl -fsSL https://github.com/victorllm/shelton/releases/latest/download/install.sh \
#     | bash -s -- --version v1.0.0
#
# Options:
#   --version VERSION   Download a release (use "latest" for the newest tag)
#   --base-url URL      Release directory (default: GitHub releases for VERSION)
#   --archive FILE      Install from a local release archive
#   --sha256 HEX        Expected SHA-256 of the archive (otherwise use SHA256SUMS)
#   --skip-verify       Skip checksum verification (discouraged)
#   --home DIR          Profile home (default: $SHELTON_HOME or ~/.shelton)
#   --bin-dir DIR       Directory for the shelton binary (default: ~/.local/bin)
#   --binary FILE       Install a prebuilt binary instead of building from source
#   --no-build          Use the existing ./bin/shelton instead of rebuilding
#   --skip-check        Skip the post-install `config check` and `doctor`
#   -h, --help          Show this help
set -euo pipefail

umask 077

script_source=${BASH_SOURCE[0]:-}
if [[ -n "$script_source" && -f "$script_source" ]]; then
	script_dir=$(CDPATH= cd -- "$(dirname -- "$script_source")" && pwd)
else
	script_dir=$PWD
fi
repo_root=$script_dir

usage() {
	cat <<'EOF'
Install the Shelton CLI and a per-user profile.

Usage:
  bash install.sh [options]

Options:
  --version VERSION   Download a release (use "latest" for the newest tag)
  --base-url URL      Release directory (default: GitHub releases for VERSION)
  --archive FILE      Install from a local release archive
  --sha256 HEX        Expected SHA-256 of the archive (otherwise use SHA256SUMS)
  --skip-verify       Skip checksum verification (discouraged)
  --home DIR          Profile home (default: $SHELTON_HOME or ~/.shelton)
  --bin-dir DIR       Directory for the shelton binary (default: ~/.local/bin)
  --binary FILE       Install a prebuilt binary instead of building from source
  --no-build          Use the existing ./bin/shelton instead of rebuilding
  --skip-check        Skip the post-install `config check` and `doctor`
  -h, --help          Show this help

Release archives contain the executable, config.example.yaml and .env.example,
so no source checkout is needed. The script creates missing files only and
never overwrites an existing config.yaml or .env. It does not install a
background service; use deploy/systemd or deploy/launchd for that.
EOF
}

die() {
	printf 'install.sh: %s\n' "$*" >&2
	exit 1
}

note() {
	printf '==> %s\n' "$*" >&2
}

expand_path() {
	case "$1" in
	"~") printf '%s\n' "$HOME" ;;
	"~/"*) printf '%s/%s\n' "$HOME" "${1#~/}" ;;
	/*) printf '%s\n' "$1" ;;
	*) printf '%s/%s\n' "$PWD" "$1" ;;
	esac
}

fetch() {
	local url=$1 dest=$2
	case "$url" in
	https://* | file://*) ;;
	*) die "refusing non-HTTPS download URL: $url" ;;
	esac
	if command -v curl >/dev/null 2>&1; then
		curl -fsSL --proto '=https,file' --proto-redir '=https,file' -o "$dest" "$url"
	elif command -v wget >/dev/null 2>&1 && [[ "$url" == https://* ]]; then
		wget -q -O "$dest" "$url"
	else
		die "curl (or wget for HTTPS) is required for a release download"
	fi
}

sha256_of() {
	local file=$1
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$file" | awk '{print $1}'
	elif command -v shasum >/dev/null 2>&1; then
		shasum -a 256 "$file" | awk '{print $1}'
	else
		die "sha256sum or shasum is required to verify the archive"
	fi
}

validate_version() {
	[[ "$1" =~ ^[A-Za-z0-9][A-Za-z0-9._+-]*$ ]] ||
		die "version contains unsafe characters: $1"
}

resolve_latest_version() {
	local metadata=$work/latest.json tag
	fetch "https://api.github.com/repos/victorllm/shelton/releases/latest" "$metadata"
	tag=$(sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$metadata" | head -n 1)
	[[ -n "$tag" ]] || die "cannot determine the latest release tag from GitHub"
	printf '%s\n' "$tag"
}

extract_release_archive() {
	local archive=$1 dest=$2 list verbose mode rest name
	list=$work/archive.list
	verbose=$work/archive.verbose
	tar -tzf "$archive" >"$list" || die "cannot list archive: $archive"
	while IFS= read -r name; do
		case "$name" in
		shelton | config.example.yaml | .env.example) ;;
		*) die "unexpected archive entry: $name" ;;
		esac
	done <"$list"
	tar -tvzf "$archive" >"$verbose" || die "cannot inspect archive: $archive"
	while read -r mode rest; do
		[[ "$mode" == -* ]] || die "archive contains a non-regular entry: $mode $rest"
	done <"$verbose"
	mkdir -p "$dest"
	tar -xzf "$archive" -C "$dest" --no-same-owner 2>/dev/null ||
		tar -xzf "$archive" -C "$dest"
	for name in shelton config.example.yaml .env.example; do
		[[ -f "$dest/$name" && ! -L "$dest/$name" ]] ||
			die "archive is missing a regular $name"
	done
	[[ -x "$dest/shelton" ]] || die "archive executable is not executable"
}

: "${HOME:?HOME is not set}"
profile_home=${SHELTON_HOME:-$HOME/.shelton}
bin_dir=${XDG_BIN_HOME:-$HOME/.local/bin}
binary=
build=1
skip_check=0
skip_verify=0
install_version=
base_url=
archive=
expected_sha=

while (($# > 0)); do
	case "$1" in
	--version)
		[[ $# -ge 2 ]] || die "--version requires a value"
		install_version=$2
		shift 2
		;;
	--base-url)
		[[ $# -ge 2 ]] || die "--base-url requires a directory URL"
		base_url=${2%/}
		shift 2
		;;
	--archive)
		[[ $# -ge 2 ]] || die "--archive requires a file"
		archive=$2
		shift 2
		;;
	--sha256)
		[[ $# -ge 2 ]] || die "--sha256 requires a hex digest"
		expected_sha=$2
		shift 2
		;;
	--skip-verify)
		skip_verify=1
		shift
		;;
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

if [[ -n "$binary" && ( -n "$install_version" || -n "$archive" || -n "$base_url" ) ]]; then
	die "--binary cannot be combined with --version, --archive or --base-url"
fi
if [[ -n "$archive" && ( -n "$install_version" || -n "$base_url" ) ]]; then
	die "--archive cannot be combined with --version or --base-url"
fi
if [[ -n "$base_url" && -z "$install_version" ]]; then
	die "--base-url requires --version so the archive name can be resolved"
fi
if [[ -n "$expected_sha" && -z "$archive" && -z "$install_version" ]]; then
	die "--sha256 requires --archive or --version"
fi

profile_home=$(expand_path "$profile_home")
bin_dir=$(expand_path "$bin_dir")
if [[ -n "$binary" ]]; then
	binary=$(expand_path "$binary")
fi

work=$(mktemp -d "${TMPDIR:-/tmp}/shelton-install.XXXXXX")
trap 'rm -rf -- "$work"' EXIT

download_archive=0
if [[ -n "$install_version" ]]; then
	validate_version "$install_version"
	if [[ "$install_version" == "latest" ]]; then
		[[ -z "$base_url" ]] || die "--version latest needs the default GitHub base URL"
		install_version=$(resolve_latest_version)
		validate_version "$install_version"
		note "latest release is $install_version"
	fi
	if [[ -z "$base_url" ]]; then
		base_url="https://github.com/victorllm/shelton/releases/download/$install_version"
	fi
	case "$(uname -s)" in
	Linux) goos=linux ;;
	Darwin) goos=darwin ;;
	*) die "release install supports Linux and macOS; Windows users should use the zip" ;;
	esac
	case "$(uname -m)" in
	x86_64 | amd64) goarch=amd64 ;;
	arm64 | aarch64) goarch=arm64 ;;
	*) die "unsupported architecture: $(uname -m)" ;;
	esac
	archive_name="shelton_${install_version}_${goos}_${goarch}.tar.gz"
	archive="$work/$archive_name"
	note "downloading $archive_name"
	fetch "$base_url/$archive_name" "$archive"
	download_archive=1
fi

if [[ -n "$archive" ]]; then
	archive=$(expand_path "$archive")
	[[ -f "$archive" ]] || die "archive not found: $archive"
	if ((skip_verify)); then
		note "WARNING: checksum verification disabled by --skip-verify"
	else
		if [[ -n "$expected_sha" ]]; then
			expected_sha=$(printf '%s' "$expected_sha" | tr 'A-F' 'a-f')
			[[ "$expected_sha" =~ ^[0-9a-f]{64}$ ]] ||
				die "--sha256 must be a 64-character hex digest"
		else
			checksum_file="$work/SHA256SUMS"
			source_checksum=""
			if ((download_archive)); then
				fetch "$base_url/SHA256SUMS" "$checksum_file"
				source_checksum=$checksum_file
			elif [[ -f "$(dirname -- "$archive")/SHA256SUMS" ]]; then
				source_checksum="$(dirname -- "$archive")/SHA256SUMS"
			fi
			[[ -n "$source_checksum" ]] ||
				die "no SHA256SUMS next to $archive; pass --sha256 or --skip-verify"
			archive_basename=$(basename -- "$archive")
			expected_sha=$(awk -v n="$archive_basename" '
				{nf=$2; sub(/^\*/, "", nf); if (nf == n) {print $1; exit}}' "$source_checksum")
			[[ -n "$expected_sha" ]] ||
				die "$archive_basename is not listed in $source_checksum"
		fi
		actual_sha=$(sha256_of "$archive")
		[[ "$actual_sha" == "$expected_sha" ]] ||
			die "checksum mismatch for $archive (got $actual_sha, want $expected_sha)"
		note "verified SHA-256 $expected_sha"
	fi
fi

templates_dir=
source_bin=
if [[ -n "$archive" ]]; then
	extract_release_archive "$archive" "$work/extracted"
	source_bin="$work/extracted/shelton"
	templates_dir="$work/extracted"
elif [[ -n "$binary" ]]; then
	[[ -x "$binary" ]] || die "binary is not executable: $binary"
	for template in config.example.yaml .env.example; do
		[[ -f "$repo_root/$template" ]] ||
			die "$template not found; run --archive or --version for a release install"
	done
	source_bin=$binary
	templates_dir=$repo_root
elif ((build)); then
	for template in config.example.yaml .env.example; do
		[[ -f "$repo_root/$template" ]] ||
			die "$template not found; run --archive or --version for a release install"
	done
	command -v make >/dev/null 2>&1 ||
		die "make is required to build Shelton (or use --archive/--version)"
	command -v go >/dev/null 2>&1 ||
		die "Go is required to build Shelton (or use --archive/--version)"
	note "building Shelton from source"
	(cd "$repo_root" && make build)
	source_bin="$repo_root/bin/shelton"
	templates_dir=$repo_root
else
	for template in config.example.yaml .env.example; do
		[[ -f "$repo_root/$template" ]] ||
			die "$template not found; run --archive or --version for a release install"
	done
	source_bin="$repo_root/bin/shelton"
	templates_dir=$repo_root
fi
[[ -x "$source_bin" ]] ||
	die "binary not found or not executable: $source_bin"

ensure_dir() {
	local dir=$1 mode=$2
	if [[ -L "$dir" ]]; then
		die "refusing to use a symlink as a profile directory: $dir"
	fi
	if [[ ! -d "$dir" ]]; then
		mkdir -p "$dir"
		chmod "$mode" "$dir"
		note "created $dir ($mode)"
	fi
	[[ -w "$dir" ]] || die "directory is not writable: $dir"
}

ensure_dir "$profile_home" 0700
for sub in logs run memories skills skill-bundles artifacts cache curator checkpoints gateway backups; do
	ensure_dir "$profile_home/$sub" 0700
done
ensure_dir "$bin_dir" 0755

install_file() {
	local src=$1 dst=$2 mode=$3
	if [[ -e "$dst" || -L "$dst" ]]; then
		note "keeping existing $dst"
		return 0
	fi
	install -m "$mode" "$src" "$dst"
	note "created $dst ($mode)"
}

install_file "$templates_dir/config.example.yaml" "$profile_home/config.yaml" 0600
install_file "$templates_dir/.env.example" "$profile_home/.env" 0600

tmp_bin=$(mktemp "$bin_dir/.shelton.XXXXXX")
trap 'rm -f "$tmp_bin"; rm -rf -- "$work"' EXIT
install -m 0755 "$source_bin" "$tmp_bin"
mv -f "$tmp_bin" "$bin_dir/shelton"
trap 'rm -rf -- "$work"' EXIT
installed="$bin_dir/shelton"
note "installed $installed"

"$installed" version

if ((!skip_check)); then
	SHELTON_HOME="$profile_home" "$installed" config check --home "$profile_home"
	if ! SHELTON_HOME="$profile_home" "$installed" doctor --home "$profile_home"; then
		note "doctor reported issues; review the output above before starting the service"
	fi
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
  4. To run the resident runtime, see deploy/systemd, deploy/launchd or
     deploy/docker-compose.yml and docs/deploy.md.
EOF
