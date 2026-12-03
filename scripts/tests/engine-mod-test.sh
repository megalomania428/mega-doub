#!/usr/bin/env bash
# cspell:ignore doub duplicacy gonosumdb goproxy goroot gotoolchain goversion mktemp
# cspell:ignore mtimes reltmp toolchaintrace godebug fakebin
# Checks scripts/engine-mod.sh in fresh copies of golang/, engine/ and scripts/ under
# RUNNER_TEMP, or /tmp without it: the go line of golang/go.mod newer than the one of
# engine/go.mod and than the local Go, older than the local Go, runs at the same time,
# a RUNNER_TEMP that is not an absolute path, GOTOOLCHAIN=path and local+auto, a run
# that fails or is stopped while another one waits and a file system without hard
# links. GOPROXY and GONOSUMDB for the module duplicacy.invalid/v3 come from
# scripts/module-proxy.sh in the environment.
set -euo pipefail
tmp="${RUNNER_TEMP:-/tmp}"
if [[ "${tmp}" != /* ]]; then
  echo "engine-mod-test.sh: [${tmp}] is not an absolute path" >&2
  exit 2
fi
source_path="${BASH_SOURCE[0]}"
if [[ "${source_path}" != */* ]]; then
  source_path="./${source_path}"
fi
root="$(cd "${source_path%/*}/../.." && pwd)"
# A release older than the go line of golang/go.mod, the local Go of the K07 checks.
old_version='1.24.0'
mkdir -p "${tmp}"
work="$(mktemp -d "${tmp}/mega-doub-engine-test.XXXXXXXX")"
trap 'rm -rf "${work}"' EXIT
# The working directory must not hold a go.mod, which would switch the Go of PATH.
cd "${work}"
fail() {
  echo "engine-mod-test.sh: FAIL: $*" >&2
  exit 1
}
pass() {
  echo "engine-mod-test.sh: ok: $*"
}
# A fresh copy without the generated files, the binaries and the temporary files.
fresh() {
  local dir="${work}/$1"
  mkdir -p "${dir}/scripts" "${dir}/rt"
  cp -a "${root}/golang" "${root}/engine" "${dir}/"
  cp -a "${root}/scripts/engine-mod.sh" "${dir}/scripts/"
  find "${dir}/engine" -maxdepth 1 -type f \( -name 'go.mod*' -o -name 'go.sum*' \
    -o -name mega-doub \) -delete
  echo "${dir}"
}
# The names of the files in engine/ that the generator makes or leaves.
generated() {
  find "${1}/engine" -maxdepth 1 -type f -name 'go.*' -printf '%f\n' | sort
}
want_pair() {
  [[ "$(generated "$1")" == $'go.mod\ngo.sum' ]] ||
    fail "$2: engine/ has [$(generated "$1" | tr '\n' ' ')], want go.mod and go.sum"
}
same_pair() {
  cmp -s "${1}/engine/go.mod" "${base}/engine/go.mod" ||
    fail "$2: engine/go.mod differs from the one of a single run"
  cmp -s "${1}/engine/go.sum" "${base}/engine/go.sum" ||
    fail "$2: engine/go.sum differs from the one of a single run"
}
# Waits until the file $1 exists, for at most 30 seconds.
wait_for() {
  local i
  for ((i = 0; i < 300; i++)); do
    [[ -e "$1" ]] && return 0
    sleep 0.1
  done
  fail "$2: timed out waiting for [$1]"
}
# Starts the generator $2 times at the same time, each with its own RUNNER_TEMP.
parallel() {
  local dir="$1" count="$2" i
  local -a pids=()
  for ((i = 0; i < count; i++)); do
    mkdir -p "${dir}/rt${i}"
    RUNNER_TEMP="${dir}/rt${i}" "${dir}/scripts/engine-mod.sh" \
      >"${dir}/out${i}.log" 2>&1 &
    pids+=("$!")
  done
  for ((i = 0; i < count; i++)); do
    if ! wait "${pids[i]}"; then
      cat "${dir}/out${i}.log" >&2
      fail "$3: run ${i} of ${count} exits with a non-zero code"
    fi
  done
}
real_go="$(command -v go)"
# Puts a go in $1 that waits at go mod tidy until ${GATE}.go exists and then fails if
# FAKE_FAIL is set.
fake_go() {
  mkdir -p "$1"
  cat >"$1/go" <<'EOF'
#!/usr/bin/env bash
if [[ "${1:-}" == mod && "${2:-}" == tidy && -n "${GATE:-}" ]]; then
  echo "$$" >"${GATE}.pid"
  : >"${GATE}.started"
  for ((i = 0; i < 300; i++)); do
    [[ -e "${GATE}.go" ]] && break
    sleep 0.1
  done
  [[ -z "${FAKE_FAIL:-}" ]] || exit 1
fi
exec "${REAL_GO}" "$@"
EOF
  chmod 755 "$1/go"
}
# Puts an ln in $1 that fails like a file system without hard links, and with $2 set an mv
# that fails too.
no_links() {
  mkdir -p "$1"
  printf '#!/usr/bin/env bash\necho "ln: failed to create hard link: %s" >&2\nexit 1\n' \
    'Operation not permitted' >"$1/ln"
  chmod 755 "$1/ln"
  if [[ -n "${2:-}" ]]; then
    printf '#!/usr/bin/env bash\nexit 1\n' >"$1/mv"
    chmod 755 "$1/mv"
  fi
}
base="$(fresh base)"
RUNNER_TEMP="${base}/rt" "${base}/scripts/engine-mod.sh" >"${base}/out.log" 2>&1 ||
  {
    cat "${base}/out.log" >&2
    fail 'a single run exits with a non-zero code'
  }
want_pair "${base}" 'a single run'
new_version="$(sed -n 's/^go //p' "${root}/golang/go.mod")"
# K09: a RUNNER_TEMP that is not an absolute path.
dir="$(fresh k09)"
rc=0
(cd "${dir}" && RUNNER_TEMP=reltmp scripts/engine-mod.sh) 2>"${dir}/err.log" || rc=$?
[[ "${rc}" -eq 2 ]] || fail "K09: exit code ${rc}, want 2"
grep -qxF 'engine-mod.sh: [reltmp] is not an absolute path' "${dir}/err.log" ||
  fail "K09: stderr is [$(<"${dir}/err.log")]"
[[ -z "$(generated "${dir}")" && ! -e "${dir}/reltmp" ]] ||
  fail 'K09: the refusal made files'
cp "${base}/engine/go.mod" "${base}/engine/go.sum" "${dir}/engine/"
before="$(sha256sum "${dir}/engine/go.mod" "${dir}/engine/go.sum")"
rc=0
(cd "${dir}" && RUNNER_TEMP=reltmp scripts/engine-mod.sh) 2>/dev/null || rc=$?
[[ "${rc}" -eq 2 ]] || fail "K09: exit code ${rc} with the pair, want 2"
[[ "$(sha256sum "${dir}/engine/go.mod" "${dir}/engine/go.sum")" == "${before}" ]] ||
  fail 'K09: the refusal changed the pair'
want_pair "${dir}" 'K09 with the pair'
pass 'K09: a relative RUNNER_TEMP exits with 2, the message and no files made'
# K08: runs at the same time with an RUNNER_TEMP of their own, five rounds each.
for round in 1 2 3 4 5; do
  dir="$(fresh "k08-absent-${round}")"
  parallel "${dir}" 8 "K08 absent pair, round ${round}"
  want_pair "${dir}" "K08 absent pair, round ${round}"
  same_pair "${dir}" "K08 absent pair, round ${round}"
done
pass 'K08: eight runs at the same time without engine/go.mod and engine/go.sum'
for round in 1 2 3 4 5; do
  dir="$(fresh "k08-stale-${round}")"
  cp "${base}/engine/go.mod" "${base}/engine/go.sum" "${dir}/engine/"
  printf '// stale\n' >>"${dir}/engine/go.mod"
  printf 'example.invalid/stale v0.0.0 h1:%s=\n' "$(printf 'A%.0s' {1..43})" \
    >>"${dir}/engine/go.sum"
  parallel "${dir}" 8 "K08 stale pair, round ${round}"
  want_pair "${dir}" "K08 stale pair, round ${round}"
  same_pair "${dir}" "K08 stale pair, round ${round}"
done
pass 'K08: eight runs at the same time with an outdated pair'
dir="$(fresh k08-ready)"
cp "${base}/engine/go.mod" "${base}/engine/go.sum" "${dir}/engine/"
touch -d @981173106 "${dir}/engine/go.mod" "${dir}/engine/go.sum"
parallel "${dir}" 8 'K08 ready pair'
want_pair "${dir}" 'K08 ready pair'
same_pair "${dir}" 'K08 ready pair'
mtimes="$(stat -c %Y "${dir}/engine/go.mod" "${dir}/engine/go.sum")"
[[ "${mtimes}" == $'981173106\n981173106' ]] ||
  fail 'K08 ready pair: the modification time changed'
pass 'K08: eight runs at the same time with a ready pair leave it as it is'
# K08: one of two runs at the same time without the pair fails or is stopped while the
# other waits in go mod tidy. The stub that the first run put there must stay for it.
abort_run() {
  local dir pid_a pid_b rc=0
  dir="$(fresh "k08-abort-$1")"
  fake_go "${dir}/fakebin"
  mkdir -p "${dir}/rt-a" "${dir}/rt-b"
  env "PATH=${dir}/fakebin:${PATH}" "REAL_GO=${real_go}" "GATE=${dir}/a" FAKE_FAIL=1 \
    "RUNNER_TEMP=${dir}/rt-a" "${dir}/scripts/engine-mod.sh" >"${dir}/out-a.log" 2>&1 &
  pid_a=$!
  wait_for "${dir}/a.started" "K08 $1"
  env "PATH=${dir}/fakebin:${PATH}" "REAL_GO=${real_go}" "GATE=${dir}/b" \
    "RUNNER_TEMP=${dir}/rt-b" "${dir}/scripts/engine-mod.sh" >"${dir}/out-b.log" 2>&1 &
  pid_b=$!
  wait_for "${dir}/b.started" "K08 $1"
  if [[ "$1" == stop ]]; then
    kill -TERM "${pid_a}" "$(<"${dir}/a.pid")"
  else
    : >"${dir}/a.go"
  fi
  wait "${pid_a}" || rc=$?
  [[ "${rc}" -ne 0 ]] || fail "K08 $1: the first run succeeds"
  : >"${dir}/b.go"
  rc=0
  wait "${pid_b}" || rc=$?
  if [[ "${rc}" -ne 0 ]]; then
    cat "${dir}/out-b.log" >&2
    fail "K08 $1: the second run exits with code ${rc}"
  fi
  want_pair "${dir}" "K08 $1"
  same_pair "${dir}" "K08 $1"
}
abort_run fail
abort_run stop
pass 'K08: a failed or stopped run does not break the run that waits for the stub'
# K11: a file system without hard links, ln always fails.
dir="$(fresh k11-single)"
no_links "${dir}/fakebin"
env "PATH=${dir}/fakebin:${PATH}" "RUNNER_TEMP=${dir}/rt" \
  "${dir}/scripts/engine-mod.sh" >"${dir}/out.log" 2>&1 || {
  cat "${dir}/out.log" >&2
  fail 'K11: a single run exits with a non-zero code'
}
want_pair "${dir}" 'K11 a single run'
same_pair "${dir}" 'K11 a single run'
for round in 1 2 3; do
  dir="$(fresh "k11-parallel-${round}")"
  no_links "${dir}/fakebin"
  PATH="${dir}/fakebin:${PATH}" parallel "${dir}" 8 "K11 round ${round}"
  want_pair "${dir}" "K11 round ${round}"
  same_pair "${dir}" "K11 round ${round}"
done
pass 'K11: a single run and eight runs at the same time without hard links'
# Without ln and mv there is no stub: a loud refusal before go mod tidy.
dir="$(fresh k11-refuse)"
no_links "${dir}/fakebin" 1
rc=0
env "PATH=${dir}/fakebin:${PATH}" "RUNNER_TEMP=${dir}/rt" \
  "${dir}/scripts/engine-mod.sh" >"${dir}/out.log" 2>&1 || rc=$?
[[ "${rc}" -ne 0 ]] || fail 'K11 refusal: the run succeeds without a stub'
grep -q 'cannot put the stub' "${dir}/out.log" ||
  fail "K11 refusal: the message is [$(<"${dir}/out.log")]"
[[ -z "$(generated "${dir}")" ]] || fail 'K11 refusal: the run made files'
pass 'K11: a stub that cannot be put is refused with the reason'
# K07: the Go of PATH is older than the go line of golang/go.mod. The older toolchain is
# fetched through GOPROXY and put first in PATH, so the generator has to switch itself.
oldest="$(printf '%s\n%s\n' "${old_version}" "${new_version}" | sort -V | head -n 1)"
if [[ "${oldest}" != "${old_version}" || "${old_version}" == "${new_version}" ]]; then
  fail "K07: ${old_version} is not older than the go line ${new_version} of golang/go.mod"
fi
old_goroot="$(cd "${work}" && GOTOOLCHAIN="go${old_version}" go env GOROOT)"
old_env=(env -u GOROOT "PATH=${old_goroot}/bin:${PATH}" GOTOOLCHAIN=auto)
[[ "$("${old_env[@]}" go env GOVERSION)" == "go${old_version}" ]] ||
  fail "K07: the local Go is not go${old_version}"
# The go line of the manifest in engine/ is the old one.
stale_manifest() {
  sed "s/^go ${new_version}\$/go ${old_version}/" "${base}/engine/go.mod" \
    >"${1}/engine/go.mod"
  cp "${base}/engine/go.sum" "${1}/engine/go.sum"
  grep -qx "go ${old_version}" "${1}/engine/go.mod" ||
    fail 'K07: the go line of the old manifest is not replaced'
}
build() {
  (cd "${1}/engine" && "${old_env[@]}" go build ./...) >"${1}/build.log" 2>&1 || {
    cat "${1}/build.log" >&2
    fail "$2: go build ./... in engine/ fails"
  }
}
dir="$(fresh k07-ready)"
stale_manifest "${dir}"
"${old_env[@]}" RUNNER_TEMP="${dir}/rt" "${dir}/scripts/engine-mod.sh" \
  >"${dir}/out.log" 2>&1 || {
  cat "${dir}/out.log" >&2
  fail 'K07 ready manifest: the run exits with a non-zero code'
}
want_pair "${dir}" 'K07 ready manifest'
same_pair "${dir}" 'K07 ready manifest'
grep -qx "go ${new_version}" "${dir}/engine/go.mod" ||
  fail 'K07 ready manifest: the go line is not the new one'
build "${dir}" 'K07 ready manifest'
pass "K07: a ready engine/go.mod with go ${old_version} and the local Go ${old_version}"
dir="$(fresh k07-stub)"
printf 'module github.com/megalomania428/mega-doub/engine\n\ngo %s\n' "${old_version}" \
  >"${dir}/engine/go.mod"
"${old_env[@]}" RUNNER_TEMP="${dir}/rt" "${dir}/scripts/engine-mod.sh" \
  >"${dir}/out.log" 2>&1 || {
  cat "${dir}/out.log" >&2
  fail 'K07 stub: the run exits with a non-zero code'
}
want_pair "${dir}" 'K07 stub'
same_pair "${dir}" 'K07 stub'
build "${dir}" 'K07 stub'
pass "K07: a stub engine/go.mod with go ${old_version} and the local Go ${old_version}"
dir="$(fresh k07-path)"
stale_manifest "${dir}"
before="$(sha256sum "${dir}/engine/go.mod" "${dir}/engine/go.sum")"
mkdir -p "${dir}/probe"
"${old_env[@]}" RUNNER_TEMP="${dir}/rt" "${dir}/scripts/engine-mod.sh" \
  "${dir}/probe/engine.mod" >"${dir}/out.log" 2>&1 || {
  cat "${dir}/out.log" >&2
  fail 'K07 path: the run exits with a non-zero code'
}
cmp -s "${dir}/probe/engine.mod" "${base}/engine/go.mod" ||
  fail 'K07 path: the manifest of the path differs from the one of a single run'
cmp -s "${dir}/probe/engine.sum" "${base}/engine/go.sum" ||
  fail 'K07 path: the sums of the path differ from the ones of a single run'
[[ "$(sha256sum "${dir}/engine/go.mod" "${dir}/engine/go.sum")" == "${before}" ]] ||
  fail 'K07 path: the run changed the pair of engine/'
pass 'K07: a run with a path and the local Go older than the go line'
# GOTOOLCHAIN=path and go<version>+path look for the version of the go line in PATH,
# local+path is path, and local+auto is auto, which fetches it.
new_goroot="$(cd "${work}" && GOTOOLCHAIN="go${new_version}" go env GOROOT)"
new_bin="${work}/new-bin"
mkdir -p "${new_bin}"
printf '#!/usr/bin/env bash\nexec "%s/bin/go" "$@"\n' "${new_goroot}" \
  >"${new_bin}/go${new_version}"
chmod 755 "${new_bin}/go${new_version}"
for form in path "go${old_version}+path" local+path local+auto; do
  path_env=(env -u GOROOT "PATH=${old_goroot}/bin:${new_bin}:${PATH}"
    "GOTOOLCHAIN=${form}")
  [[ "$("${path_env[@]}" go env GOVERSION)" == "go${old_version}" ]] ||
    fail "K07 ${form}: the local Go is not go${old_version}"
  for kind in manifest stub; do
    dir="$(fresh "k07-${kind}-${form//+/-}")"
    if [[ "${kind}" == manifest ]]; then
      stale_manifest "${dir}"
    else
      printf 'module github.com/megalomania428/mega-doub/engine\n\ngo %s\n' \
        "${old_version}" >"${dir}/engine/go.mod"
    fi
    "${path_env[@]}" RUNNER_TEMP="${dir}/rt" "${dir}/scripts/engine-mod.sh" \
      >"${dir}/out.log" 2>&1 || {
      cat "${dir}/out.log" >&2
      fail "K07 ${form} ${kind}: the run exits with a non-zero code"
    }
    want_pair "${dir}" "K07 ${form} ${kind}"
    same_pair "${dir}" "K07 ${form} ${kind}"
  done
done
pass "K07: path and auto forms with the local Go ${old_version} and go ${new_version}"
# GOTOOLCHAIN=local keeps the loud refusal, and the old pair stays as it is.
dir="$(fresh k07-local)"
stale_manifest "${dir}"
before="$(sha256sum "${dir}/engine/go.mod" "${dir}/engine/go.sum")"
rc=0
"${old_env[@]}" GOTOOLCHAIN=local RUNNER_TEMP="${dir}/rt" \
  "${dir}/scripts/engine-mod.sh" >"${dir}/out.log" 2>&1 || rc=$?
[[ "${rc}" -ne 0 ]] || fail 'K07 local: the run succeeds with the older Go'
[[ "$(sha256sum "${dir}/engine/go.mod" "${dir}/engine/go.sum")" == "${before}" ]] ||
  fail 'K07 local: the refusal changed the pair'
want_pair "${dir}" 'K07 local'
pass 'K07: GOTOOLCHAIN=local refuses and leaves the pair as it is'
# K10: the local Go is newer than the go line of golang/go.mod. The generator must not
# fetch an older toolchain for it, which GODEBUG=toolchaintrace=1 would report.
local_version="$(cd "${work}" && go env GOVERSION)"
lowest="$(printf '%s\n%s\n' "${old_version}" "${local_version#go}" | sort -V | head -n 1)"
if [[ "${lowest}" != "${old_version}" || "${local_version}" == "go${old_version}" ]]; then
  fail "K10: the local Go ${local_version} is not newer than go ${old_version}"
fi
lowered() {
  local dir
  dir="$(fresh "$1")"
  sed -i "s/^go ${new_version}\$/go ${old_version}/" "${dir}/golang/go.mod"
  grep -qx "go ${old_version}" "${dir}/golang/go.mod" ||
    fail 'K10: the go line of the copy is not lowered'
  echo "${dir}"
}
dir="$(lowered k10-base)"
GOTOOLCHAIN=local RUNNER_TEMP="${dir}/rt" "${dir}/scripts/engine-mod.sh" \
  >"${dir}/out.log" 2>&1 || {
  cat "${dir}/out.log" >&2
  fail 'K10: the run with the local Go only exits with a non-zero code'
}
want_pair "${dir}" 'K10 local Go only'
lowered_base="${dir}"
dir="$(lowered k10-auto)"
GODEBUG=toolchaintrace=1 GOTOOLCHAIN=auto RUNNER_TEMP="${dir}/rt" \
  "${dir}/scripts/engine-mod.sh" >"${dir}/out.log" 2>&1 || {
  cat "${dir}/out.log" >&2
  fail 'K10: the run with the newer local Go exits with a non-zero code'
}
if grep -Eq 'downloading go[0-9]|default toolchain set|toolchain from' \
  "${dir}/out.log"; then
  cat "${dir}/out.log" >&2
  fail 'K10: the generator switched to another toolchain'
fi
want_pair "${dir}" 'K10 newer local Go'
cmp -s "${dir}/engine/go.mod" "${lowered_base}/engine/go.mod" ||
  fail 'K10: engine/go.mod differs from the one of the local Go only'
cmp -s "${dir}/engine/go.sum" "${lowered_base}/engine/go.sum" ||
  fail 'K10: engine/go.sum differs from the one of the local Go only'
pass "K10: the local Go newer than go ${old_version} of golang/go.mod stays"
for form in path local+auto local+path; do
  dir="$(lowered "k10-${form//+/-}")"
  GODEBUG=toolchaintrace=1 GOTOOLCHAIN="${form}" RUNNER_TEMP="${dir}/rt" \
    "${dir}/scripts/engine-mod.sh" >"${dir}/out.log" 2>&1 || {
    cat "${dir}/out.log" >&2
    fail "K10 ${form}: the run with the newer local Go exits with a non-zero code"
  }
  # local+auto and local+path name the local Go as the default in the trace.
  if grep -Eq 'downloading go[0-9]|upgrading toolchain|switching to' \
    "${dir}/out.log"; then
    cat "${dir}/out.log" >&2
    fail "K10 ${form}: the generator switched to another toolchain"
  fi
  want_pair "${dir}" "K10 ${form} newer local Go"
  cmp -s "${dir}/engine/go.mod" "${lowered_base}/engine/go.mod" ||
    fail "K10 ${form}: engine/go.mod differs from the one of the local Go only"
  cmp -s "${dir}/engine/go.sum" "${lowered_base}/engine/go.sum" ||
    fail "K10 ${form}: engine/go.sum differs from the one of the local Go only"
done
pass "K10: path and auto forms with the local Go newer than go ${old_version} stay"
