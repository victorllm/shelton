#!/usr/bin/env bash
# Deployment smoke test for M4-02.
#
# Verifies, on the host platform:
#   1. a release archive installs through install.sh into an empty profile;
#   2. config check and the first doctor run succeed;
#   3. profile files have the documented modes;
#   4. a transient systemd --user service is restarted after SIGKILL and
#      recovered by the runtime (skipped when no user manager is available);
#   5. backup and restore work on the installed profile.
#
# Docker, launchd and clean-VM installs cannot be exercised here; docs/deploy.md
# lists them as release gates.
#
# Usage: bash scripts/deploy-smoke.sh
set -euo pipefail

cd "$(dirname -- "${BASH_SOURCE[0]}")/.."

version=${DEPLOY_SMOKE_VERSION:-v0.0.0-deploy-smoke}
dist=${DIST:-dist}
root=$(mktemp -d "${TMPDIR:-/tmp}/shelton-deploy-smoke.XXXXXX")
unit="shelton-deploy-smoke-$$"
systemd_test=0

cleanup() {
	if ((systemd_test)); then
		systemctl --user stop "$unit" >/dev/null 2>&1 || true
		systemctl --user reset-failed "$unit" >/dev/null 2>&1 || true
	fi
	rm -rf -- "$root"
}
trap cleanup EXIT

die() {
	printf 'deploy-smoke: %s\n' "$*" >&2
	exit 1
}

note() {
	printf '==> %s\n' "$*"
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

archive="$dist/shelton_${version}_${goos}_${goarch}.tar.gz"
if [[ ! -f "$archive" || ! -f "$dist/SHA256SUMS" ]]; then
	note "release archive not found; building $version"
	DEPLOY_SMOKE_BUILD_DATE=${DEPLOY_SMOKE_BUILD_DATE:-$(date -u +%Y-%m-%dT%H:%M:%SZ)}
	bash scripts/release.sh --version "$version" --commit deploy-smoke \
		--date "$DEPLOY_SMOKE_BUILD_DATE" --out "$dist" >/dev/null
fi
[[ -f "$archive" ]] || die "missing archive: $archive"
[[ -f deploy/systemd/shelton.service ]] || die "missing systemd unit"
[[ -f deploy/launchd/com.shelton.agent.plist ]] || die "missing launchd plist"
[[ -f deploy/docker-compose.yml ]] || die "missing docker-compose.yml"

if command -v systemd-analyze >/dev/null 2>&1; then
	systemd-analyze verify deploy/systemd/shelton.service >/dev/null 2>&1 ||
		die "systemd unit failed systemd-analyze verify"
fi
if command -v python3 >/dev/null 2>&1; then
	python3 - deploy/launchd/com.shelton.agent.plist <<'PY'
import plistlib
import sys

with open(sys.argv[1], "rb") as handle:
    document = plistlib.load(handle)
assert document["Label"] == "com.shelton.agent"
assert document["RunAtLoad"] is True
PY
	if python3 -c 'import yaml' >/dev/null 2>&1; then
		python3 - deploy/docker-compose.yml <<'PY'
import sys
import yaml

with open(sys.argv[1], "rb") as handle:
    document = yaml.safe_load(handle)
assert "shelton" in document["services"]
PY
	fi
fi

home="$root/home"
bin_dir="$root/bin"
workspace="$root/workspace"
mkdir -p "$workspace"
# Run a copy outside the checkout so the archive path cannot rely on the repo's
# config templates (the download install has no checkout either).
cp install.sh "$root/install.sh"

archive_basename=$(basename -- "$archive")
expected_sha=$(awk -v n="$archive_basename" '
	{nf=$2; sub(/^\*/, "", nf); if (nf == n) {print $1; exit}}' "$dist/SHA256SUMS")
[[ -n "$expected_sha" ]] || die "$archive_basename is not listed in SHA256SUMS"
tampered="$root/tampered.tar.gz"
cp "$archive" "$tampered"
printf 'tampered' >>"$tampered"
if HOME="$root/fake-home" bash "$root/install.sh" \
	--archive "$tampered" --sha256 "$expected_sha" \
	--home "$root/tampered-home" --bin-dir "$root/tampered-bin" >/dev/null 2>&1; then
	die "install.sh accepted an archive with a bad checksum"
fi

dist_abs=$(CDPATH= cd -- "$dist" && pwd)
download_home="$root/download-home"
download_bin="$root/download-bin"
note "installing through the --version/file:// download path"
HOME="$root/fake-home" bash "$root/install.sh" \
	--version "$version" \
	--base-url "file://$dist_abs" \
	--home "$download_home" \
	--bin-dir "$download_bin" >/dev/null
[[ -x "$download_bin/shelton" ]] || die "download install did not produce a binary"
[[ -f "$download_home/config.yaml" && -f "$download_home/.env" ]] ||
	die "download install did not install the config templates"

note "installing $archive into a clean profile"
HOME="$root/fake-home" bash "$root/install.sh" \
	--archive "$archive" \
	--home "$home" \
	--bin-dir "$bin_dir" >/dev/null

[[ -x "$bin_dir/shelton" ]] || die "binary was not installed"
"$bin_dir/shelton" version
for path in "$home" "$home/logs" "$home/run" "$home/memories" "$home/skills"; do
	[[ -d "$path" ]] || die "missing profile directory: $path"
	mode=$(stat -c %a "$path" 2>/dev/null || stat -f %Lp "$path")
	[[ "$mode" == "700" ]] || die "$path mode = $mode, want 700"
done
for path in "$home/config.yaml" "$home/.env"; do
	[[ -f "$path" ]] || die "missing profile file: $path"
	mode=$(stat -c %a "$path" 2>/dev/null || stat -f %Lp "$path")
	[[ "$mode" == "600" ]] || die "$path mode = $mode, want 600"
done
grep -q '^config_version: 1' "$home/config.yaml" || die "config template was not installed"

note "checking the profile with doctor"
SHELTON_HOME="$home" "$bin_dir/shelton" doctor --home "$home" >/dev/null

can_systemd=0
user_manager_state=$(systemctl --user is-system-running 2>/dev/null || true)
case "$user_manager_state" in
running | degraded)
	if command -v systemd-run >/dev/null 2>&1; then
		can_systemd=1
	fi
	;;
esac

if ((can_systemd)); then
	note "starting a transient systemd --user service"
	systemd_test=1
	systemd-run --user --unit="$unit" --collect \
		--property=Type=simple \
		--property=Restart=on-failure \
		--property=RestartSec=1 \
		--property=WorkingDirectory="$workspace" \
		--setenv=SHELTON_HOME="$home" \
		--setenv=PATH=/usr/local/bin:/usr/bin:/bin \
		--setenv=OPENROUTER_API_KEY=deploy-smoke-not-a-real-key \
		--setenv=ANTHROPIC_API_KEY=deploy-smoke-not-a-real-key \
		--setenv=OPENAI_API_KEY=deploy-smoke-not-a-real-key \
		"$bin_dir/shelton" serve >/dev/null

	wait_for_socket() {
		local i
		for i in $(seq 1 100); do
			[[ -S "$home/run/shelton.sock" ]] && return 0
			sleep 0.1
		done
		return 1
	}
	if ! wait_for_socket; then
		journalctl --user -u "$unit" --no-pager -n 40 >&2 || true
		die "serve did not create the Unix socket"
	fi
	old_pid=$(systemctl --user show -p MainPID --value "$unit")
	[[ "$old_pid" =~ ^[1-9][0-9]*$ ]] || die "cannot read the service MainPID"

	note "SIGKILLing pid $old_pid; waiting for systemd restart"
	kill -9 "$old_pid"
	new_pid=0
	for _ in $(seq 1 100); do
		new_pid=$(systemctl --user show -p MainPID --value "$unit" 2>/dev/null || true)
		if [[ "$new_pid" =~ ^[1-9][0-9]*$ && "$new_pid" != "$old_pid" ]]; then
			break
		fi
		sleep 0.1
	done
	[[ "$new_pid" =~ ^[1-9][0-9]*$ && "$new_pid" != "$old_pid" ]] ||
		die "systemd did not restart the service"
	wait_for_socket || die "restarted serve did not recreate the Unix socket"
	note "restarted as pid $new_pid"

	systemctl --user stop "$unit" >/dev/null
	systemd_test=0
else
	note "systemd --user unavailable; skipping the restart test"
fi

note "checking backup and restore"
backup="$root/profile.tar.gz"
SHELTON_HOME="$home" "$bin_dir/shelton" backup --home "$home" --out "$backup" >/dev/null
restored="$root/restored"
mkdir -p "$restored"
SHELTON_HOME="$restored" "$bin_dir/shelton" restore --home "$restored" --from "$backup" --yes >/dev/null
SHELTON_HOME="$restored" "$bin_dir/shelton" doctor --home "$restored" >/dev/null
[[ -f "$restored/state.db" ]] || die "restore did not install state.db"

printf 'deploy-smoke: PASS (%s/%s)\n' "$goos" "$goarch"
if ((!can_systemd)); then
	printf 'deploy-smoke: Docker, launchd and clean-VM installs are release gates (docs/deploy.md)\n'
fi
