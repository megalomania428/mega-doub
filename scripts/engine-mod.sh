#!/usr/bin/env bash
# cspell:ignore doub duplicacy ghtj gonosumdb goproxy gotoolchain ilwl mktemp
# cspell:ignore cmzumh hqhl lcwbg modfile goversion nxadm nzia tjyf xrtv
# Generates engine/go.mod and engine/go.sum, which git does not keep, from the template
# below with go mod tidy. GOPROXY and GONOSUMDB come from scripts/module-proxy.sh.
set -euo pipefail
# A path ending in .mod gets the module file instead of engine/ and its go.sum next to it
# as .sum; engine/ then gets at most the stub go.mod, which the caller removes. A failed
# run without a path leaves the stub too: no other run can then lose it.
if [[ $# -gt 1 ]] || [[ $# -eq 1 && "${1}" != *.mod ]]; then
  echo 'engine-mod.sh: at most one argument: a path ending in .mod' >&2
  exit 2
fi
target=''
if [[ $# -eq 1 ]]; then
  target="${1}"
  if [[ "${target}" != /* ]]; then
    target="${PWD}/${target}"
  fi
fi
tmp="${RUNNER_TEMP:-/tmp}"
# go runs in engine/, where a relative path to the work directory no longer resolves.
if [[ "${tmp}" != /* ]]; then
  echo "engine-mod.sh: [${tmp}] is not an absolute path" >&2
  exit 2
fi
source_path="${BASH_SOURCE[0]}"
if [[ "${source_path}" != */* ]]; then
  source_path="./${source_path}"
fi
root="$(cd "${source_path%/*}/.." && pwd)"
module='github.com/megalomania428/mega-doub'
# The versions follow scripts/module-proxy.sh. GONOSUMDB keeps duplicacy.invalid,
# rclone.invalid and mongo-tools.invalid out of the checksum database, so these lines of
# go.sum check the integrity of the modules.
version='v3.3.0-p004'
zip_hash='/dpe+x/6Z4C5nIlwlZpFun'  # DevSkim: ignore DS173237
zip_hash+='njh5bvYXrtv5giS0TjyfE=' # DevSkim: ignore DS173237
mod_hash='TarLIjGhtjDQLeiCrMCysV'  # DevSkim: ignore DS173237
mod_hash+='PEsMJNEhrGGRzG5TELRhA=' # DevSkim: ignore DS173237
rclone_version='v1.76.0-p003'
rclone_zip_hash='q9v1DKGoHEpWG5zrCmzumh'  # DevSkim: ignore DS173237
rclone_zip_hash+='T+KT5S+B8oHo1CwNHTeWk=' # DevSkim: ignore DS173237
rclone_mod_hash='PoNZIA6Rv+01jY+WxLTz08'  # DevSkim: ignore DS173237
rclone_mod_hash+='i/QBEPz/6L5s1aD24Z5tc=' # DevSkim: ignore DS173237
mongo_version='v0.100.20-1.p002'
mongo_zip_hash='VxoStE/TcTOy1dg/BS1paAjA+n' # DevSkim: ignore DS173237
mongo_zip_hash+='/BWTsO9xHT0bLcwbg='        # DevSkim: ignore DS173237
mongo_mod_hash='ldd1lSYw4vyNYO74p/4YvROt/V' # DevSkim: ignore DS173237
mongo_mod_hash+='aCN0I8hqhlLwv/W7c='        # DevSkim: ignore DS173237
pinned=(
  "duplicacy.invalid/v3 ${version} h1:${zip_hash}"
  "duplicacy.invalid/v3 ${version}/go.mod h1:${mod_hash}"
  "rclone.invalid ${rclone_version} h1:${rclone_zip_hash}"
  "rclone.invalid ${rclone_version}/go.mod h1:${rclone_mod_hash}"
  "mongo-tools.invalid ${mongo_version} h1:${mongo_zip_hash}"
  "mongo-tools.invalid ${mongo_version}/go.mod h1:${mongo_mod_hash}"
)
go_version="$(sed -n 's/^go //p' "${root}/golang/go.mod")"
if [[ -z "${go_version}" ]]; then
  echo 'engine-mod.sh: golang/go.mod has no go line' >&2
  exit 1
fi
engine="${root}/engine"
stub="${engine}/go.mod"
work="$(mktemp -d "${tmp}/mega-doub-engine.XXXXXXXX")"
stub_text="$(printf 'module %s/engine\n\ngo %s' "${module}" "${go_version}")"
# Concurrent runs share engine/, so each one removes only the files it made itself. A
# stub that a failed run leaves is harmless and may be the only one a concurrent run sees.
new_mod=''
new_sum=''
new_stub=''
cleanup() {
  rm -rf "${work}"
  rm -f -- "${new_mod}" "${new_sum}" "${new_stub}"
}
trap cleanup EXIT
# go finds the root of the module by a go.mod, the module file itself comes from -modfile.
# The stub is linked into place whole, so a concurrent run never reads half of it. A file
# system without hard links gets a rename that does not replace a go.mod of another run.
if [[ ! -e "${stub}" ]]; then
  new_stub="$(mktemp "${engine}/go.mod.XXXXXXXX")"
  printf '%s\n' "${stub_text}" >"${new_stub}"
  chmod 644 "${new_stub}"
  if ! ln "${new_stub}" "${stub}" 2>/dev/null; then
    mv -n -- "${new_stub}" "${stub}" 2>/dev/null || true
    if [[ ! -e "${stub}" ]]; then
      echo "engine-mod.sh: cannot put the stub [${stub}] with ln or mv; go mod tidy" \
        'needs a go.mod in engine/' >&2
      exit 1
    fi
  fi
fi
mod="${work}/engine.mod"
sum="${work}/engine.sum"
log="${work}/tidy.log"
# A dependency of engine/ that these modules do not bring is one more require line with
# its exact version.
{
  printf 'module %s/engine\n\ngo %s\n\nrequire (\n' "${module}" "${go_version}"
  printf '\tduplicacy.invalid/v3 %s\n' "${version}"
  printf '\tgithub.com/rclone/rclone v1.76.0\n'
  printf '\tgithub.com/mongodb/mongo-tools v0.0.0-20261102162629-99fd6bc7140e\n'
  printf '\tgo.mongodb.org/mongo-driver/v2 v2.9.2\n'
  printf '\tgithub.com/go-sql-driver/mysql v1.11.0\n'
  printf '\tgithub.com/nxadm/tail v1.4.11\n'
  printf '\tgolang.org/x/sys v0.50.0\n'
  printf '\t%s v0.0.0-00010101000000-000000000000\n)\n\n' "${module}"
  printf 'replace %s => ../golang\n' "${module}"
  printf 'replace github.com/rclone/rclone => rclone.invalid %s\n' "${rclone_version}"
  printf 'replace github.com/mongodb/mongo-tools => mongo-tools.invalid %s\n' \
    "${mongo_version}"
} >"${mod}"
# Prints the sort key of a Go version like go1.27, go1.27.0 or go1.27rc1: major, minor,
# the kind of the release (alpha, beta, rc, final), its number and the patch. A release
# candidate is older than go1.27, which is older than go1.27.0, and sort -V gets that
# wrong. A text that is not a Go version fails.
version_key() {
  local text="${1#go}" kind=3
  text="${text%% *}"
  local re='^([0-9]+)\.([0-9]+)(\.([0-9]+))?((alpha|beta|rc)([0-9]+))?$'
  [[ "${text}" =~ ${re} ]] || return 1
  case "${BASH_REMATCH[6]}" in
  alpha) kind=0 ;;
  beta) kind=1 ;;
  rc) kind=2 ;;
  esac
  echo "${BASH_REMATCH[1]} ${BASH_REMATCH[2]} ${kind} ${BASH_REMATCH[7]:-0}" \
    "${BASH_REMATCH[4]:--1}"
}
# Succeeds when the Go version $1 is older than $2.
older_than() {
  local -a left right
  local i
  read -r -a left < <(version_key "$1") || return 1
  read -r -a right < <(version_key "$2") || return 1
  for i in 0 1 2 3 4; do
    if ((left[i] != right[i])); then
      ((left[i] < right[i]))
      return
    fi
  done
  return 1
}
# go picks its toolchain by engine/go.mod, not by -modfile, which may be older than the
# go line of golang/go.mod. GOTOOLCHAIN is <name>[+<mode>] and a bare auto or path is
# local+auto or local+path. The mode auto downloads a toolchain and the mode path looks
# for it in PATH, so with either mode and any name the Go that would run without an
# override is compared to that line. Only when it is older, tidy gets the line as the
# lowest toolchain with the same mode: a newer local Go stays, as in the other commands
# of the project, and nothing is downloaded for it. Other values stay for go to judge.
toolchain="$(cd "${work}" && go env GOTOOLCHAIN)"
mode=''
case "${toolchain}" in
auto | path) mode="${toolchain}" ;;
?*+auto | ?*+path) mode="${toolchain#*+}" ;;
esac
if [[ "${mode}" == auto || "${mode}" == path ]]; then
  if older_than "$(cd "${work}" && go env GOVERSION)" "go${go_version}"; then
    toolchain="go${go_version}+${mode}"
  fi
fi
status=0
(cd "${engine}" && GOTOOLCHAIN="${toolchain}" go mod tidy -modfile="${mod}") \
  >"${log}" 2>&1 || status=$?
cat "${log}" >&2
if [[ "${status}" -ne 0 ]]; then
  echo "engine-mod.sh: go mod tidy failed with code ${status}" >&2
  exit 1
fi
found="$(sed -n 's/^go: found \([^ ]*\) in .*/\1/p' "${log}")"
if [[ -n "${found}" ]]; then
  while IFS= read -r pkg; do
    echo "engine-mod.sh: no module of the template provides ${pkg}; add a require" \
      'line with its exact version to the template in scripts/engine-mod.sh' >&2
  done <<<"${found}"
  exit 1
fi
for line in "${pinned[@]}"; do
  if ! grep -qxF -- "${line}" "${sum}"; then
    echo "engine-mod.sh: the generated go.sum lacks the line [${line}]" >&2
    exit 1
  fi
done
if [[ -n "${target}" ]]; then
  cp "${mod}" "${target}"
  cp "${sum}" "${target%.mod}.sum"
  exit 0
fi
# A file with the same content stays as it is and keeps its modification time. The new
# files are written next to the old ones first: a failed write leaves the old pair, and
# a rename needs no free space.
if ! cmp -s "${sum}" "${engine}/go.sum"; then
  new_sum="$(mktemp "${engine}/go.sum.XXXXXXXX")"
  cp "${sum}" "${new_sum}"
  chmod 644 "${new_sum}"
fi
if ! cmp -s "${mod}" "${engine}/go.mod"; then
  new_mod="$(mktemp "${engine}/go.mod.XXXXXXXX")"
  cp "${mod}" "${new_mod}"
  chmod 644 "${new_mod}"
fi
if [[ -n "${new_sum}" ]]; then
  mv -f "${new_sum}" "${engine}/go.sum"
  new_sum=''
fi
if [[ -n "${new_mod}" ]]; then
  mv -f "${new_mod}" "${engine}/go.mod"
  new_mod=''
fi
