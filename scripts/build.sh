#!/usr/bin/env bash
# cspell:ignore doub freebsd goarch goarm gonosumdb goos goproxy ldflags loong mipsle
# cspell:ignore abcdefghijklmnopqrstuvwxyz flock gohostarch gohostos riscv trimpath
# Builds mega-doub with CGO_ENABLED=0 for the given <os>/<arch> platforms, or for all of
# the list below, in RUNNER_TEMP (/tmp without it). Prints the path of each tar.xz
# archive, or of each binary with --no-archive.
set -euo pipefail
tmp="${RUNNER_TEMP:-/tmp}"
if [[ "${tmp}" != /* ]]; then
  echo "build.sh: [${tmp}] is not an absolute path" >&2
  exit 1
fi
source_path="${BASH_SOURCE[0]}"
if [[ "${source_path}" != */* ]]; then
  source_path="./${source_path}"
fi
root="$(CDPATH="" cd -- "${source_path%/*}/.." && pwd)"
# PROJECT_NAME renames the binary, the archives and every name that the binary shows.
name="${PROJECT_NAME:-mega-doub}"
# Every platform that builds with CGO_ENABLED=0; the others are left out.
platforms=(
  android/arm64
  darwin/amd64
  darwin/arm64
  freebsd/386
  freebsd/amd64
  freebsd/arm
  freebsd/arm64
  linux/386
  linux/amd64
  linux/arm
  linux/arm64
  linux/loong64
  linux/mips
  linux/mips64
  linux/mips64le
  linux/mipsle
  linux/ppc64
  linux/ppc64le
  linux/riscv64
  linux/s390x
)
# A platform not from the list, a platform given twice or an unknown option ends the
# script with code 2 before the directories and the lock are made.
archive=1
selected=()
for arg in "$@"; do
  if [[ "${arg}" == '--no-archive' ]]; then
    archive=0
    continue
  fi
  if [[ "${arg}" == -* ]]; then
    echo "build.sh: unknown option [${arg}]; the only option is --no-archive" >&2
    exit 2
  fi
  known=0
  for platform in "${platforms[@]}"; do
    if [[ "${arg}" == "${platform}" ]]; then
      known=1
    fi
  done
  if [[ "${known}" -eq 0 ]]; then
    echo "build.sh: [${arg}] is not a platform of the list in scripts/build.sh" >&2
    exit 2
  fi
  # The expansion keeps an empty list working under set -u in bash before 4.4.
  for platform in ${selected[@]+"${selected[@]}"}; do
    if [[ "${arg}" == "${platform}" ]]; then
      echo "build.sh: the platform [${arg}] is given twice" >&2
      exit 2
    fi
  done
  selected+=("${arg}")
done
if [[ "${#selected[@]}" -eq 0 ]]; then
  selected=("${platforms[@]}")
fi
# The name makes a file name, a path and a name of a variable of sh, so only ASCII fits.
# A range such as a-z or 0-9 may take more characters in some locales, so the characters
# are listed, and BASH_ENV may have set nocasematch, so it is unset before the match.
shopt -u nocasematch
lower='abcdefghijklmnopqrstuvwxyz'
alnum="${lower}0123456789"
name_pattern="^[${lower}][${alnum}]*(-[${alnum}]+)*$"
if [[ ! "${name}" =~ ${name_pattern} ]]; then
  echo "build.sh: PROJECT_NAME [${name}] is not lowercase letters and digits in words" \
    "joined by single dashes, starting with a letter" >&2
  exit 2
fi
mkdir -p "${tmp}"
# Concurrent runs take turns, so none of them replaces the files that another one uses.
exec {lock}>"${tmp}/mega-doub-build.lock"
flock "${lock}"
# A tag build takes GITHUB_REF_NAME as the version, other builds take git describe with
# .dev.<GITHUB_RUN_NUMBER>.<GITHUB_RUN_ATTEMPT>, 0 for a number that is not set.
if [[ "${GITHUB_REF_TYPE:-}" == 'tag' ]]; then
  version="${GITHUB_REF_NAME:?GITHUB_REF_NAME is not set for a tag build}"
else
  version="$(git -C "${root}" describe --tags --always --dirty)"
  version+=".dev.${GITHUB_RUN_NUMBER:-0}.${GITHUB_RUN_ATTEMPT:-0}"
fi
file_version="${version//[.\/]/_}"
commit="$(git -C "${root}" rev-parse --short HEAD)"
build="${tmp}/mega-doub-build"
out="${tmp}/mega-doub-out"
rm -rf "${build}" "${out}"
mkdir -p "${build}" "${out}"
# The package project derives the default paths, the prefix of the environment variables
# and the other names that the binary shows from its variable Name.
ldflags="-s -w -X main.version=${version} -X main.commit=${commit}"
ldflags+=" -X github.com/megalomania428/mega-doub/internal/project.Name=${name}"
# GOPROXY and GONOSUMDB come from scripts/module-proxy.sh in the environment.
"${root}/scripts/engine-mod.sh"
cd "${root}/engine"
# Only a binary of the platform of this host runs here, to check the name in --version.
# GOHOSTOS and GOHOSTARCH ignore GOOS and GOARCH set in the environment.
host="$(go env GOHOSTOS)/$(go env GOHOSTARCH)"
for platform in "${selected[@]}"; do
  os="${platform%/*}"
  arch="${platform#*/}"
  bin="${build}/${os}-${arch}/${name}"
  CGO_ENABLED=0 GOOS="${os}" GOARCH="${arch}" GOARM=7 go build -trimpath -o "${bin}" \
    -ldflags "${ldflags}" ./cmd/mega-doub
  if [[ "${os}" == 'linux' || "${os}" == 'freebsd' ]]; then
    info="$(file -b "${bin}")"
    if [[ "${info}" != *'statically linked'* ]]; then
      echo "build.sh: ${platform} is not statically linked: ${info}" >&2
      exit 1
    fi
  fi
  # A mistyped package path in -X changes nothing without an error, so the binary of
  # this host must print the name first.
  if [[ "${platform}" == "${host}" ]]; then
    if ! line="$("${bin}" --version)"; then
      echo "build.sh: ${platform} fails on --version" >&2
      exit 1
    fi
    if [[ "${line}" != "${name} "* ]]; then
      echo "build.sh: ${platform} prints [${line}] for --version without the name" \
        "[${name}] first" >&2
      exit 1
    fi
  fi
  if [[ "${archive}" -eq 0 ]]; then
    printf '%s\n' "${bin}"
    continue
  fi
  archive_path="${out}/${name}-${file_version}-${os}-${arch}.tar.xz"
  tar -C "${bin%/*}" --owner=0 --group=0 --numeric-owner --mode=0755 -cJf \
    "${archive_path}" "${name}"
  printf '%s\n' "${archive_path}"
done
