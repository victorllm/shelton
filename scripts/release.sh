#!/usr/bin/env bash
# Build the Shelton release artifacts.
#
# The pipeline is deliberately dependency-light and reproducible:
#   - cross-compiles Linux/macOS amd64+arm64 and Windows amd64 with CGO off;
#   - injects version, commit and build date with -ldflags;
#   - ships tar.gz (Unix) and zip (Windows) archives plus SHA256SUMS;
#   - optionally signs SHA256SUMS with a detached GPG signature;
#   - optionally builds the distroless Docker image.
#
# Usage:
#   bash scripts/release.sh [options]
#
# Options:
#   --version VERSION   Version string (default: git describe --tags --always)
#   --commit COMMIT     Commit id (default: git rev-parse --short=12 HEAD)
#   --date DATE         Build timestamp in RFC3339 UTC (default: now)
#   --out DIR           Output directory (default: dist)
#   --sign              Detach-sign SHA256SUMS with GPG (GPG_KEY selects key)
#   --docker            Build the Docker image (requires docker)
#   --image NAME        Docker image name (default: shelton)
#   -h, --help          Show this help
#
# Environment: VERSION, COMMIT, DATE, DIST, GPG_KEY, IMAGE and
# SOURCE_DATE_EPOCH override the corresponding defaults.
set -euo pipefail
export LC_ALL=C

script_dir=$(CDPATH= cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
cd "$script_dir/.."

usage() {
	cat <<'EOF'
Build the Shelton release artifacts.

Usage:
  bash scripts/release.sh [options]

Options:
  --version VERSION   Version string (default: git describe --tags --always)
  --commit COMMIT     Commit id (default: git rev-parse --short=12 HEAD)
  --date DATE         Build timestamp in RFC3339 UTC (default: now)
  --out DIR           Output directory (default: dist)
  --sign              Detach-sign SHA256SUMS with GPG (GPG_KEY selects key)
  --docker            Build the Docker image (requires docker)
  --image NAME        Docker image name (default: shelton)
  -h, --help          Show this help

Artifacts:
  shelton_<version>_<os>_<arch>.tar.gz   linux/darwin amd64+arm64
  shelton_<version>_windows_amd64.zip    windows amd64
  SHA256SUMS                             checksums of every archive
  SHA256SUMS.asc                         only with --sign

Environment overrides: VERSION, COMMIT, DATE, DIST, GPG_KEY, IMAGE,
SOURCE_DATE_EPOCH.
EOF
}

die() {
	printf 'release.sh: %s\n' "$*" >&2
	exit 1
}

note() {
	printf '==> %s\n' "$*"
}

git_value() {
	git "$@" 2>/dev/null || true
}

version=${VERSION:-$(git_value describe --tags --always --dirty)}
commit=${COMMIT:-$(git_value rev-parse --short=12 HEAD)}
date=${DATE:-$(date -u +%Y-%m-%dT%H:%M:%SZ)}
dist=${DIST:-dist}
image=${IMAGE:-shelton}
sign=0
docker=0

while (($# > 0)); do
	case "$1" in
	--version)
		[[ $# -ge 2 ]] || die "--version requires a value"
		version=$2
		shift 2
		;;
	--commit)
		[[ $# -ge 2 ]] || die "--commit requires a value"
		commit=$2
		shift 2
		;;
	--date)
		[[ $# -ge 2 ]] || die "--date requires a value"
		date=$2
		shift 2
		;;
	--out)
		[[ $# -ge 2 ]] || die "--out requires a directory"
		dist=$2
		shift 2
		;;
	--sign)
		sign=1
		shift
		;;
	--docker)
		docker=1
		shift
		;;
	--image)
		[[ $# -ge 2 ]] || die "--image requires a value"
		image=$2
		shift 2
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

: "${version:=dev}"
: "${commit:=none}"
: "${date:=unknown}"

[[ -n "$version" ]] || die "version is empty"
[[ -n "$commit" ]] || die "commit is empty"
[[ -n "$dist" ]] || die "output directory is empty"
[[ "$version" =~ ^[A-Za-z0-9][A-Za-z0-9._+-]*$ ]] ||
	die "version contains unsafe characters: $version"
[[ "$commit" =~ ^[A-Za-z0-9._-]+$ ]] ||
	die "commit contains unsafe characters: $commit"
[[ "$date" =~ ^[A-Za-z0-9:+._-]+$ ]] ||
	die "date contains unsafe characters: $date"

command -v go >/dev/null 2>&1 || die "go tool not found"
command -v tar >/dev/null 2>&1 || die "tar not found"
command -v gzip >/dev/null 2>&1 || die "gzip not found"
command -v sha256sum >/dev/null 2>&1 || die "sha256sum not found"

if [[ -n "${SOURCE_DATE_EPOCH:-}" ]]; then
	[[ "$SOURCE_DATE_EPOCH" =~ ^[0-9]+$ ]] ||
		die "SOURCE_DATE_EPOCH must be a Unix timestamp"
	epoch=$SOURCE_DATE_EPOCH
else
	epoch=$(git_value log -1 --format=%ct)
	[[ -n "$epoch" ]] || epoch=$(date +%s)
fi

if [[ -n "$(git_value status --porcelain)" ]]; then
	note "WARNING: working tree is dirty; the release version is $version"
fi

mkdir -p "$dist"
dist=$(CDPATH= cd -- "$dist" && pwd)
staging=$(mktemp -d "$dist/.release.XXXXXX")
cleanup() {
	rm -rf -- "$staging"
}
trap cleanup EXIT

ldflags="-s -w -X main.version=$version -X main.commit=$commit -X main.date=$date"
targets=(
	"linux/amd64"
	"linux/arm64"
	"darwin/amd64"
	"darwin/arm64"
	"windows/amd64"
)
archives=()

set_fixed_mtime() {
	local file=$1 stamp
	# Fixed mode and mtime make repeated builds of the same commit reproducible.
	if ! touch -d "@$epoch" "$file" 2>/dev/null; then
		stamp=$(date -u -r "$epoch" +%Y%m%d%H%M.%S 2>/dev/null) ||
			die "cannot set a fixed mtime on $file (GNU touch or BSD date required)"
		touch -t "$stamp" "$file"
	fi
}

build_one() {
	local target=$1 goos goarch name dir archive_name archive_path
	goos=${target%/*}
	goarch=${target#*/}
	name=shelton
	if [[ "$goos" == "windows" ]]; then
		name=shelton.exe
	fi
	dir="$staging/${goos}_${goarch}"
	mkdir -p "$dir"
	note "building $target"
	CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" \
		go build -buildvcs=false -trimpath -ldflags "$ldflags" \
		-o "$dir/$name" ./cmd/shelton
	chmod 0755 "$dir/$name"
	set_fixed_mtime "$dir/$name"
	# Ship the templates described by the install documentation so a download
	# install does not need the source checkout.
	install -m 0644 config.example.yaml "$dir/config.example.yaml"
	install -m 0644 .env.example "$dir/.env.example"
	set_fixed_mtime "$dir/config.example.yaml"
	set_fixed_mtime "$dir/.env.example"
	archive_name="shelton_${version}_${goos}_${goarch}"
	archive_path="$dist/$archive_name"
	if [[ "$goos" == "windows" ]]; then
		archive_name+=".zip"
		archive_path+=".zip"
		if command -v zip >/dev/null 2>&1; then
			(cd "$dir" && zip -X -q "$archive_path" .env.example config.example.yaml "$name")
		elif command -v python3 >/dev/null 2>&1; then
			note "zip not found; using python3 to create $archive_name"
			python3 - "$dir" "$archive_path" "$epoch" .env.example config.example.yaml "$name" <<'PY'
import os
import sys
import time
import zipfile

src, dst, epoch = sys.argv[1:4]
names = sys.argv[4:]
os.chdir(src)
stamp = time.gmtime(max(int(epoch), 315532800))[:6]
with zipfile.ZipFile(dst, "w") as archive:
    for name in names:
        with open(name, "rb") as handle:
            payload = handle.read()
        info = zipfile.ZipInfo(name, date_time=stamp)
        info.compress_type = zipfile.ZIP_DEFLATED
        info.external_attr = (0o755 if name.endswith(".exe") else 0o644) << 16
        archive.writestr(info, payload)
PY
		else
			die "zip or python3 is required to package Windows releases"
		fi
	else
		archive_name+=".tar.gz"
		archive_path+=".tar.gz"
		(cd "$dir" &&
			tar --sort=name --owner=0 --group=0 --numeric-owner \
				--mtime="@$epoch" -cf - .env.example config.example.yaml "$name" |
			gzip -n -9 >"$archive_path")
	fi
	archives+=("$archive_name")
}

for target in "${targets[@]}"; do
	build_one "$target"
done

host_os=$(go env GOHOSTOS)
host_arch=$(go env GOHOSTARCH)
if [[ "$host_os" != "windows" ]]; then
	host_bin="$staging/${host_os}_${host_arch}/shelton"
else
	host_bin="$staging/${host_os}_${host_arch}/shelton.exe"
fi
if [[ -x "$host_bin" ]]; then
	note "smoke: $("$host_bin" version)"
fi

note "writing SHA256SUMS"
(
	cd "$dist"
	sha256sum "${archives[@]}" >SHA256SUMS
	sha256sum -c SHA256SUMS >/dev/null
)

if ((sign)); then
	command -v gpg >/dev/null 2>&1 || die "gpg not found; cannot sign SHA256SUMS"
	note "signing SHA256SUMS with GPG"
	gpg_args=(--batch --yes --armor --detach-sign)
	if [[ -n "${GPG_KEY:-}" ]]; then
		gpg_args+=(--local-user "$GPG_KEY")
	fi
	gpg "${gpg_args[@]}" --output "$dist/SHA256SUMS.asc" "$dist/SHA256SUMS"
fi

if ((docker)); then
	command -v docker >/dev/null 2>&1 || die "docker CLI not found; cannot build the image"
	note "building Docker image $image:$version"
	docker build \
		--build-arg "VERSION=$version" \
		--build-arg "COMMIT=$commit" \
		--build-arg "DATE=$date" \
		-t "$image:$version" \
		-f Dockerfile .
fi

note "release artifacts in $dist"
ls -lh "$dist"/shelton_"${version}"_* "$dist"/SHA256SUMS*
if ((sign)); then
	note "verify signature with: gpg --verify SHA256SUMS.asc SHA256SUMS"
fi
if ((docker)); then
	note "Docker image: $image:$version"
fi
