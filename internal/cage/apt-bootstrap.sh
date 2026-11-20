#!/bin/sh
# Run as root before any dependency transaction. Keep the bootstrap independent
# of python3/curl and of archive mirrors that may have triggered APT's retry bug.
set -eu
. /etc/os-release
if [ "$ID" != debian ] || [ "${VERSION_ID:-}" != 13 ]; then
  exit 0
fi
repair_dpkg() {
  dpkg_attempts=0
  while [ "$dpkg_attempts" -lt 12 ]; do
    if dpkg_err=$(env DEBIAN_FRONTEND=noninteractive dpkg --force-confdef --force-confold --configure -a </dev/null 2>&1); then
      [ -z "$dpkg_err" ] || printf '%s\n' "$dpkg_err"
      return 0
    else
      dpkg_status=$?
    fi
    case "$dpkg_err" in
      *'lock was locked'*|*'unable to lock'*|*'could not get lock'*|*'is locked by another process'*)
        dpkg_attempts=$((dpkg_attempts + 1))
        if [ "$dpkg_attempts" -lt 12 ]; then
          sleep 5
          continue
        fi
        ;;
    esac
    [ -z "$dpkg_err" ] || printf '%s\n' "$dpkg_err" >&2
    return "$dpkg_status"
  done
}
repair_dpkg
version=$(dpkg-query -W -f='${Version}' apt)
if dpkg --compare-versions "$version" ge 3.0.4; then
  exit 0
fi
printf 'Updating Debian APT %s to a version with the delayed-item memory fix...\n' "$version"
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
chmod 0755 "$stage"
mkdir -m 0755 "$stage/lists"
# HTTP also works in minimal images without a CA bundle. APT still requires the
# Debian archive signature and package hashes; no insecure options are enabled.
printf '%s\n' 'deb [signed-by=/usr/share/keyrings/debian-archive-keyring.gpg] http://deb.debian.org/debian-security trixie-security main' > "$stage/security.list"
apt_bootstrap_get() {
  if env DEBIAN_FRONTEND=noninteractive apt-get \
    -o Acquire::Retries=0 -o Acquire::http::Timeout=15 -o Acquire::https::Timeout=15 \
    -o DPkg::Lock::Timeout=60 -o APT::Update::Error-Mode=any \
    -o Dir::Etc::sourcelist="$stage/security.list" -o Dir::Etc::sourceparts=- \
    -o Dir::State::lists="$stage/lists" "$@" </dev/null; then
    return 0
  else
    status=$?
  fi
  # The same marker as agent-vm.setup.sh, so the host can name the failure.
  printf 'APT_FAILED exit=%s command=apt-get %s\n' "$status" "$*" >&2
  return "$status"
}
apt_bootstrap_get update
packages='apt libapt-pkg7.0'
if [ "$(dpkg-query -W -f='${Status}' apt-utils 2>/dev/null || true)" = 'install ok installed' ]; then
  packages="$packages apt-utils"
fi
# The package names above are fixed, and --only-upgrade preserves optional tools.
apt_bootstrap_get install -y --only-upgrade --no-install-recommends $packages
version=$(dpkg-query -W -f='${Version}' apt)
if ! dpkg --compare-versions "$version" ge 3.0.4; then
  printf 'APT is still %s; dependency installation stopped. Check the Debian security source and retry.\n' "$version" >&2
  exit 1
fi
printf 'Debian APT %s is ready.\n' "$version"
