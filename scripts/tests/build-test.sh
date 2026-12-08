#!/usr/bin/env bash
# cspell:ignore doub chmod goarch mktemp
# Checks scripts/build.sh and scripts/tests/binary-checks.sh in RUNNER_TEMP (/tmp without
# it), each run in a directory of its own.
set -euo pipefail
tmp="${RUNNER_TEMP:-/tmp}"
if [[ "${tmp}" != /* ]]; then
  echo "build-test.sh: [${tmp}] is not an absolute path" >&2
  exit 2
fi
source_path="${BASH_SOURCE[0]}"
if [[ "${source_path}" != */* ]]; then
  source_path="./${source_path}"
fi
root="$(CDPATH="" cd -- "${source_path%/*}/../.." && pwd)"
mkdir -p "${tmp}"
work="$(mktemp -d "${tmp}/mega-doub-build-test.XXXXXXXX")"
trap 'chmod -R u+w "${work}" 2>/dev/null || true; rm -rf "${work}"' EXIT
fail() {
  echo "build-test.sh: FAIL: $*" >&2
  exit 1
}
pass() {
  echo "build-test.sh: ok: $*"
}
# The Drive secrets are taken away from the runs as binary-checks.sh does it.
no_drive=(env -u MEGA_DOUB_IT_GCD_JSON -u MEGA_DOUB_IT_GCD_DRIVE)
platform="$("${no_drive[@]}" go env GOOS)/$("${no_drive[@]}" go env GOARCH)"
# Runs scripts/build.sh from the root with the arguments, RUNNER_TEMP $1 and CDPATH $2;
# the code goes to ${rc}, the output to $1.out and $1.err.
run_build() {
  local rt="$1" cdpath="$2"
  shift 2
  rc=0
  (cd "${root}" && "${no_drive[@]}" RUNNER_TEMP="${rt}" CDPATH="${cdpath}" \
    scripts/build.sh "$@") >"${rt}.out" 2>"${rt}.err" || rc=$?
}
# A platform that is not on the list and an unknown option end with code 2 and the
# message before any directory or lock is made, even with a lock file that cannot be
# written; skipped as root, which writes to it anyway.
if [[ "$(id -u)" -eq 0 ]]; then
  echo 'build-test.sh: skip: the lock file is not made unwritable: the tests run as root'
else
  for case_args in 'linux/nonexistent' '--unknown-option'; do
    rt="${work}/lock-${case_args//[\/-]/_}"
    mkdir -p "${rt}"
    : >"${rt}/mega-doub-build.lock"
    chmod 444 "${rt}/mega-doub-build.lock"
    if (: >>"${rt}/mega-doub-build.lock") 2>/dev/null; then
      fail "the lock file of [${case_args}] is writable: the rights do not apply"
    fi
    run_build "${rt}" '' "${case_args}"
    [[ "${rc}" -eq 2 ]] ||
      fail "[${case_args}] with a lock file that is not writable: code ${rc}, want 2"
    grep -q "^build.sh: .*${case_args}" "${rt}.err" ||
      fail "[${case_args}]: stderr is [$(<"${rt}.err")], want the message of build.sh"
    [[ ! -e "${rt}/mega-doub-build" && ! -e "${rt}/mega-doub-out" ]] ||
      fail "[${case_args}]: the refusal made mega-doub-build or mega-doub-out"
  done
  pass 'a foreign platform and an unknown option end with 2 and no directories made'
fi
# An exported CDPATH, . or a directory that holds scripts, changes neither the single
# line of build.sh --no-archive nor the pass of binary-checks.sh smoke.
for cdpath in . "${root}"; do
  rt="${work}/cdpath-build-${#cdpath}"
  mkdir -p "${rt}"
  run_build "${rt}" "${cdpath}" --no-archive "${platform}"
  if [[ "${rc}" -ne 0 ]]; then
    cat "${rt}.out" "${rt}.err" >&2
    fail "build.sh --no-archive with CDPATH=${cdpath}: code ${rc}, want 0"
  fi
  mapfile -t lines <"${rt}.out"
  [[ "${#lines[@]}" -eq 1 ]] ||
    fail "build.sh --no-archive with CDPATH=${cdpath}: ${#lines[@]} lines, want 1"
  [[ -f "${lines[0]}" && -x "${lines[0]}" ]] ||
    fail "build.sh --no-archive with CDPATH=${cdpath}: [${lines[0]}] is not a binary"
done
pass 'build.sh --no-archive prints one path of a binary with CDPATH set'
for cdpath in . "${root}"; do
  rt="${work}/cdpath-smoke-${#cdpath}"
  mkdir -p "${rt}"
  rc=0
  (cd "${root}" && "${no_drive[@]}" RUNNER_TEMP="${rt}" CDPATH="${cdpath}" \
    scripts/tests/binary-checks.sh smoke) >"${rt}.out" 2>&1 || rc=$?
  if [[ "${rc}" -ne 0 ]]; then
    cat "${rt}.out" >&2
    fail "binary-checks.sh smoke with CDPATH=${cdpath}: code ${rc}, want 0"
  fi
done
pass 'binary-checks.sh smoke exits with 0 with CDPATH set'
