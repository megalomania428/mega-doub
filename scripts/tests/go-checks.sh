#!/usr/bin/env bash
# cspell:ignore duplicacy gofmt gonosumdb goproxy
# Runs the Go checks of golang/ and engine/: duplicacy, rclone, mongo-tools and the
# MongoDB driver only in engine/, module verification, formatting, build, vet without
# and with the tag integration, vet for darwin and freebsd, tests with the race
# detector; then the tests of engine-mod.sh, build.sh and binary-checks.sh.
set -euo pipefail
source_path="${BASH_SOURCE[0]}"
if [[ "${source_path}" != */* ]]; then
  source_path="./${source_path}"
fi
root="$(cd "${source_path%/*}/../.." && pwd)"
# Only the generated module file of engine/ requires duplicacy.invalid/v3, rclone,
# github.com/rclone/rclone replaced with rclone.invalid, mongo-tools,
# github.com/mongodb/mongo-tools replaced with mongo-tools.invalid, and the MongoDB driver
# go.mongodb.org/mongo-driver/v2.
if grep -q 'duplicacy\.invalid' "${root}/golang/go.mod" "${root}/golang/go.sum"; then
  echo 'go-checks.sh: golang/go.mod or golang/go.sum has duplicacy.invalid' >&2
  exit 1
fi
if grep -qE 'github\.com/rclone/rclone|rclone\.invalid' "${root}/golang/go.mod" \
  "${root}/golang/go.sum"; then
  echo 'go-checks.sh: golang/go.mod or golang/go.sum has rclone' >&2
  exit 1
fi
mongo='github\.com/mongodb/mongo-tools|mongo-tools\.invalid|go\.mongodb\.org/mongo-driver'
if grep -qE "${mongo}" "${root}/golang/go.mod" "${root}/golang/go.sum"; then
  echo 'go-checks.sh: golang/go.mod or golang/go.sum has mongo-tools or the' \
    'MongoDB driver' >&2
  exit 1
fi
# GOPROXY and GONOSUMDB for the modules duplicacy.invalid/v3 and rclone.invalid come
# from scripts/module-proxy.sh in the environment.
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
  # The build of the platforms skips the tests; vet for other systems checks them too.
  for goos in darwin freebsd; do
    GOOS="${goos}" go vet ./...
  done
  go test -race ./...
done
"${root}/scripts/tests/engine-mod-test.sh"
"${root}/scripts/tests/build-test.sh"
