#!/usr/bin/env bash
# Regression test for ensure-ubuntu-apt-sources.sh (ut-docs#8089). Hermetic:
# every case runs against a throwaway APT_ETC_DIR / os-release / keyring under
# one mktemp dir; nothing under the real /etc or the repo tree is touched.
set -euo pipefail
SCRIPT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/ensure-ubuntu-apt-sources.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "${TMP}"' EXIT
fails=0
n=0

ok() { echo "ok   - $1"; }
bad() { echo "FAIL - $1"; fails=$((fails + 1)); }

# new_env: fresh fixture dir; sets ETC, OSREL, KEY.
new_env() {
  n=$((n + 1))
  local d="${TMP}/case${n}"
  mkdir -p "${d}/apt/sources.list.d"
  ETC="${d}/apt"
  OSREL="${d}/os-release"
  KEY="${d}/keyring.gpg"
  : >"${KEY}"
  printf 'ID=ubuntu\nVERSION_CODENAME=resolute\n' >"${OSREL}"
  printf 'deb https://packages.microsoft.com/ubuntu/26.04/prod resolute main\n' \
    >"${ETC}/sources.list.d/microsoft-prod.list"
}

# run_script <arch>; sets OUT, RC.
run_script() {
  set +e
  OUT="$(APT_ETC_DIR="${ETC}" APT_OS_RELEASE="${OSREL}" APT_KEYRING="${KEY}" \
    APT_ARCH="${1:-amd64}" bash "${SCRIPT}" 2>&1)"
  RC=$?
  set -e
}

written() { [ -f "${ETC}/sources.list.d/ubuntu.sources" ]; }

# 1. only Microsoft source -> repaired
new_env
run_script amd64
f="${ETC}/sources.list.d/ubuntu.sources"
if [ "${RC}" -eq 0 ] && written &&
  grep -q '^URIs: http://archive.ubuntu.com/ubuntu$' "${f}" &&
  grep -q '^URIs: http://security.ubuntu.com/ubuntu$' "${f}" &&
  grep -q '^Suites: resolute resolute-updates resolute-backports$' "${f}" &&
  grep -q '^Suites: resolute-security$' "${f}" &&
  grep -q '^Components: main restricted universe multiverse$' "${f}" &&
  [ "$(grep -c '^Signed-By: '"${KEY}"'$' "${f}")" -eq 2 ] &&
  grep -q '^Types: deb$' "${f}" &&
  grep -q '::warning::' <<<"${OUT}"; then
  ok "microsoft-only dir gets a deb822 ubuntu.sources"
else
  bad "microsoft-only dir gets a deb822 ubuntu.sources (rc=${RC}): ${OUT}"
fi
if written && ! grep -qi 'trusted\|allow-insecure\|AllowInsecure' "${f}" 2>/dev/null; then
  ok "generated file never disables verification"
else
  bad "generated file mentions trusted/insecure"
fi

# 2. idempotent second run
before="$(cat "${f}")"
run_script amd64
if [ "${RC}" -eq 0 ] && [ "$(cat "${f}")" = "${before}" ] && ! grep -q '::warning::' <<<"${OUT}"; then
  ok "second run is a no-op"
else
  bad "second run is a no-op (rc=${RC}): ${OUT}"
fi

# untouched <label> <setup-command...>: pre-existing ubuntu source -> nothing written
untouched() {
  local label="$1"
  shift
  new_env
  "$@"
  run_script amd64
  if [ "${RC}" -eq 0 ] && ! written; then
    ok "${label}"
  else
    bad "${label} (rc=${RC}): ${OUT}"
  fi
}
setup_list() { echo 'deb http://archive.ubuntu.com/ubuntu resolute main' >"${ETC}/sources.list"; }
setup_dlist() { echo 'deb http://security.ubuntu.com/ubuntu resolute-security main' >"${ETC}/sources.list.d/x.list"; }
setup_deb822() { printf 'Types: deb\nURIs: http://archive.ubuntu.com/ubuntu\nSuites: resolute\nComponents: main\n' >"${ETC}/sources.list.d/other.sources"; }
setup_azure() { echo 'deb http://azure.archive.ubuntu.com/ubuntu/ resolute main' >"${ETC}/sources.list.d/azure.list"; }
setup_ports() { echo 'deb http://ports.ubuntu.com/ubuntu-ports resolute main' >"${ETC}/sources.list"; }
untouched "ubuntu entry in sources.list is left alone" setup_list
untouched "ubuntu .list in sources.list.d is left alone" setup_dlist
untouched "ubuntu deb822 .sources is left alone" setup_deb822
untouched "azure.archive.ubuntu.com mirror is left alone" setup_azure
untouched "ports.ubuntu.com entry is left alone" setup_ports

# GitHub's healthy images (runner-images configure-apt-sources.sh) rewrite
# every archive URI to mirror+file:/etc/apt/apt-mirrors.txt, which lists the
# Ubuntu hosts. That is a configured Ubuntu archive, not a broken image.
setup_mirror() {
  printf 'http://azure.archive.ubuntu.com/ubuntu/\tpriority:1\nhttps://archive.ubuntu.com/ubuntu/\tpriority:2\n' >"${ETC}/apt-mirrors.txt"
  printf 'Types: deb\nURIs: mirror+file:%s/apt-mirrors.txt\nSuites: resolute resolute-updates\nComponents: main universe\nSigned-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg\n' \
    "${ETC}" >"${ETC}/sources.list.d/ubuntu.sources"
}
setup_mirror_list() {
  printf 'http://azure.archive.ubuntu.com/ubuntu/\tpriority:1\n' >"${ETC}/apt-mirrors.txt"
  echo "deb mirror+file:${ETC}/apt-mirrors.txt jammy main" >"${ETC}/sources.list"
}
untouched_mirror() {
  local label="$1"
  shift
  new_env
  "$@"
  local snap
  snap="$(cat "${ETC}/sources.list.d/ubuntu.sources" 2>/dev/null || true)"
  run_script amd64
  if [ "${RC}" -eq 0 ] && [ "$(cat "${ETC}/sources.list.d/ubuntu.sources" 2>/dev/null || true)" = "${snap}" ] &&
    ! grep -q '::warning::' <<<"${OUT}"; then
    ok "${label}"
  else
    bad "${label} (rc=${RC}): ${OUT}"
  fi
}
untouched_mirror "deb822 mirror+file: of Ubuntu hosts is left alone" setup_mirror
untouched_mirror "one-line mirror+file: of Ubuntu hosts is left alone" setup_mirror_list

# mirror+file: pointing at a missing mirror list is not a working source
new_env
echo "deb mirror+file:${ETC}/nope.txt resolute main" >"${ETC}/sources.list"
run_script amd64
if [ "${RC}" -eq 0 ] && written; then ok "mirror+file: of a missing list does not count"; else bad "mirror+file: of a missing list does not count (rc=${RC})"; fi

# commented-out ubuntu line does not count as a source
new_env
echo '# deb http://archive.ubuntu.com/ubuntu resolute main' >"${ETC}/sources.list"
run_script amd64
if [ "${RC}" -eq 0 ] && written; then ok "commented-out ubuntu line does not count"; else bad "commented-out ubuntu line does not count (rc=${RC})"; fi

# 3. arm64 -> ports
new_env
run_script arm64
f="${ETC}/sources.list.d/ubuntu.sources"
if [ "${RC}" -eq 0 ] && written && [ "$(grep -c '^URIs: http://ports.ubuntu.com/ubuntu-ports$' "${f}")" -eq 2 ] &&
  ! grep -q 'archive.ubuntu.com\|security.ubuntu.com' "${f}"; then
  ok "arm64 uses ports.ubuntu.com for both stanzas"
else
  bad "arm64 uses ports.ubuntu.com (rc=${RC}): ${OUT}"
fi

# 4. not Ubuntu
new_env
printf 'ID=debian\nVERSION_CODENAME=bookworm\n' >"${OSREL}"
run_script amd64
if [ "${RC}" -eq 0 ] && ! written; then ok "non-Ubuntu is a no-op"; else bad "non-Ubuntu is a no-op (rc=${RC}): ${OUT}"; fi

# 5. missing keyring
new_env
rm -f "${KEY}"
run_script amd64
if [ "${RC}" -eq 1 ] && ! written && grep -q "${KEY}" <<<"${OUT}"; then
  ok "missing keyring exits 1, writes nothing"
else
  bad "missing keyring exits 1, writes nothing (rc=${RC}): ${OUT}"
fi

# 6. missing codename
new_env
printf 'ID=ubuntu\n' >"${OSREL}"
run_script amd64
if [ "${RC}" -eq 1 ] && ! written; then ok "missing codename exits 1, writes nothing"; else bad "missing codename exits 1 (rc=${RC}): ${OUT}"; fi

# 7. UBUNTU_CODENAME fallback
new_env
printf 'ID=ubuntu\nUBUNTU_CODENAME=noble\n' >"${OSREL}"
run_script amd64
if [ "${RC}" -eq 0 ] && grep -q '^Suites: noble noble-updates noble-backports$' "${ETC}/sources.list.d/ubuntu.sources"; then
  ok "UBUNTU_CODENAME fallback"
else
  bad "UBUNTU_CODENAME fallback (rc=${RC}): ${OUT}"
fi

if [ "${fails}" -ne 0 ]; then
  echo "${fails} failure(s)"
  exit 1
fi
echo "all ensure-ubuntu-apt-sources cases passed"
