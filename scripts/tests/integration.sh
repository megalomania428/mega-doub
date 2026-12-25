#!/usr/bin/env bash
# cspell:ignore doub duplicacy gdrive gonosumdb goproxy gotest gotestsum mktemp rustfs
# cspell:ignore Hltnp mariadb sshd testdox
set -euo pipefail
# Runs the Go tests of engine/integration with the build tag integration for the
# scenario of the only argument; the tests of the helpers run with every scenario.
#   local, rustfs, gdrive: a backup into that storage;
#   files: a collection with the files source over the local sshd of the test;
#   postgres: the stand of PostgreSQL servers in rootless podman, whose client programs
#     run in the container of the server of the same version;
#   mongo: single-member and three-member replica sets in rootless podman for each
#     version of MEGA_DOUB_IT_MONGO_VERSIONS, 7.0 and 8.0 by default;
#   mysql: the stand of MySQL and MariaDB servers in rootless podman for each version of
#     MEGA_DOUB_IT_MYSQL_VERSIONS, 8.4 and 9.7 by default, and of
#     MEGA_DOUB_IT_MARIADB_VERSIONS, 10.11, 11.4 and 11.8 by default;
#   rclone: the rclone sources on the rustfs of the script and on the sftp of the local
#     sshd of the test;
#   all, the default: the eight scenarios above.
gotestsum='gotest.tools/gotestsum@v1.13.0'
if [[ $# -gt 1 ]]; then
  echo 'integration.sh: at most one argument:' \
    'local, rustfs, rclone, gdrive, files, postgres, mongo, mysql or all' >&2
  exit 2
fi
storage="all"
if [[ $# -eq 1 ]]; then
  storage="$1"
fi
case "${storage}" in
local)
  tests='^(Test_.*|TestLocal)$'
  ;;
rustfs)
  tests='^(Test_.*|TestRustfs)$'
  ;;
rclone)
  tests='^(Test_.*|TestRclone.*)$'
  ;;
files)
  tests='^(Test_.*|TestFiles)$'
  ;;
postgres)
  tests='^(Test_.*|TestPostgres.*)$'
  ;;
mongo)
  tests='^(Test_.*|TestMongo.*)$'
  ;;
mysql)
  tests='^(Test_.*|TestMysql.*)$'
  ;;
all)
  tests='^(Test_.*|TestLocal|TestRustfs|TestGoogleDrive|TestFiles|TestPostgres.*'
  tests+='|TestRclone.*|TestMongo.*|TestMysql.*)$'
  ;;
gdrive)
  tests='^(Test_.*|TestGoogleDrive)$'
  ;;
*)
  echo "integration.sh: unknown scenario [${storage}]," \
    'want local, rustfs, rclone, gdrive, files, postgres, mongo, mysql or all' >&2
  exit 2
  ;;
esac
# No process that the script starts gets the key of Google Drive in its environment:
# the key moves to a variable of this shell that is not exported, even if the caller
# exported one with the same name. The initial environment of this script in /proc
# still shows the key to processes of the same user.
# Tracing would print the key and allexport would export gcd_json again, so both are off
# while the script handles the key, and on again afterwards if they were on.
{
  xtrace=0
  allexport=0
  [[ "$-" == *x* ]] && xtrace=1
  [[ "$-" == *a* ]] && allexport=1
  set +x +a
} 2>/dev/null
declare +x gcd_json="${MEGA_DOUB_IT_GCD_JSON:-}"
unset MEGA_DOUB_IT_GCD_JSON MEGA_DOUB_IT_GCD_TOKEN
if [[ "${allexport}" == 1 ]]; then set -a; fi
if [[ "${xtrace}" == 1 ]]; then set -x; fi
# GOPROXY and GONOSUMDB come from scripts/module-proxy.sh, the duplicacy CLIs and rustfs
# from scripts/tests/integration-tools.sh.
tmp="${RUNNER_TEMP:-/tmp}"
if [[ "${tmp}" != /* ]]; then
  echo "integration.sh: [${tmp}] is not an absolute path" >&2
  exit 2
fi
mkdir -p "${tmp}"
source_path="${BASH_SOURCE[0]}"
if [[ "${source_path}" != */* ]]; then
  source_path="./${source_path}"
fi
scripts="$(cd "${source_path%/*}/.." && pwd)"
proxy="$("${scripts}/module-proxy.sh")"
tools="$("${scripts}/tests/integration-tools.sh")"
mapfile -t variables <<<"${proxy}"$'\n'"${tools}"
export "${variables[@]}"
# The run directory holds the data and the log of rustfs, the key file of Google Drive,
# the summary and the temporary files of the tests; after SIGKILL it stays in ${tmp},
# and so does rustfs.
run="$(mktemp -d -p "${tmp}" mega-doub-it.XXXXXX)"
mkdir -m 0700 "${run}/tmp"
# The script stops rustfs and removes the run directory on a normal end, on an error, on
# HUP, INT and TERM, and on q at a pause.
rustfs_pid=''
test_pid=''
loopback='127.0.0.1' # DevSkim: ignore DS162092
rustfs_log="${run}/rustfs.log"
# stop_rustfs ends rustfs with TERM, or with KILL after 10 s.
stop_rustfs() {
  local i
  kill "${rustfs_pid}" 2>/dev/null || true
  for ((i = 0; i < 100; i++)); do
    if ! kill -0 "${rustfs_pid}" 2>/dev/null; then
      break
    fi
    sleep 0.1
  done
  kill -KILL "${rustfs_pid}" 2>/dev/null || true
  wait "${rustfs_pid}" 2>/dev/null || true
  rustfs_pid=''
}
# kill_tree ends a process and all its descendants with TERM, so that none of them is
# left waiting at a pause; only cleanup calls it.
# shellcheck disable=SC2317,SC2329
kill_tree() {
  local child
  # Each process is stopped before its children are listed, so it starts no new ones,
  # and the TERM acts when it continues. The loop has no array: bash older than 4.4
  # fails to expand an empty one under set -u.
  kill -STOP "$1" 2>/dev/null || true
  while read -r child; do
    kill_tree "${child}"
  done < <(pgrep -P "$1" || true)
  kill "$1" 2>/dev/null || true
  kill -CONT "$1" 2>/dev/null || true
}
# cleanup stops the tests that still run, such as after a signal, and rustfs and removes
# the run directory; only the trap calls it.
# shellcheck disable=SC2317,SC2329
cleanup() {
  # A repeated signal must not interrupt the cleanup, or it leaves the directory.
  trap '' HUP INT TERM
  if [[ -n "${test_pid}" ]]; then
    kill_tree "${test_pid}"
    wait "${test_pid}" 2>/dev/null || true
  fi
  if [[ -n "${rustfs_pid}" ]]; then
    stop_rustfs
  fi
  rm -rf "${run}"
}
trap cleanup EXIT
# The first signal sets the exit code; the cleanup ignores the next ones. The handlers
# ignore them too, so none arrives between the handler and the cleanup.
trap 'trap "" HUP INT TERM; exit 129' HUP
trap 'trap "" HUP INT TERM; exit 130' INT
trap 'trap "" HUP INT TERM; exit 143' TERM
# rustfs_tail prints the end of the log of rustfs after its failure.
rustfs_tail() {
  echo "integration.sh: $1, the end of the log of rustfs:" >&2
  tail -n 50 "${rustfs_log}" >&2 || true
}
# only_rustfs <ss output> succeeds when rustfs is the only listener of the port: another
# process, which SO_REUSEPORT lets share the port, would get a part of the requests.
only_rustfs() {
  local line rest found=0
  while read -r line; do
    rest="${line//pid=${rustfs_pid},/}"
    if [[ "${rest}" == *pid=* || "${rest}" == "${line}" ]]; then
      return 1
    fi
    found=1
  done <<<"$1"
  ((found))
}
# start_rustfs starts rustfs on a random port that nothing listens on. If rustfs fails to
# start or another process takes the port, it starts on a new port: at most five starts,
# a pause of one second only before each retry.
start_rustfs() {
  local attempt port data started deadline ready line listeners code
  data="${run}/rustfs-data"
  for attempt in 1 2 3 4 5; do
    if ((attempt > 1)); then
      sleep 1
    fi
    while :; do
      port=$((20000 + (RANDOM * 32768 + RANDOM) % 41000))
      if ! (: <"/dev/tcp/${loopback}/${port}") 2>/dev/null; then
        break
      fi
    done
    rm -rf "${data}"
    mkdir "${data}"
    echo "== attempt ${attempt}, port ${port}" >>"${rustfs_log}"
    started="${SECONDS}"
    # The working directory is the run directory, so files that rustfs may write next
    # to itself go away with it.
    (
      cd "${run}"
      # rustfs reads more variables RUSTFS_*, such as RUSTFS_ACCESS_KEY_FILE, that change
      # or break its start; it gets only the three below.
      for name in "${!RUSTFS_@}"; do
        unset "${name}"
      done
      RUSTFS_ACCESS_KEY="${rustfs_id}" RUSTFS_SECRET_KEY="${rustfs_secret}" \
        RUSTFS_CONSOLE_ENABLE=false exec "${MEGA_DOUB_IT_RUSTFS}" server \
        --address "${loopback}:${port}" "${data}"
    ) >>"${rustfs_log}" 2>&1 &
    rustfs_pid=$!
    # The attempt is ready only with the answer 200 of /health/ready not later than 60 s
    # after its start. SECONDS counts whole seconds, so this holds at SECONDS < deadline.
    deadline=$((started + 60))
    ready="http://${loopback}:${port}/health/ready" # DevSkim: ignore DS137138
    while kill -0 "${rustfs_pid}" 2>/dev/null; do
      code="$(curl -s --noproxy '*' -o /dev/null -w '%{http_code}' --max-time 2 \
        "${ready}" || true)"
      if ((SECONDS >= deadline)); then
        rustfs_tail 'rustfs is not ready in 60 s'
        exit 1
      fi
      if [[ "${code}" == 200 ]]; then
        listeners="$(ss -Hltnp "sport = :${port}")"
        if ! only_rustfs "${listeners}"; then
          echo "== port ${port} answers, but rustfs does not listen on it alone" \
            >>"${rustfs_log}"
          stop_rustfs
          continue 2
        fi
        echo "integration.sh: rustfs is ready at ${loopback}:${port}" \
          "in $((SECONDS - started)) s"
        export MEGA_DOUB_IT_RUSTFS_ENDPOINT="${loopback}:${port}"
        export MEGA_DOUB_IT_RUSTFS_DATA="${data}"
        # The launch line for the pauses, in the form of their command lines.
        line='RUSTFS_ACCESS_KEY=*** RUSTFS_SECRET_KEY=*** RUSTFS_CONSOLE_ENABLE=***'
        line+=" ${MEGA_DOUB_IT_RUSTFS} server --address ${loopback}:${port} ${data}"
        export MEGA_DOUB_IT_RUSTFS_COMMAND="${line}"
        return
      fi
      sleep 0.5
    done
    wait "${rustfs_pid}" 2>/dev/null || true
    rustfs_pid=''
  done
  rustfs_tail 'rustfs did not start in five attempts'
  exit 1
}
if [[ "${storage}" =~ ^(rustfs|rclone|all)$ ]]; then
  # The keys are fake and new at every run; rustfs wants at least 3 and 8 bytes.
  rustfs_id="fake-${RANDOM}${RANDOM}"
  rustfs_secret="fake-${RANDOM}${RANDOM}${RANDOM}${RANDOM}"
  export MEGA_DOUB_IT_RUSTFS_ID="${rustfs_id}"
  export MEGA_DOUB_IT_RUSTFS_SECRET="${rustfs_secret}"
  start_rustfs
fi
# TestGoogleDrive gets the key only as the path of a file of the run directory in
# MEGA_DOUB_IT_GCD_TOKEN; printf is a builtin, so the key is in no arguments of a process.
{
  xtrace=0
  allexport=0
  [[ "$-" == *x* ]] && xtrace=1
  [[ "$-" == *a* ]] && allexport=1
  set +x +a
} 2>/dev/null
if [[ "${storage}" == 'gdrive' || "${storage}" == 'all' ]] && [[ -n "${gcd_json}" ]]; then
  gcd_token="${run}/gcd-token.json"
  (
    umask 077
    printf '%s' "${gcd_json}" >"${gcd_token}"
  )
  export MEGA_DOUB_IT_GCD_TOKEN="${gcd_token}"
fi
unset gcd_json
if [[ "${allexport}" == 1 ]]; then set -a; fi
if [[ "${xtrace}" == 1 ]]; then set -x; fi
summary="${run}/summary"
: >"${summary}"
export MEGA_DOUB_IT_SUMMARY="${summary}"
# gotestsum prints the format testdox, or github-actions in GitHub Actions, and the
# summary of the tests follows.
format='testdox'
if [[ "${GITHUB_ACTIONS:-}" == 'true' ]]; then
  format='github-actions'
fi
# MEGA_DOUB_IT_DEMO=1 also shows the output of mega-doub on the terminal.
# MEGA_DOUB_IT_PAUSE=1 also stops the tests of the storages at five points until next
# and Enter, so they run without a timeout; files, postgres, mongo, mysql and rclone
# have no pauses and keep the timeout.
test_timeout='30m'
case "${storage}" in
files | postgres | mongo | mysql | rclone) ;;
*)
  if [[ "${MEGA_DOUB_IT_PAUSE:-}" == '1' ]]; then
    test_timeout='0'
  fi
  ;;
esac
# The tests take the binary of mega-doub from MEGA_DOUB_BIN or build one.
"${scripts}/engine-mod.sh"
cd "${scripts}/../engine"
status=0
# The tests run in the background, so a signal to the script runs its trap at once. Go
# and the tests keep their temporary files in the run directory, so cleanup removes them
# also after a signal.
TMPDIR="${run}/tmp" go run "${gotestsum}" --format "${format}" -- \
  -tags=integration -count=1 -timeout="${test_timeout}" -run "${tests}" \
  ./integration/ &
test_pid=$!
wait "${test_pid}" || status=$?
test_pid=''
if [[ -n "${rustfs_pid}" ]] && ! kill -0 "${rustfs_pid}" 2>/dev/null; then
  rustfs_tail 'rustfs stopped during the tests'
fi
if [[ -s "${summary}" ]]; then
  printf '\nSummary:\n'
  cat "${summary}"
fi
exit "${status}"
