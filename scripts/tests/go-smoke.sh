#!/usr/bin/env bash
# cspell:ignore doub fsynclock mapfile mariadb mktemp mysqld testdata
# Checks the exit codes of the mega-doub binary given as the only argument and the output
# of config show for the MySQL types. The binary is not built here.
#
# The checks use the files of golang/testdata and a local storage in RUNNER_TEMP, or /tmp
# without it.
set -euo pipefail
if [[ $# -ne 1 || ! -f "${1:-}" || ! -x "${1:-}" ]]; then
  echo 'go-smoke.sh: the only argument must be an executable mega-doub binary' >&2
  exit 2
fi
bin="$1"
if [[ "${bin}" != /* ]]; then
  bin="${PWD}/${bin}"
fi
tmp="${RUNNER_TEMP:-/tmp}"
if [[ "${tmp}" != /* ]]; then
  echo "go-smoke.sh: [${tmp}] is not an absolute path" >&2
  exit 2
fi
source_path="${BASH_SOURCE[0]}"
if [[ "${source_path}" != */* ]]; then
  source_path="./${source_path}"
fi
cd "${source_path%/*}/../../golang"
dir="${tmp}/mega-doub-smoke"
mkdir -p "${dir}"
expect() {
  local want="$1" got=0
  shift
  "${bin}" "$@" >/dev/null 2>&1 || got=$?
  if [[ "${got}" -ne "${want}" ]]; then
    printf 'mega-doub %s: exit code %s, want %s\n' "$*" "${got}" "${want}"
    exit 1
  fi
}
# Checks that config show of the configuration $1 prints each of the other arguments as a
# whole line and that its output is valid and config show prints it the same.
round_trip() {
  local path="$1" line
  local shown="${path%.yaml}-shown.yaml" again="${path%.yaml}-again.yaml"
  shift
  if ! "${bin}" config show -c "${path}" >"${shown}" 2>/dev/null; then
    printf 'mega-doub config show -c %s failed\n' "${path}"
    exit 1
  fi
  for line in "$@"; do
    if ! grep -qFx -e "${line}" "${shown}"; then
      printf 'mega-doub config show -c %s: no line [%s]\n' "${path}" "${line}"
      exit 1
    fi
  done
  expect 0 config validate -c "${shown}"
  if ! "${bin}" config show -c "${shown}" >"${again}" 2>/dev/null; then
    printf 'mega-doub config show -c %s failed\n' "${shown}"
    exit 1
  fi
  if ! cmp -s "${shown}" "${again}"; then
    printf 'mega-doub config show -c %s: the output differs from the file\n' "${shown}"
    exit 1
  fi
}
expect 0 --help
expect 0 version
expect 0 --version
expect 2 bogus
expect 2 backup --bogus
expect 0 config validate -c testdata/example.yaml
expect 0 config validate -c testdata/example-vault.yaml
(
  export MAX_RETRIES_TIME=bogus
  expect 2 config validate -c testdata/example.yaml
) || exit 1
expect 2 config validate -c testdata/invalid/unknown-key-root.yaml
expect 2 config validate -c testdata/invalid/storage-keys.yaml
(
  files_dir="$(mktemp -d -p "${dir}")" || exit 1
  printf '%s\n' '---' 'global:' "  copy_dir: '${files_dir}/copy'" \
    "  state_dir: '${files_dir}/state'" 'storage:' \
    "  url: '${files_dir}/storage'" '  snapshot_id: smoke' \
    "  password: 'env:MEGA_DOUB_SMOKE_PASSWORD'" 'targets:' '  - name: local' \
    '    transport: local' '    sources:' '      - id: data' \
    '        type: files' "        paths: ['/srv/./data']" \
    "        args: ['--delay-updates']" >"${files_dir}/files.yaml" || exit 1
  expect 2 config validate -c "${files_dir}/files.yaml"
) || exit 1
# global.restore_dir must not overlap copy_dir, state_dir or a local storage.
(
  restore_dir="$(mktemp -d -p "${dir}")" || exit 1
  head=('---' 'global:' "  copy_dir: '${restore_dir}/copy'"
    "  state_dir: '${restore_dir}/state'")
  rest=('storage:' "  url: '${restore_dir}/storage'" '  snapshot_id: smoke'
    "  password: 'env:MEGA_DOUB_SMOKE_PASSWORD'" 'targets:' '  - name: local'
    '    transport: local' '    sources:' '      - id: data' '        type: files'
    "        paths: ['/srv/data']")
  printf '%s\n' "${head[@]}" "  restore_dir: '${restore_dir}/restore'" "${rest[@]}" \
    >"${restore_dir}/valid.yaml" || exit 1
  expect 0 config validate -c "${restore_dir}/valid.yaml"
  printf '%s\n' "${head[@]}" "  restore_dir: '${restore_dir}/copy/restore'" \
    "${rest[@]}" >"${restore_dir}/inside.yaml" || exit 1
  expect 2 config validate -c "${restore_dir}/inside.yaml"
) || exit 1
(
  pg_dir="$(mktemp -d -p "${dir}")" || exit 1
  head=('---' 'global:' "  copy_dir: '${pg_dir}/copy'" "  state_dir: '${pg_dir}/state'"
    'storage:' "  url: '${pg_dir}/storage'" '  snapshot_id: smoke'
    "  password: 'env:MEGA_DOUB_SMOKE_PASSWORD'" 'targets:' '  - name: local'
    '    transport: local' '    sources:' '      - id: databases' '        type: pg_dump')
  printf '%s\n' "${head[@]}" "        args: ['--no-owner']" >"${pg_dir}/valid.yaml" ||
    exit 1
  expect 0 config validate -c "${pg_dir}/valid.yaml"
  printf '%s\n' "${head[@]}" "        args: ['--format=plain']" \
    >"${pg_dir}/forbidden.yaml" || exit 1
  expect 2 config validate -c "${pg_dir}/forbidden.yaml"
) || exit 1
# rclone: the remote alone is valid, a secret option of the backend in remote.options
# and a flag that mega-doub manages are problems.
rclone_head=('---' 'global:' "  copy_dir: '${dir}/rclone/copy'"
  "  state_dir: '${dir}/rclone/state'" 'storage:' "  url: '${dir}/rclone/storage'"
  '  snapshot_id: smoke' "  password: 'env:MEGA_DOUB_SMOKE_PASSWORD'" 'targets:'
  '  - name: local' '    transport: local' '    sources:' '      - id: bucket'
  '        type: rclone' '        remote:' '          type: s3')
(
  rclone_dir="$(mktemp -d -p "${dir}")" || exit 1
  printf '%s\n' "${rclone_head[@]}" >"${rclone_dir}/valid.yaml" || exit 1
  expect 0 config validate -c "${rclone_dir}/valid.yaml"
  printf '%s\n' "${rclone_head[@]}" '          options:' \
    "            secret_access_key: 'fake-secret'" >"${rclone_dir}/secret.yaml" ||
    exit 1
  expect 2 config validate -c "${rclone_dir}/secret.yaml"
) || exit 1
(
  rclone_dir="$(mktemp -d -p "${dir}")" || exit 1
  printf '%s\n' "${rclone_head[@]}" '        flags:' "          retries: '3'" \
    >"${rclone_dir}/managed.yaml" || exit 1
  expect 2 config validate -c "${rclone_dir}/managed.yaml"
) || exit 1
(
  freeze_dir="$(mktemp -d -p "${dir}")" || exit 1
  head=('---' 'global:' "  copy_dir: '${freeze_dir}/copy'"
    "  state_dir: '${freeze_dir}/state'" 'storage:' "  url: '${freeze_dir}/storage'"
    '  snapshot_id: smoke' "  password: 'env:MEGA_DOUB_SMOKE_PASSWORD'" 'targets:'
    '  - name: local' '    transport: local')
  source=('    sources:' '      - id: data' '        type: files'
    "        paths: ['/srv/./data']")
  freeze=('freeze:' '  provider: pg-backup')
  printf '%s\n' "${head[@]}" "${source[@]}" '        hooks:' \
    "${freeze[@]/#/          }" >"${freeze_dir}/source.yaml" || exit 1
  expect 0 config validate -c "${freeze_dir}/source.yaml"
  printf '%s\n' "${head[@]}" '    hooks:' "${freeze[@]/#/      }" "${source[@]}" \
    >"${freeze_dir}/target.yaml" || exit 1
  expect 2 config validate -c "${freeze_dir}/target.yaml"
) || exit 1
# The head of the configurations of MongoDB and MySQL up to the sources of a target.
db_head=('---' 'global:' "  copy_dir: '${dir}/db/copy'"
  "  state_dir: '${dir}/db/state'" 'storage:' "  url: '${dir}/db/storage'"
  '  snapshot_id: smoke' "  password: 'env:MEGA_DOUB_SMOKE_PASSWORD'" 'targets:'
  '  - name: local' '    transport: local' '    sources:')
# MongoDB: the source mongodb with the defaults is valid, and so is the freezer provider
# mongo-fsynclock of a files source; mongo-fsynclock locks one server, so replica_set is
# a problem.
(
  mongo_dir="$(mktemp -d -p "${dir}")" || exit 1
  printf '%s\n' "${db_head[@]}" '      - id: databases' '        type: mongodb' \
    >"${mongo_dir}/mongodb.yaml" || exit 1
  expect 0 config validate -c "${mongo_dir}/mongodb.yaml"
) || exit 1
(
  mongo_dir="$(mktemp -d -p "${dir}")" || exit 1
  mongo_freeze=('      - id: data' '        type: files' "        paths: ['/srv/./data']"
    '        hooks:' '          freeze:' '            provider: mongo-fsynclock')
  printf '%s\n' "${db_head[@]}" "${mongo_freeze[@]}" >"${mongo_dir}/freeze.yaml" ||
    exit 1
  expect 0 config validate -c "${mongo_dir}/freeze.yaml"
  printf '%s\n' "${db_head[@]}" "${mongo_freeze[@]}" '            replica_set: rs0' \
    >"${mongo_dir}/replica-set.yaml" || exit 1
  expect 2 config validate -c "${mongo_dir}/replica-set.yaml"
) || exit 1
# uri excludes the other connection fields such as user, and oplog dumps the whole server,
# so it allows no selection of databases.
(
  mongo_dir="$(mktemp -d -p "${dir}")" || exit 1
  printf '%s\n' "${db_head[@]}" '      - id: databases' '        type: mongodb' \
    "        uri: 'plain:mongodb://db.example.invalid:27017'" '        user: backup' \
    >"${mongo_dir}/uri-user.yaml" || exit 1
  expect 2 config validate -c "${mongo_dir}/uri-user.yaml"
) || exit 1
(
  mongo_dir="$(mktemp -d -p "${dir}")" || exit 1
  printf '%s\n' "${db_head[@]}" '      - id: databases' '        type: mongodb' \
    '        oplog: true' "        databases_include: ['app_.*']" \
    >"${mongo_dir}/oplog-selection.yaml" || exit 1
  expect 2 config validate -c "${mongo_dir}/oplog-selection.yaml"
) || exit 1
# The effective values that config show prints for each MySQL type.
mysql_shown=('        host: /var/run/mysqld/mysqld.sock' '        port: 3306'
  '        run_on: target' '        client: mysql' '        parallel: 1'
  '        args: []')
# MySQL: each type is valid with the defaults, an option that mega-doub manages is a
# problem in args, and a physical copy reads the data directory, so run_on: local is a
# problem.
for type in mysqldump mariadb-dump xtrabackup mariadb-backup; do
  (
    mysql_dir="$(mktemp -d -p "${dir}")" || exit 1
    source=('      - id: databases' "        type: ${type}")
    printf '%s\n' "${db_head[@]}" "${source[@]}" >"${mysql_dir}/valid.yaml" || exit 1
    expect 0 config validate -c "${mysql_dir}/valid.yaml"
    shown=('        globals: true')
    if [[ "${type}" == *backup ]]; then
      shown=('        mode: stream' '        unpack: false')
    fi
    round_trip "${mysql_dir}/valid.yaml" "      - type: ${type}" '        id: databases' \
      "${mysql_shown[@]}" "${shown[@]}"
    option='--result-file=dump.sql'
    if [[ "${type}" == *backup ]]; then
      option='--compress'
    fi
    printf '%s\n' "${db_head[@]}" "${source[@]}" "        args: ['${option}']" \
      >"${mysql_dir}/forbidden.yaml" || exit 1
    expect 2 config validate -c "${mysql_dir}/forbidden.yaml"
    if [[ "${type}" == *backup ]]; then
      printf '%s\n' "${db_head[@]}" "${source[@]}" '        run_on: local' \
        >"${mysql_dir}/local.yaml" || exit 1
      expect 2 config validate -c "${mysql_dir}/local.yaml"
    fi
  ) || exit 1
done
for type in xtrabackup mariadb-backup; do
  (
    mysql_dir="$(mktemp -d -p "${dir}")" || exit 1
    printf '%s\n' "${db_head[@]}" '      - id: physical' "        type: ${type}" \
      '        mode: target_dir' '        prepare: true' \
      >"${mysql_dir}/target-dir.yaml" || exit 1
    round_trip "${mysql_dir}/target-dir.yaml" "      - type: ${type}" \
      '        id: physical' "${mysql_shown[@]}" '        mode: target_dir' \
      '        unpack: false' '        prepare: true' '        remote_tmp: /var/tmp'
  ) || exit 1
done
(
  mysql_dir="$(mktemp -d -p "${dir}")" || exit 1
  printf '%s\n' "${db_head[@]}" '      - id: data' '        type: files' \
    "        paths: ['/srv/./data']" '        hooks:' '          freeze:' \
    '            provider: mysql-ftwrl' '            flavor: mysql' \
    >"${mysql_dir}/freeze.yaml" || exit 1
  expect 0 config validate -c "${mysql_dir}/freeze.yaml"
  round_trip "${mysql_dir}/freeze.yaml" '      - type: files' '        id: data' \
    '            provider: mysql-ftwrl' \
    '            host: /var/run/mysqld/mysqld.sock' '            port: 3306' \
    '            run_on: target' '            client: mysql' \
    '            flavor: mysql' '            lock_wait_timeout: 1m0s'
) || exit 1
expect 0 config show -c testdata/example.yaml
# The env: references of example.yaml resolve to fake values.
mapfile -t names < <(grep -oE 'env:MEGA_DOUB_EXAMPLE_[A-Za-z0-9_]+' \
  testdata/example.yaml | sed 's/^env://' | sort -u)
if [[ "${#names[@]}" -eq 0 ]]; then
  echo 'no MEGA_DOUB_EXAMPLE_* references found in testdata/example.yaml' >&2
  exit 1
fi
for name in "${names[@]}"; do
  value="${name,,}"
  export "${name}=fake-${value//_/-}"
done
expect 0 config validate --resolve -c testdata/example.yaml
(
  unset "${names[@]}"
  expect 2 config validate --resolve -c testdata/example.yaml
) || exit 1
expect 0 backup --dry-run -c testdata/example.yaml
expect 0 init --dry-run -c testdata/example.yaml
# restore needs --revision and takes no --delete with patterns, repair needs an action:
# the dry runs with these flags succeed, so the code 2 below comes from the flags.
expect 0 restore --dry-run -c testdata/example.yaml --revision 1
expect 0 restore --dry-run -c testdata/example.yaml --revision 1 --delete
expect 0 restore --dry-run -c testdata/example.yaml --revision 1 -- '+data.txt'
expect 2 restore --dry-run -c testdata/example.yaml
expect 2 restore --dry-run -c testdata/example.yaml --revision 1 --delete -- '+data.txt'
expect 0 repair --dry-run -c testdata/example.yaml --resurrect
expect 2 repair --dry-run -c testdata/example.yaml
(
  init_dir="$(mktemp -d -p "${dir}")"
  export MEGA_DOUB_SMOKE_PASSWORD="fake-${init_dir##*.}-password"
  printf '%s\n' '---' 'global:' "  copy_dir: '${init_dir}/copy'" \
    "  state_dir: '${init_dir}/state'" '  progress: []' 'storage:' \
    "  url: '${init_dir}/storage'" '  snapshot_id: smoke' \
    "  password: 'env:MEGA_DOUB_SMOKE_PASSWORD'" 'prune:' \
    "  keep: ['1:7']" >"${init_dir}/init.yaml"
  mkdir -p "${init_dir}/copy"
  printf 'smoke\n' >"${init_dir}/copy/data.txt"
  expect 3 backup -c "${init_dir}/init.yaml"
  if [[ -e "${init_dir}/storage/config" ]]; then
    printf 'mega-doub backup: config in %s before init\n' "${init_dir}/storage"
    exit 1
  fi
  expect 0 init -c "${init_dir}/init.yaml"
  expect 0 init -c "${init_dir}/init.yaml"
  if [[ ! -f "${init_dir}/storage/config" ]]; then
    printf 'mega-doub init: no config in %s\n' "${init_dir}/storage"
    exit 1
  fi
  expect 0 backup -c "${init_dir}/init.yaml"
  expect 0 backup -c "${init_dir}/init.yaml"
  expect 0 prune -c "${init_dir}/init.yaml"
) || exit 1
