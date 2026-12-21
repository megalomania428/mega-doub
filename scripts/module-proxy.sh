#!/usr/bin/env bash
# cspell:ignore duplicacy flock gonoproxy gonosumdb goprivate goproxy mktemp txz

# Prints GOPROXY and GONOSUMDB as NAME=value lines for export and GITHUB_ENV.
# GOPRIVATE and GONOPROXY disable the file proxies: leave them unset for
# duplicacy.invalid/v3, rclone.invalid and mongo-tools.invalid.

# Caches each release proxy under RUNNER_TEMP, or /tmp if unset.
# It downloads a missing version; scripts/engine-mod.sh checks the sums.
set -euo pipefail
base='https://github.com/megalomania428/update-graves/releases/download'
root="${RUNNER_TEMP:-/tmp}/mega-doub-modules"
# GOPROXY separates its entries with commas, the megalinter action splits PODMAN_ARGS
# on whitespace and podman -v splits on colons.
if [[ ! "${root}" =~ ^/[A-Za-z0-9/._-]+$ ]]; then
  echo "module-proxy.sh: [${root}] is not an absolute path of ASCII letters," \
    "digits and '/._-'" >&2
  exit 1
fi
mkdir -p "${root}"
# Concurrent runs take turns, so none of them replaces a proxy that another one uses.
exec {lock}>"${root}/lock"
flock "${lock}"
work=''
# Puts the proxy NAME from the archive NAME.txz of the release TAG into the root unless
# the proxy already has MODULE, the path of the zip of the module version in it.
fetch() {
  local tag="${1}" name="${2}" module="${3}"
  local proxy="${root}/${name}"
  if [[ -f "${proxy}/${module}" ]]; then
    return
  fi
  # One directory serves all downloads and is removed on exit.
  if [[ -z "${work}" ]]; then
    work="$(mktemp -d -p "${root}")"
    trap 'rm -rf "${work}"' EXIT
  fi
  curl -fsSL --retry 3 -o "${work}/${name}.txz" "${base}/${tag}/${name}.txz"
  tar -C "${work}" -xf "${work}/${name}.txz"
  if [[ ! -f "${work}/${name}/${module}" ]]; then
    echo "module-proxy.sh: ${name}.txz has no ${module}" >&2
    exit 1
  fi
  # A proxy that lost its module, such as to a cleanup of /tmp, moves away to be removed.
  if [[ -e "${proxy}" ]]; then
    mv -T "${proxy}" "${work}/${name}.stale"
  fi
  # The proxy moves in complete at once, so a run that stops halfway leaves none.
  mv -T "${work}/${name}" "${proxy}"
}
# The tags, the archives and the versions follow the versions in scripts/engine-mod.sh.
duplicacy_proxy='duplicacy-3_3_0-p003-goproxy'
rclone_proxy='rclone-1_76_0-p003-goproxy'
mongo_proxy='mongo-tools-100_20_1-p002-goproxy'
fetch 'duplicacy-v3.3.0p003' "${duplicacy_proxy}" \
  'duplicacy.invalid/v3/@v/v3.3.0-p003.zip'
fetch 'rclone-v1.76.0p003' "${rclone_proxy}" 'rclone.invalid/@v/v1.76.0-p003.zip'
fetch 'mongo-tools-v100.20.1p002' "${mongo_proxy}" \
  'mongo-tools.invalid/@v/v0.100.20-1.p002.zip'
printf 'GOPROXY=file://%s,file://%s,file://%s,https://proxy.golang.org,direct\n' \
  "${root}/${duplicacy_proxy}" "${root}/${rclone_proxy}" "${root}/${mongo_proxy}"
printf 'GONOSUMDB=duplicacy.invalid,rclone.invalid,mongo-tools.invalid\n'
