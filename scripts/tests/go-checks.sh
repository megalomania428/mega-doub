#!/usr/bin/env bash
# cspell:ignore duplicacy gofmt gonosumdb goproxy
# Runs the Go checks of the modules in golang/ and engine/: the module verification, the
# formatting, the build, vet without and with the build tag integration of the
# integration tests and the tests with the race detector, then the tests of the
# generator scripts/engine-mod.sh. GOPROXY and GONOSUMDB for the module
# duplicacy.invalid/v3 come from scripts/module-proxy.sh in the environment.
set -euo pipefail
source_path="${BASH_SOURCE[0]}"
if [[ "${source_path}" != */* ]]; then
  source_path="./${source_path}"
fi
root="$(cd "${source_path%/*}/../.." && pwd)"
# Only the generated module file of engine/ requires duplicacy.invalid/v3.
if grep -q 'duplicacy\.invalid' "${root}/golang/go.mod" "${root}/golang/go.sum"; then
  echo 'go-checks.sh: golang/go.mod or golang/go.sum has duplicacy.invalid' >&2
  exit 1
fi
"${root}/scripts/engine-mod.sh"
for module in golang engine; do
  cd "${root}/${module}"
  go mod verify
  unformatted="$(gofmt -l .)"
  if [[ -n "${unformatted}" ]]; then
    printf 'unformatted files in %s/:\n%s\n' "${module}" "${unformatted}"
    exit 1
  fi
  go build ./...
  go vet ./...
  go vet -tags=integration ./...
  go test -race ./...
done
"${root}/scripts/tests/engine-mod-test.sh"
