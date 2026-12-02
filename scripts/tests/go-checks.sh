#!/usr/bin/env bash
# cspell:ignore duplicacy gofmt gonoproxy goproxy gowork
# Runs the Go checks of the module in golang/ with go.work, GOPROXY and GONOPROXY of
# scripts/module-proxy.sh: the workspace, the module, the formatting, the build, vet
# without and with the build tag integration and the tests with the race detector.
set -euo pipefail
source_path="${BASH_SOURCE[0]}"
if [[ "${source_path}" != */* ]]; then
  source_path="./${source_path}"
fi
root="$(CDPATH='' cd "${source_path%/*}/../.." >/dev/null && pwd)"
cd "${root}/golang"
# Without go.work of this repository, such as with GOWORK=off or another go.work above
# it, the fork duplicacy.invalid/v3 is missing or comes from elsewhere.
if [[ ! "$(go env GOWORK)" -ef "${root}/go.work" ]]; then
  echo "go-checks.sh: go env GOWORK is not ${root}/go.work," \
    'run scripts/module-proxy.sh first' >&2
  exit 1
fi
# Go commands fail on such a requirement before naming the cause, so it comes first.
if [[ "$(<go.mod)$(<go.sum)" == *duplicacy.invalid* ]]; then
  echo 'go-checks.sh: golang/go.mod or golang/go.sum has duplicacy.invalid,' \
    'which only go.work of scripts/module-proxy.sh provides' >&2
  exit 1
fi
go mod verify
# go mod tidy fails on the fork on purpose, -e reports the fork and checks the rest.
go mod tidy -e -diff
unformatted="$(gofmt -l .)"
if [[ -n "${unformatted}" ]]; then
  printf 'unformatted files:\n%s\n' "${unformatted}"
  exit 1
fi
go build ./...
go vet ./...
go vet -tags=integration ./...
go test -race ./...
