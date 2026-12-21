#!/usr/bin/env bash
# Makes sure an Ubuntu runner has an Ubuntu archive in its apt sources
# (ut-docs#8089). GitHub-hosted image ubuntu-26.04 20261207.23.1 shipped with
# only packages.microsoft.com configured, so `apt-get update` fetched nothing
# else and `apt-get install nsis` failed with "Unable to locate package".
#
# A no-op (exit 0, one log line) when the host is not Ubuntu or any apt source
# (directly, or through a mirror+file: list as GitHub images configure it)
# already names an Ubuntu archive. Otherwise writes
# <sources.list.d>/ubuntu.sources (deb822) pointing at the official archive,
# verified by the distro keyring: never trusted=yes, never unauthenticated.
# A missing keyring or codename is an error, not a guess.
#
# Usage: sudo bash scripts/ci/ensure-ubuntu-apt-sources.sh
# Self-test overrides: APT_ETC_DIR, APT_OS_RELEASE, APT_KEYRING, APT_ARCH.
set -euo pipefail

ETC="${APT_ETC_DIR:-/etc/apt}"
OSREL="${APT_OS_RELEASE:-/etc/os-release}"
KEYRING="${APT_KEYRING:-/usr/share/keyrings/ubuntu-archive-keyring.gpg}"
OUT="${ETC}/sources.list.d/ubuntu.sources"

osr() { # osr <KEY> -> value without quotes, empty when absent
  { grep -E "^$1=" "${OSREL}" 2>/dev/null || true; } | tail -n 1 | cut -d= -f2- | tr -d "\"'"
}

if [ "$(osr ID)" != "ubuntu" ]; then
  echo "ensure-ubuntu-apt-sources: not Ubuntu, nothing to do"
  exit 0
fi

HOSTS='([a-z0-9.-]*archive\.ubuntu\.com|security\.ubuntu\.com|ports\.ubuntu\.com)'
has_ubuntu_source() {
  local f m
  for f in "${ETC}/sources.list" "${ETC}"/sources.list.d/*.list "${ETC}"/sources.list.d/*.sources; do
    [ -f "${f}" ] || continue
    # Active text only (before any '#'): a commented-out entry is not a
    # source. One grep, no pipe: `grep -q` closing a pipe early would make
    # pipefail report a match as a miss.
    if grep -Eq "^[^#]*${HOSTS}" "${f}"; then
      return 0
    fi
    # Healthy GitHub images rewrite every archive URI to
    # mirror+file:/etc/apt/apt-mirrors.txt (runner-images
    # configure-apt-sources.sh); the hosts live in that list.
    for m in $(grep -oE '^[^#]*mirror\+file:[^[:space:]#]+' "${f}" | sed 's/.*mirror+file://' || true); do
      if [ -f "${m}" ] && grep -Eq "^[^#]*${HOSTS}" "${m}"; then
        return 0
      fi
    done
  done
  return 1
}

if has_ubuntu_source; then
  echo "ensure-ubuntu-apt-sources: an Ubuntu archive is already configured"
  exit 0
fi

codename="$(osr VERSION_CODENAME)"
[ -n "${codename}" ] || codename="$(osr UBUNTU_CODENAME)"
if [ -z "${codename}" ]; then
  echo "ensure-ubuntu-apt-sources: no VERSION_CODENAME/UBUNTU_CODENAME in ${OSREL}" >&2
  exit 1
fi
if [ ! -f "${KEYRING}" ]; then
  echo "ensure-ubuntu-apt-sources: keyring ${KEYRING} is missing; refusing to add an unsigned source" >&2
  exit 1
fi

arch="${APT_ARCH:-$(dpkg --print-architecture)}"
case "${arch}" in
  amd64 | i386)
    main_uri="http://archive.ubuntu.com/ubuntu"
    sec_uri="http://security.ubuntu.com/ubuntu"
    ;;
  *)
    main_uri="http://ports.ubuntu.com/ubuntu-ports"
    sec_uri="${main_uri}"
    ;;
esac

echo "::warning::apt sources on this runner list no Ubuntu archive (ut-docs#8089); adding ${main_uri} for ${codename}"
mkdir -p "$(dirname "${OUT}")"
tmp="$(mktemp "${OUT}.XXXXXX")"
cat >"${tmp}" <<EOT
Types: deb
URIs: ${main_uri}
Suites: ${codename} ${codename}-updates ${codename}-backports
Components: main restricted universe multiverse
Signed-By: ${KEYRING}

Types: deb
URIs: ${sec_uri}
Suites: ${codename}-security
Components: main restricted universe multiverse
Signed-By: ${KEYRING}
EOT
chmod 0644 "${tmp}"
mv "${tmp}" "${OUT}"
