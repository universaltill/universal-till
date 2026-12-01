#!/usr/bin/env bash
#
# The cryptovision TSE driver (build tag `tsecryptovision`) and the TSE
# simulator (`tsesim`) must not reach a release build or a store package
# (ADR-0229 Decision 2 and 6; the licence review, O-5, is not recorded yet).
# Both packages also fail to compile when the `release` tag is set, but that
# only protects builds that set it: this guard fails any build definition
# that names either tag outside a `go test` / `go vet` line of a CI workflow.
#
# Scans the same build definitions as guard-release-key-stamped.sh plus
# Dockerfile and mobile build scripts. A comment line is not a use.
# Usage: guard-tse-driver-tags.sh [repo-root]
set -euo pipefail

ROOT="${1:-$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)}"
cd "${ROOT}"

files=()
for f in Makefile .goreleaser.yaml Dockerfile android/app/build.gradle.kts; do
  [ -f "$f" ] && files+=("$f")
done
while IFS= read -r -d '' f; do files+=("$f"); done < <(find .github/workflows packaging scripts mobile -type f \( -name '*.yml' -o -name '*.yaml' -o -name '*.sh' -o -name 'Makefile' \) ! -name 'guard-tse-driver-tags*' -print0 2>/dev/null)

fail=0
for f in "${files[@]}"; do
  while IFS=: read -r line text; do
    trimmed="${text#"${text%%[![:space:]]*}"}"
    case "${trimmed}" in
      '#'* | '//'*) continue ;;
    esac
    case "${f}" in
      .github/workflows/*)
        # A test/vet line is exempt only when it builds nothing else: a chained
        # `go test ... && go build -tags tsesim` is still a build line.
        if grep -Eq '(^|[[:space:]])go (test|vet)([[:space:]]|$)' <<<"${text}" &&
          ! grep -Eq '(go (build|install)|gomobile|goreleaser)' <<<"${text}"; then continue; fi
        ;;
    esac
    echo "❌ ${f}:${line}: names build tag tsecryptovision/tsesim outside a CI go test/go vet line (ADR-0229: no release or store build may link the TSE driver or simulator)" >&2
    fail=1
  done < <(grep -nE 'tsecryptovision|tsesim' "${f}" 2>/dev/null || true)
done

# The `release` build tag is what makes the compile guards bite (tse.ReleaseBuild,
# the release_guard.go files): every build definition that ships a binary must
# set it, or "the simulator can never run in a release build" is only a hope.
# (ut-docs#7327 review I5.)
if [ -f .goreleaser.yaml ]; then
  while IFS=: read -r line text; do
    case "${text}" in *release*) ;; *)
      echo "❌ .goreleaser.yaml:${line}: build flags do not set the \`release\` tag (ADR-0229 Decision 6)" >&2
      fail=1 ;;
    esac
  done < <(grep -nE '^[[:space:]]+flags:' .goreleaser.yaml || true)
fi
for f in .github/workflows/release.yml .github/workflows/nightly.yml; do
  [ -f "${f}" ] || continue
  while IFS=: read -r line text; do
    case "${text}" in *'/dev/null'* | *release*) continue ;; esac
    echo "❌ ${f}:${line}: a shipped go build does not set the \`release\` tag (ADR-0229 Decision 6)" >&2
    fail=1
  done < <(grep -nE '^[[:space:]]*[A-Z_=0-9 ]*go build ' "${f}" || true)
done
if [ -f android/app/build.gradle.kts ] && grep -q '"bind"' android/app/build.gradle.kts &&
  ! grep -Eq '"-tags",[[:space:]]*"[^"]*release' android/app/build.gradle.kts; then
  echo "❌ android/app/build.gradle.kts: gomobile bind does not set the \`release\` tag (ADR-0229 Decision 6)" >&2
  fail=1
fi

if [ "${fail}" -ne 0 ]; then exit 1; fi
echo "✓ no build definition links the TSE driver or simulator"
