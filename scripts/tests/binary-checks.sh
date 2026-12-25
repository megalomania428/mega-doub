#!/usr/bin/env bash
# cspell:ignore doub gdrive goarch gonosumdb goproxy rustfs
# Builds mega-doub for the platform of go env GOOS and GOARCH with scripts/build.sh
# --no-archive, then runs the given checks with that binary in order and stops at the
# first failure.
set -euo pipefail
# An empty list or an unknown check ends the script with code 2 before the build.
if [[ $# -eq 0 ]]; then
  echo 'binary-checks.sh: no checks; give one or more of' \
    'smoke, local, rustfs, rclone, gdrive, files, postgres, mongo, mysql, all' >&2
  exit 2
fi
for check in "$@"; do
  case "${check}" in
  smoke | local | rustfs | rclone | gdrive | files | postgres | mongo | mysql | all) ;;
  *)
    echo "binary-checks.sh: [${check}] is not one of" \
      'smoke, local, rustfs, rclone, gdrive, files, postgres, mongo, mysql, all' >&2
    exit 2
    ;;
  esac
done
# GOPROXY and GONOSUMDB come from scripts/module-proxy.sh; scripts/tests/podman.sh is not
# run here.
source_path="${BASH_SOURCE[0]}"
if [[ "${source_path}" != */* ]]; then
  source_path="./${source_path}"
fi
root="$(CDPATH="" cd -- "${source_path%/*}/../.." && pwd)"
# Go, the build and smoke run without the Drive secrets MEGA_DOUB_IT_GCD_JSON and
# MEGA_DOUB_IT_GCD_DRIVE.
no_drive=(env -u MEGA_DOUB_IT_GCD_JSON -u MEGA_DOUB_IT_GCD_DRIVE)
platform="$("${no_drive[@]}" go env GOOS)/$("${no_drive[@]}" go env GOARCH)"
bin="$("${no_drive[@]}" "${root}/scripts/build.sh" --no-archive \
  "${platform}")"
# smoke runs scripts/tests/go-smoke.sh; the others run scripts/tests/integration.sh with
# that scenario and MEGA_DOUB_BIN set to the binary.
for check in "$@"; do
  if [[ "${check}" == 'smoke' ]]; then
    "${no_drive[@]}" "${root}/scripts/tests/go-smoke.sh" "${bin}"
  else
    MEGA_DOUB_BIN="${bin}" "${root}/scripts/tests/integration.sh" "${check}"
  fi
done
