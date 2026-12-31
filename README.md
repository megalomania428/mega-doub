# mega-doub

Backup utility written in Go.

## Build

Building and testing need three modules from the update-graves releases: `duplicacy.invalid/v3`, `rclone.invalid` and `mongo-tools.invalid`. `rclone.invalid` replaces `github.com/rclone/rclone` from the release `rclone-v1.76.0p003`, and the code imports `github.com/rclone/rclone/…`.

`mongo-tools.invalid` replaces `github.com/mongodb/mongo-tools` from the release `mongo-tools-v100.20.1p002` as version `v0.100.20-1.p002`; the code still imports `github.com/mongodb/mongo-tools/…`.

Each module comes from a file-based Go module proxy in a release archive, so `GOPROXY` lists the three directories as `file://` and `GONOSUMDB` is `duplicacy.invalid,rclone.invalid,mongo-tools.invalid`. No module may be in `GOPRIVATE` or `GONOPROXY`, as Go would then fetch it directly and fail. The script `scripts/module-proxy.sh` prints both variables as `NAME=value` lines.

`scripts/module-proxy.sh` downloads and unpacks the archive of each module into `${RUNNER_TEMP:-/tmp}/mega-doub-modules` once, a later run reuses it, and a proxy that lost the module is downloaded again. The script needs `curl`, `tar` with `xz` support and GNU `mktemp`, `mv` and `flock`.

`scripts/module-proxy.sh` refuses a `RUNNER_TEMP` that is not an absolute path of ASCII letters, digits, `/`, `.`, `_` and `-`; `RUNNER_TEMP` also moves the directory elsewhere, such as on a host where another user owns `/tmp/mega-doub-modules`.

The Go code lives in two modules. `golang/` holds the packages without duplicacy, rclone and mongo-tools and keeps its `go.mod` and `go.sum` in git. `engine/` holds the code that needs them: `cmd/mega-doub`, `internal/command`, `pkg/dup`, `pkg/rclonex`, `pkg/source/rclone` and the integration tests, which use the packages of `golang/` through a `replace` line.

`engine/` also holds the MongoDB packages `pkg/mongox`, `pkg/mongoconn`, `pkg/source/mongodb` and `pkg/freezer/mongofsync`.

`engine/` depends on rclone v1.76.0 with all its backends. rclone raised the versions of modules that it shares with duplicacy, among them `google.golang.org/api` to v0.304.0 and `github.com/pkg/sftp` to v1.13.11. The binary for `linux/amd64` with the type `rclone` grew from 54931618 to 106389666 bytes, and its modules in `go version -m` from 110 to 250.

`engine/` depends on mongo-tools `100.20.1` (pseudo-version `v0.0.0-20261102162629-99fd6bc7140e`) and on the driver `go.mongodb.org/mongo-driver/v2` v2.9.2. Both are required only in the generated `engine/go.mod` and `engine/go.sum`, never in `golang/`.

- Licenses of the modules added to the binary: Apache-2.0 – mongo-tools, mongo-driver, xdg-go/scram, xdg-go/stringprep; MIT – go-safecast, golang-set, goccy/go-yaml; BSD-3-Clause – jessevdk/go-flags.
- The import raised shared modules of duplicacy and rclone: `aws-sdk-go` v1.55.8 (S3 of duplicacy), `jmespath` v0.4.0 and `go-isatty` v0.0.24 (terminal of rclone).
- The binary for `linux/amd64` grew from 110514338 bytes at `fa4e038`, before the registration of MongoDB, to 115994786 bytes with it, by 5480448 together with the other changes since `fa4e038`.
- The binary for `linux/amd64` grew from 116498594 to 117448866 bytes, by 950272, with the registration of the MySQL and MariaDB source types and of `mysql-ftwrl`.
- The global logger of mongo-tools is set up by `engine/pkg/mongox`: it writes `mongo output` records at the level `info` with the field `text`, see [MongoDB log](#mongodb-log).

Importing the module does not create the config directory of rclone, and an invalid value of `RCLONE_<OPTION>` does not end the process: rclone logs the error. For `RCLONE_TRANSFERS=abc` it logs `Failed to load "main" default values`, and the options of the `main` block take their defaults.

`engine/go.mod` and `engine/go.sum` are not in git, so the scanners of the repository check only the dependencies of `golang/`. `scripts/engine-mod.sh` generates both files with `go mod tidy` from a template in the script.

The template requires `duplicacy.invalid/v3`, `github.com/rclone/rclone`, `github.com/mongodb/mongo-tools`, `go.mongodb.org/mongo-driver/v2` and the module of `golang/`. After it the usual `go` commands work in `engine/`:

- `scripts/engine-mod.sh` runs again after a change of `golang/go.mod` or of the imports of `engine/`;
- a dependency of `engine/` is a `require` line with an exact version in the template of `scripts/engine-mod.sh`, while `go get` in `engine/` changes only the generated file;
- `scripts/engine-mod.sh` checks the integrity of the three modules with the pinned lines of `go.sum`, and a new version of a module changes them together with `scripts/module-proxy.sh`;
- before MegaLinter runs on a working copy, `engine/go.mod` and `engine/go.sum` are removed, otherwise its scanners find the dependencies of duplicacy and rclone.

```bash
proxy="$(scripts/module-proxy.sh)" && export ${proxy}
scripts/engine-mod.sh
cd engine
version="$(git describe --tags --always --dirty)"
commit="$(git rev-parse --short HEAD)"
go build -o mega-doub -ldflags "-X main.version=${version} -X main.commit=${commit}" \
  ./cmd/mega-doub
```

The workflow `.github/workflows/build.yaml` runs the checks and the build through scripts that work from any directory. In the working copy they leave only `engine/go.mod` and `engine/go.sum`, which git ignores: the binaries, the archives and the files of the smoke checks go into `${RUNNER_TEMP:-/tmp}`.

[scripts/build.sh](scripts/build.sh) removes and recreates its directories `mega-doub-build` and `mega-doub-out` in `${RUNNER_TEMP:-/tmp}` on every run; `RUNNER_TEMP` moves them elsewhere, such as on a host where another user owns them in `/tmp`.

[scripts/tests/go-checks.sh](scripts/tests/go-checks.sh) refuses `golang/go.mod` and `golang/go.sum` with `duplicacy.invalid`, `github.com/rclone/rclone`, `rclone.invalid`, `github.com/mongodb/mongo-tools`, `mongo-tools.invalid` or `go.mongodb.org/mongo-driver`.

Then it runs `scripts/engine-mod.sh` and `go mod verify`, `gofmt -l`, `go build`, `go vet` without and with the build tag `integration`, `go vet` for `darwin` and `freebsd` and `go test -race` in `golang/` and in `engine/`.

Then it runs [scripts/tests/engine-mod-test.sh](scripts/tests/engine-mod-test.sh), the tests of the generator, and last [scripts/tests/build-test.sh](scripts/tests/build-test.sh), the tests of the build scripts.

`scripts/build.sh` runs `scripts/engine-mod.sh`, builds the binaries of the given platforms, or of all supported ones without arguments, in `engine/` with `CGO_ENABLED=0` into `mega-doub-build/<os>-<arch>/mega-doub` and packs them into `mega-doub-out/`, and [scripts/tests/go-smoke.sh](scripts/tests/go-smoke.sh) `<binary>` checks the exit codes of a built binary.

`scripts/engine-mod.sh`, `scripts/tests/go-checks.sh` and `scripts/build.sh` need Go of the version in `golang/go.mod` and the variables of `scripts/module-proxy.sh` in the environment, and `go test -race` needs cgo with a C compiler.

`scripts/build.sh` also needs bash 4.1 or newer (the redirection `exec {lock}>` does not parse in bash 3.2 of macOS), `git`, `file`, `flock` and GNU `tar` with `xz` support (the options `--owner`, `--group`, `--numeric-owner` and `--mode`). `scripts/tests/go-smoke.sh` needs bash 4.0 or newer (`mapfile` and `${name,,}` are missing in bash 3.2 of macOS).

`scripts/build.sh` waits for another run of itself with the same `${RUNNER_TEMP:-/tmp}`, so concurrent builds that run the smoke check of the built binary need a `RUNNER_TEMP` each.

`scripts/build.sh`, `scripts/engine-mod.sh` and `scripts/tests/go-smoke.sh` refuse a `RUNNER_TEMP` that is not an absolute path.

```bash
proxy="$(scripts/module-proxy.sh)" && export ${proxy}
scripts/tests/go-checks.sh
scripts/build.sh
scripts/tests/go-smoke.sh "${RUNNER_TEMP:-/tmp}/mega-doub-build/linux-amd64/mega-doub"
```

`PROJECT_NAME` renames the product in `scripts/build.sh`, such as `PROJECT_NAME=mini-lipa scripts/build.sh`: unset or empty it keeps `mega-doub`, and a name that is not lowercase ASCII letters and digits in words joined by single dashes, starting with a letter, ends the script with code `2`. The tests and checks of the repository expect the default name, so they run without `PROJECT_NAME`.

The script passes the name to `golang/internal/project` with `-X`, and the binary of the host platform must print it first in `--version`.

With the name `mini-lipa` the following change:

- the binary `mini-lipa` and the archives `mini-lipa-<version>-<os>-<arch>.tar.xz` with the only file `mini-lipa`;
- the command name in `--help`, `--version`, the hints of the log records and the refusal of a filter rule of `rsync`;
- the default configuration file `/usr/local/etc/mini-lipa/main.yaml` and the default directories `/var/lib/mini-lipa/copy/<instance>` and `/var/lib/mini-lipa/state/<instance>`;
- the prefix `MINI_LIPA_` of the variables of the hooks, of the names that `env` of a hook must not use and of the passphrase variable of the key of `files`;
- the hook commands `::mini-lipa::<command>`;
- the `application_name` of PostgreSQL, the end marker of the answers of `psql` in `pg-backup` and the freezer label `mini-lipa-<instance>-<run_id>`;
- the default storage tag `mini-lipa` and the prefix `mini-lipa-tunnel-` of the temporary directory of a tunnel.

The workflow `.github/workflows/build.yaml` builds and titles the release with the repository variable `PROJECT_NAME`, so a fork renames the product by setting it; without it the name is `mega-doub`. The rest of this README uses the default name.

### Releases

A pushed tag `v*` builds the release of the tag with the archives of all platforms and publishes it with the generated release notes; a tag skips the Go checks, the smoke checks and the integration tests. A pull request from this repository builds the one shared draft release `v999` instead: the archives of every build are added to it and replace the ones with the same name, the older ones stay, so the draft is cleaned up by deleting it by hand. `v999` must stay a draft: the pull requests do not touch a published release, but they do update a published prerelease `v999` and replace its archives. For pull requests from forks and from Dependabot the workflow `.github/workflows/build.yaml` runs neither its stage `checks` nor its stage `build`, see [CI](#ci): no checks, no build, no publication. An archive `mega-doub-<version>-<os>-<arch>.tar.xz` holds the only file `mega-doub`, and its version has `.` and `/` replaced with `_`: the tag, such as `mega-doub-v0_0_1-linux-amd64.tar.xz`, or outside a tag `git describe` with `.dev.<run number>.<run attempt>` of GitHub Actions, such as `mega-doub-v0_0_1-3-g1a2b3c4_dev_42_1-linux-amd64.tar.xz`, where each number is `0` outside GitHub Actions. `mega-doub version` prints the same version with `.` and `/` kept.

Once a week `.github/workflows/build.yaml` also runs by `schedule` on the default branch with all the steps except the publication: it builds and tests, but leaves the draft `v999` as the pull requests made it.

- to release a version, tag `master` and push the tag:

  ```bash
  git checkout master && git pull; TAG4REL='v0.0.7'
  git tag -fm $(git branch --sho) ${TAG4REL} && git push --force origin ${TAG4REL}
  ```

### CI

The workflow `build` has two stages: `checks`, then `build`.

- `checks` runs ten jobs in parallel: `go`, `smoke`, `local`, `rustfs`, `rclone`, `files`, `postgres`, `mongo`, `mysql` and `gdrive`. It is skipped on a tag and on a pull request from a fork or from Dependabot.
  - `go` runs `scripts/tests/go-checks.sh`; the others run `scripts/tests/binary-checks.sh <check>`, and `postgres`, `mongo` and `mysql` run `sudo scripts/tests/podman.sh` first.
  - `mysql` also logs the AIO limits of the kernel (`aio limits`) and the AppArmor profiles of `mysqld` and `mariadbd` (`apparmor profiles`), and after a failure the last denials of AppArmor (`apparmor denials`).
  - Each job has its own `timeout-minutes`: `mongo` has `25` and `rclone` has `10`, `max(10, ceil(2·T/60))` for `T` seconds of a cold run of `binary-checks.sh rclone` on four cores.
- `build` runs five jobs, one per group of platforms, after `checks` has succeeded or has been skipped. A pull request from a fork or from Dependabot is not built.
  - Each job builds its platforms with `scripts/build.sh` and publishes its archives: a tag writes them to the release of the tag, a pull request to the draft release `v999`.
  - A scheduled run builds without publishing.

#### CI scripts

- `scripts/tests/binary-checks.sh <check>…` builds the platform of `go env GOOS` and `GOARCH` with `build.sh --no-archive`, then runs the checks in the given order and stops at the first failure.
  - The checks are `smoke` (`go-smoke.sh`), `local`, `rustfs`, `rclone`, `gdrive`, `files`, `postgres`, `mongo`, `mysql` and `all`, the scenarios of `integration.sh`.
  - An empty list or an unknown check ends with the code `2` before the build.
  - The Google Drive key is not passed to the build and to `smoke`.
- `scripts/build.sh [--no-archive] [<os>/<arch>…]` builds the given platforms of its list, or all of them without arguments. With `--no-archive` it prints the paths of the binaries and makes no archives.
  - A foreign or repeated platform and any other option end with the code `2` before anything is removed, created or locked.
- `scripts/tests/build-test.sh` checks that `build.sh` and `binary-checks.sh` refuse arguments with the code `2` before any directory is made, and that an exported `CDPATH` does not change their roots.
  - `go-checks.sh` runs it after `engine-mod-test.sh`.

#### CI caches

- The Go module cache (`~/go/pkg/mod`) is restored by every job and saved only by `checks (go)` when there was no exact hit.
- The Go build cache (`~/.cache/go-build`) is restored by every job and saved under the key of the job when there was no exact hit.
  - After a restore, exact or partial, the time of all its files is set two days back. Go renews the time of an entry it uses and never trims entries that young during the job.
  - Before a save after a partial hit, the entries not newer than that time are removed: those that the job neither used nor created.
  - So a new generation holds only what its job needs, whatever Go would trim by age. An exact hit is not saved again.
- The keys hash `golang/go.mod`, `golang/go.sum`, `scripts/engine-mod.sh`, `scripts/tests/engine-mod-test.sh` and `scripts/tests/integration.sh`; `restore-keys` take the prefix without the hash.
- A tag run neither restores nor saves caches, so a release is built without them.

#### New platform

A platform added to `scripts/build.sh` must be added to one of the five groups of the job `build` in `.github/workflows/build.yaml` too. Nothing checks it, and a platform outside every group is not built or released.

## Tests

`scripts/tests/integration.sh local` runs `scripts/engine-mod.sh` and the integration tests in `engine/integration`, the Go tests with the build tag `integration`, the same way in the workflow `.github/workflows/build.yaml` and by hand. The scenarios are `local`, `rustfs`, `gdrive`, `files`, `postgres`, `mongo`, `mysql` and `rclone`; `all` and a run without an argument run all eight. The workflow runs a job per scenario, see [CI](#ci).

The test `TestLocal` backs up four revisions of one `snapshot_id` with the mega-doub binary into a storage in a local directory. Two duplicacy CLIs, the upstream release and the patched build of update-graves, restore each revision into an empty directory, and the result is compared with the backed up tree: paths, types, modes, sizes, times of files, SHA256 and targets of links.

The test `TestRustfs` runs the same scenario on S3 of rustfs 1.0.7 without a container, `minio://us-east-1@127.0.0.1:<port>/<bucket>/storage`, with the keys `s3_id` and `s3_secret`. The test creates a new bucket with aws-sdk-go, because duplicacy does not create buckets, and does not remove it.

The test `TestGoogleDrive` runs the same scenario on a test shared drive of Google Drive, `gcd://<drive>@mega-doub-it/<folder>`, with the key `gcd_token`. The folder `mega-doub-it` in the root of the drive is created by hand: the test refuses to run when the root has no object of this name, more than one, or one that is not a folder named exactly so. Drive ignores the case of names, so a name that differs only in the case is the same.

For every run the test creates in `mega-doub-it` the folder `<run number>-<run attempt>-<random suffix>`, with the numbers of GitHub Actions or `0` outside it. After the scenario, also after a failure and after `q` at a pause, it moves this folder to the trash by its ID, but only when it still has its name, the only parent `mega-doub-it`, the type of a folder and is not in the trash.

Inside the folder of the run duplicacy deletes files for good, such as by `prune`, and the folder itself goes to the trash, which Google empties by itself after 30 days. The test does not empty the trash and does not remove the folders of earlier runs, so what a run leaves is removed by hand. A pause is left with `q`, which removes the folder of the run.

The folder of the run stays on the drive when `go test` ends without its cleanup: after `SIGKILL`, `Ctrl-C` or another signal and after the timeout `-timeout` of `go test` in the script. After `SIGKILL` the key file also stays in the directory `mega-doub-it.*` of `${RUNNER_TEMP:-/tmp}`.

The folder of the run stays after a failed request of its creation that Drive has carried out, such as one with a lost answer or an answer without an ID, and after a failed check before the trash. After a failed move to the trash it stays or, when Drive has carried out the move and the answer is lost, is already in the trash. The error of the test names the folder.

`MEGA_DOUB_IT_GCD_DRIVE` is the name of the shared drive, not its ID, which duplicacy does not accept. Exactly one drive of the account has this name, and it holds only `A`-`Z`, `a`-`z`, `0`-`9`, `_`, `.`, `!` and `-`, the characters that `storage.url` can hold before `@`; otherwise the test refuses to run and says why.

`MEGA_DOUB_IT_GCD_JSON` is the content of the key: the JSON key of a service account with the optional fields `scope` and `subject`, or the OAuth token of a user in the format of duplicacy with `client_id`, `client_secret`, `end_point` and `token`. The refresh token of an OAuth client in the publishing status Testing expires after 7 days, and runs do not extend it, so such a key needs a new token every week.

The script takes `MEGA_DOUB_IT_GCD_JSON` out of its environment before it starts any process and writes it into a file with the mode `0600` in its run directory, so the test gets only the path, no process that the script starts gets the key in its arguments or environment, and the key is not printed. The initial environment of the script itself in `/proc` keeps the key for processes of the same user.

Without both variables `TestGoogleDrive` is skipped, and with `GITHUB_ACTIONS=true` it fails; the workflow passes both from the repository secrets of the same names. Like any secret of the repository, they reach pull requests from branches of this repository, so whoever can push a branch can read the key; pull requests from forks get no secrets.

The account needs on the shared drive the rights to create folders and files, to delete files inside the storage, because `prune` of duplicacy deletes them for good, and to move files to the trash. The default scope of a service account is full access to everything the account sees.

duplicacy ignores a failed search of the shared drive and goes on with its name, so the error `is not the id or name of a shared drive` or an unclear error of the first request means first to check the name of the drive and the access of the account to it.

The workflow runs the tests once a week by `schedule` as well: the key is used, so the key of a service account does not look unused to Google, and the key and its rights are checked; the runs do not extend the refresh token of an OAuth key. In a public repository GitHub disables `schedule` after 60 days without activity in the repository; it is enabled again on the tab Actions.

For `rustfs`, `rclone` and `all` the script starts rustfs in the background with one data directory in its temporary directory, on a random free port of `127.0.0.1`, with fake keys new at every run and the console off.

The script waits up to 60 s for `/health/ready` of rustfs, without a proxy. On a normal end, an error, `HUP`, `INT`, `TERM` and `q` at a pause it stops rustfs and removes its data directory; after `SIGKILL` rustfs and the directory `mega-doub-it.*` in `${RUNNER_TEMP:-/tmp}` stay. The end of the log of rustfs is printed when rustfs does not start or stops during the tests.

Both kinds of prune are checked: a prune of mega-doub that finds nothing to delete among fresh revisions, and an exclusive prune of one revision by the patched CLI, after which the other revisions restore, `duplicacy check -a` of both CLIs passes and mega-doub still backs up and prunes.

The test `TestFiles`, run by `files` on Linux only, collects a tree of about 14 MB with the `files` sources of a `local` target and of an `ssh` target, backs it up into a storage in a local directory and restores the revisions with the patched CLI only. It checks the order of the hooks, the renewal, the fail-closed ends of the freeze window, the recovery of the markers after `SIGKILL` and an extra entry of the copy directory.

The `ssh` target reaches an `sshd` of the current user that the test starts with new keys in its temporary directory on a free port of `127.0.0.1`; it also serves the subsystem `sftp` with `internal-sftp`, which `TestRclone` uses. The test stops it at its end, and the exit of the test binary, also after `-timeout`, kills it.

The program of `sshd` is `MEGA_DOUB_IT_SSHD`, `/usr/sbin/sshd` by default. Without it, `rsync`, `ssh` or `ssh-keygen` the test `TestFiles` is skipped, with `GITHUB_ACTIONS=true` it fails. It has no demo output or stops.

The test `TestRclone`, run by `rclone` on Linux only, backs up `rclone` sources of a `local` target into a storage in a local directory and restores the revisions with the patched CLI only. The S3 remote is a new bucket of the rustfs of the script with `provider: Other`; the `sftp` remote is a directory behind the `sshd` of the test.

The key of the `sftp` remote is a new ECDSA key in PEM with a passphrase, in `remote.secrets` as `key_pem` and `key_file_pass`. The subtests check a second backup that transfers nothing, a changed object copied again and a removed one gone from the next revision, nested keys, a key with a space and Unicode, the filters of both syntaxes and `sftp`; their revisions are restored and compared with the objects.

Two sources slowed by `bwlimit_file` run in parallel with `log_level: debug`: their copies run at the same time, so partial files of both are in the copy at one moment; their records `rclone output` with a source carry their own `target`, `source` and objects, no record holds a secret of the other source, also obscured, and the test logs the share of records without a source.

A remote on a closed port fails after the attempts of a short `global.retry` while the other source is collected, with the code `1`. `SIGINT` during a copy slowed by `bwlimit` gives the code `4` and the record `interrupted`, and the hook `post` of the source runs.

Without `ssh-keygen`, `sshd` or the variables of the script `TestRclone` is skipped, with `GITHUB_ACTIONS=true` it fails. It has no demo output or stops.

The binary comes from `MEGA_DOUB_BIN`, an absolute path, or the test builds it. The script takes `GOPROXY` and `GONOSUMDB` from `scripts/module-proxy.sh`, the CLIs and rustfs from `scripts/tests/integration-tools.sh`, which downloads them once into `${RUNNER_TEMP:-/tmp}/mega-doub-it-tools` and checks their SHA256 at every run.

The output goes through gotestsum in the format `testdox`, or `github-actions` when `GITHUB_ACTIONS=true`, followed by a summary of the files, the bytes, the new chunks and the times of the backups and the restores. `MEGA_DOUB_IT_DEMO=1` also prints the output of mega-doub with its progress bars as lines of text to the terminal `/dev/tty`; without a terminal the tests run as usual.

`MEGA_DOUB_IT_PAUSE=1` adds five stops to the demo mode: after `init`, the backups of r1 and r3, the exclusive prune and the restore of r4 by upstream. A stop prints the commands since the last stop with masked values, the paths and what was done. `next` and `Enter` go on, `q` and `Enter` stop, an empty `Enter` is ignored.

With the pauses the script sets `-timeout=0` for the whole run, `TestFiles` of `all` included, and keeps `-timeout=30m` with `files`, `postgres`, `mongo`, `mysql` and `rclone`. The pauses are off with a warning without `/dev/tty` or with `GITHUB_ACTIONS=true`.

The title of a stop and the message of `q` name the storage, such as `== rustfs 2/5 r1 backup done ==` and `stopped at pause rustfs 2/5 r1 backup done`. The first stop of `rustfs` also shows the endpoint and the data directory of rustfs, its launch line with masked values and the bucket; the first stop of `googledrive` shows the shared drive, `mega-doub-it` and the folder of the run with their IDs.

The tests run only on Linux x86-64, because the downloaded duplicacy CLIs and rustfs are linux/amd64 builds.

The tests need Go of the version in `golang/go.mod`, `git` with the history of the repository, `curl`, `tar` with `xz` support, `unzip`, `sha256sum`, GNU `mktemp`, `stat`, `mv`, `realpath`, `dirname`, `flock`, `sleep`, `tail`, `pgrep` and `ss`, bash 4.1 or newer for the redirection `exec {lock}>`, and the network for the downloads of the CLIs, of rustfs, of gotestsum and of `go mod download` and for Google Drive.

`files` also needs `rsync`, the OpenSSH client `ssh` with `ssh-keygen` and the server `sshd`, see `MEGA_DOUB_IT_SSHD` above, and GNU `date` with `%N` for its hooks.

Like `scripts/module-proxy.sh`, the scripts refuse a `RUNNER_TEMP` that is not an absolute path of ASCII letters, digits, `/`, `.`, `_` and `-`. The caches and a directory of the run with the summary, the data and the log of rustfs and the key file of Google Drive go into `${RUNNER_TEMP:-/tmp}`, whose path must belong to root or the current user and must not be writable by the group or by others unless the sticky bit is set.

The script sets `TMPDIR` for Go and the tests to the directory `tmp` of the run directory, so the revision trees (about 74 MB each), the local storage, the state and the restored trees go into `${RUNNER_TEMP:-/tmp}` and are removed with it, also after a signal. To use another disk for them, set `RUNNER_TEMP`.

The tests do not change the clock: the rules of `prune.keep` by the age of the revisions are not checked.

```bash
scripts/tests/integration.sh local
scripts/tests/integration.sh rustfs
MEGA_DOUB_IT_DEMO=1 scripts/tests/integration.sh local
MEGA_DOUB_IT_PAUSE=1 scripts/tests/integration.sh local
MEGA_DOUB_IT_PAUSE=1 scripts/tests/integration.sh rustfs
MEGA_DOUB_IT_GCD_DRIVE='mega-doub-test' MEGA_DOUB_IT_GCD_JSON="$(<gcd-key.json)" \
  scripts/tests/integration.sh gdrive
scripts/tests/integration.sh postgres
scripts/tests/integration.sh mongo
scripts/tests/integration.sh mysql
scripts/tests/integration.sh rclone
```

### PostgreSQL stand

The helpers in `engine/integration/postgres*.go` run PostgreSQL servers in containers of rootless podman for the integration tests, and `TestPostgresStand` checks the stand itself.

`scripts/tests/integration.sh postgres` runs `TestPostgresStand`, `TestPostgresDumps`, `TestPostgresBasebackup`, `TestPostgresFreeze` and the tests of the helpers, and `all` includes it. The stand starts the servers of the versions 15 to 18; the newest version also runs with superusers of other OS names.

`TestPostgresDumps` takes `pg_dump` and `pg_dumpall` of a cluster of every version through a `local` target and an `ssh` target on the `sshd` of the test, backs them up into a local storage and restores the revisions with the patched CLI. The dumps go back into new databases of the cluster and into a second cluster, where the rows of every table are compared.

Like `TestFiles`, the test needs the patched CLI, `ssh-keygen` and `sshd`, see `MEGA_DOUB_IT_SSHD` above, and is skipped without them. Its `local` target runs `pg_dump` with `run_as`, that is, through `sudo -n -u <user of the OS>`; without a working `sudo -n` for the current user the target is left out and the subtest `pg<version>/r1/run_as` is skipped. With `GITHUB_ACTIONS=true` the test fails instead of each of these skips.

`TestPostgresBasebackup` takes `pg_basebackup` of a cluster of every version over `ssh` with `run_on: target` and `local`, with and without `unpack`, while it writes rows, restores the revision with the patched CLI, unpacks `base.tar` and `pg_wal.tar` with `tar` and starts a second container on each copy, which must hold the rows written before `backup`; without `sudo -n` it uses the role password, not `run_as`, or fails in GitHub Actions.

`TestPostgresFreeze` copies the data directory of a cluster of every version with the source `files` under the freezer `pg-backup`, through `client: pgx` of a `local` target and `client: psql` of an `ssh` target, while it writes rows. Like `TestFiles`, it needs `rsync` and is skipped without it, and a wrapper of `rsync` holds each copy in the window of the freeze.

The test restores the revision with the patched CLI, adds `recovery.signal` and a `restore_command` from the archive of WAL to each copy, whose `pg_wal` has no segments, and starts a second container, which must end its recovery with the rows confirmed before the backup. The stand has no tablespaces, so no copy has `tablespace_map`.

Then it ends the sessions of the freezer with `pg_terminate_backend` in the window and expects the exit code `1`, `freezer failed` in the phase `thaw`, no `backup_label` and a run of `post`. The role of the stand gets `EXECUTE` on `pg_backup_start` and `pg_backup_stop`; without `sudo -n` the `ssh` target logs in with the role password, not `run_as`, or fails in GitHub Actions.

- `MEGA_DOUB_IT_PG_VERSIONS` – the major versions of the servers, separated by spaces, `15 16 17 18` by default. Every version runs as a parallel subtest `pg<version>`.
- `MEGA_DOUB_IT_PG_IMAGE` – the image with its registry and without its tag, `mirror.gcr.io/library/postgres` by default; the tag is the major version.
  - The first part of the name must be a registry, that is, have a `.` or a `:` or be `localhost`.
  - With a short name such as `postgres` the test fails before it starts a container, since podman would search its registries, Docker Hub among them.
- `MEGA_DOUB_IT_PG_RUN` – an optional label of the containers of a run, up to 63 letters, digits, `.`, `_` and `-`. Give every run its own value.
- The client programs `pg_dump`, `pg_dumpall`, `pg_basebackup`, `pg_restore`, `pg_verifybackup`, `psql` and `pg_isready` run in the server container: the first of its version in its `PATH`; the host needs no client.
- Every cluster has a directory of wrappers, one per program, that run it with `podman exec -i` and pass stdin, stdout, stderr and the exit code; the sources of the tests get it as `bin_dir`.
- A wrapper passes the variables `PG*` of its caller by name, so no value is in an argv; the variables `PG*` of the container, such as `PGDATA` and `PGPORT`, reach a program only when the caller sets them.
- A killed wrapper leaves its program running in the container: the program ends by itself or with the removal of the container at the end of the test.
- `TMPDIR` is mounted into every container under the same path for the sockets, dumps and tunnels of the tests. Without `integration.sh` the containers read and change all files of `TMPDIR`, such as `/tmp`, with user rights.
- The published port of the host is not reachable inside the container: the programs use TCP on `127.0.0.1:5432` there, and the test checks the published port from the host.
- Without podman or `awk` the tests are skipped, and they fail in GitHub Actions.
- A socket path is limited to 103 bytes: `TMPDIR` may have at most 60 bytes for the tunnels of `loop/tunnel` and `loop/local` and 76 for a server. `integration.sh` puts it 24 bytes below `RUNNER_TEMP`: at most 36 bytes.
- The superuser of a server has the name of the user of the OS. The user cannot be `root` or have a name that starts with `pg_`: the test fails before it starts a container.

In CI the step `sudo scripts/tests/podman.sh` of the job `checks (postgres)` updates podman from the repository of alvistack; it installs no client of PostgreSQL.

The summary of `integration.sh` has the line `postgres servers: pg15 <server version> <podman run> + <ready>, …`. For each version it shows the version of the server of the new cluster with the longest `podman run`, the time of that run, which includes the pull of the image, and the time until that server is ready, or `-` without a ready cluster. Copies of clusters are not counted.

Every container is named `mega-doub-it-pg<version>-<random>` and has these labels:

- `mega-doub-it`;
- `mega-doub-it.pid` – the process ID of the test binary;
- `mega-doub-it.start` – the start time of that process in clock ticks after the boot, field 22 of `/proc/<pid>/stat`;
- `mega-doub-it.run` – the value of `MEGA_DOUB_IT_PG_RUN`, when it is set.

A test removes its containers when it ends normally. Before it creates one, it prints the line `<name>: starting PostgreSQL <version> for test process <pid>` to the output of the test binary.

- `go test` streams the output of one package without package arguments, with `-v` and one package, or with `-v -p 1`: only then the line is visible before the creation.
- In the other runs, such as `go test -v ./...` with several packages and `-p` over 1, `go test` holds the output of a package until it ends, and without `-v` it shows nothing of a package that passes.
- So a test that is killed may leave no name in the output: find its containers by the labels.

A test binary that dies before its end, killed with `SIGKILL`, interrupted or stopped by the timeout of `go test`, leaves its containers behind. Remove only the containers of that test, each with `podman rm -f -v -t 0 <name>`:

- If the output of the test is streamed, take the names from the lines `starting PostgreSQL`.
- Otherwise run `podman ps -a --filter label=mega-doub-it.run=<value> --format '{{.Names}}'` with the `MEGA_DOUB_IT_PG_RUN` of that test.
- For every name run `podman container inspect --format '{{index .Config.Labels "mega-doub-it.pid"}} {{index .Config.Labels "mega-doub-it.start"}}' <name>`, which prints the process ID and the start time of the test.
- Take a name only when the process is gone: `/proc/<pid>` does not exist, or `sed 's/.*) //' /proc/<pid>/stat | cut -d' ' -f20` prints another start time than the label.
- Read `/proc` in the PID namespace of the test: in another one, such as another container, the same ID belongs to another process.
- Without both a streamed output of the test and `MEGA_DOUB_IT_PG_RUN`, the containers of the test cannot be told from those of other dead tests.

A test that dies also leaves its directories in its temporary directory: the data directories `TestPostgresStand…` and `TestPostgresDumps…` and the socket directories `pg…`. Give every run a temporary directory of its own (`TMPDIR`), as in CI, and remove it with `podman unshare rm -rf <directory>`.

### MongoDB stand

The scenario `mongo` of `integration.sh` and the check `mongo` of `binary-checks.sh` run the tests `TestMongo.*` and `Test_.*` on a stand of MongoDB servers in rootless podman; `all` includes it. The helpers are in `engine/integration/mongo*.go`.

- `MEGA_DOUB_IT_MONGO_VERSIONS` – the versions of the servers as `major.minor`, separated by spaces, `7.0 8.0` by default; CI uses the defaults.
  - Every version gets its own servers; `TestMongoDumps`, `TestMongoAdmin`, `TestMongoRemote` and `TestMongoFreezeIT` run the versions in parallel.
- The image is `mirror.gcr.io/library/mongo` with the version as its tag. A server is a replica set of one member, with three exceptions:
  - the server of `TestMongoArchive_oplogErrors` has no replica set;
  - `TestMongoRemote` also starts a replica set of three members and clean servers without a replica set for the restores of the oplog;
  - `TestMongoAdmin` also starts clean servers without a replica set for the restores of the copies.
- `TestMongoStand` checks the stand itself: the containers are named `mega-doub-it-mongo<version>-…` and carry the label `mega-doub-it`, and a test removes them when it ends.
- `TMPDIR` is mounted read-only into every server container except that of `TestMongoArchive_oplogErrors`.
  - The client container of `TestMongoRemote` mounts the directory of its scenario inside `TMPDIR` for writing and the binary read-only.
- The stand and the PostgreSQL stand choose their own loopback port and publish it with `-p`, so `podman port` is never called.
  - If Podman cannot bind the port, the stand removes that container and starts a new one on another port, up to five attempts with a pause of at least one second between them.
  - Other failures end the start at once.
- The rustfs stand of `integration.sh` makes up to five start attempts on random ports with a pause of one second before each retry.
- `TestMongoFreezeIT` backs up the data directory of a MongoDB server with the `files` source and the `mongo-fsynclock` hook, 7.0 and 8.0 in parallel, see [mongo-fsynclock](#mongo-fsynclock).
  - It checks that the marker and `fsyncLock` hold during `rsync`, that an insert in the window waits and succeeds after the thaw, and that a restored revision 1 starts as a second server with the documents of the window.
  - After `SIGKILL` the server stays locked with its marker; with the server unreachable the recovery fails and the backup exits with 1; the next backup recovers the freeze and writes a newer revision.
  - It needs `rsync`, the patched duplicacy CLI (`MEGA_DOUB_IT_PATCHED`) and rootless podman with `--userns=keep-id` for the data directory of the server.
- `TestMongoDumps` backs up two databases with the three forms of the source `mongodb` into one revision: `bson` into directories, `bson` into `dump.archive` and `json`.
  - It restores the revision with the patched duplicacy CLI (`MEGA_DOUB_IT_PATCHED`), loads the copies with `mongorestore` and `mongoimport` of the server into new databases and compares them with the source.
  - A second `backup` without changes of the data must give the same files, the archive included.
  - One database has an encoded name, so the load checks the restore of an encoded directory, see [Restore of a MongoDB copy](#restore-of-a-mongodb-copy).
- `TestMongoAdmin` backs up `admin` with the default `databases_exclude` into a directory and into an archive and loads each copy with `mongorestore` into a clean server and into a new server of the stand.
  - The users and roles equal the source; on the new server the restored user logs in, writes its database and cannot write another.
  - A user without the action `listDatabases` fails `admin` and its sources: in directories, `bson` and `json`, the other databases are written, an archive fails as a whole; the backup exits with code `1`.
- `TestMongoRemote` backs up the same three forms with `through: tunnel` over the SSH server of the tests.
  - mega-doub runs in a separate podman container that reaches only the SSH port: a direct connection to any database port fails.
  - With only the primary in `hosts`, `replica_set` and `read_preference: secondary`, the profiler of the replica set of three members shows the read of the collection on a secondary.
  - On replica sets of one member with `through: direct` and `oplog: true`, in a directory and in an archive, it inserts documents during the dump.
  - A restore of that revision with `--oplogReplay` on a clean server has all of them, a restore without it has none.
  - A backup with one unreachable target exits with code `1` without secrets in the log and still writes the copy of the working target.

### MySQL and MariaDB stand

The scenario `mysql` of `integration.sh` and the check `mysql` of `binary-checks.sh` run the stand of MySQL and MariaDB servers in rootless podman; `all` includes it.

`TestMysqlStand` (build tag `integration`) starts MySQL 8.4 and 9.7 and MariaDB 10.11, 11.4 and 11.8, creates a database of three tables with 2500 rows each and the user `backup`.

It runs the client, dump and physical backup programs from the containers through wrappers and compares the numbers of rows.

- `MEGA_DOUB_IT_MYSQL_VERSIONS` (default `8.4 9.7`) and `MEGA_DOUB_IT_MARIADB_VERSIONS` (default `10.11 11.4 11.8`) list `<major>.<minor>` versions.
  - An empty value or a version older than 8.4 or 10.11 is an error.
- `MEGA_DOUB_IT_MYSQL_RUN` labels every container of the run, so the caller knows the label before the test starts; it takes up to 63 characters of `[A-Za-z0-9._-]`.
- The images are `mirror.gcr.io/library/mysql` and `mirror.gcr.io/library/mariadb` of the version.
  - A physical copy of MySQL uses `mirror.gcr.io/percona/percona-xtrabackup`, with the tag `8.4` for 8.4 and `9.7.1-rc1.1` for 9.7; a version without a tag skips the physical copy with the reason.
- The container of `xtrabackup` runs next to the server without a network (`--network=none`), with `--userns=keep-id:uid=1001,gid=1001`.
  - The data directory and the socket directory are bound at the paths of the server image.
- The wrappers run `podman exec` in the directory of the test. Of the environment of the caller they pass only variables that start with `MYSQL_`, such as `MYSQL_PWD`; others, such as `MYSQLD_EXPORTER_PASSWORD`, stay out.
- A password goes only through the environment (`-e NAME`, `MYSQL_PWD`) or an options file on an inherited descriptor; `xtrabackup` does not read `MYSQL_PWD`.
  - The wrapper passes the open descriptors of the caller from 3 up with `--preserve-fds=N`. The options file lives in `memfd` with mode `0600`, so the password never reaches a disk.
- The servers run with `--innodb-use-native-aio=0`.
  - With native AIO a MySQL server takes 8193 slots of `fs.aio-max-nr` of the host and MariaDB 2048, and does not start when the containers of other tests have taken them.
- A server stops with `podman stop -t 300`, and the stop counts as clean only when the container has exited with code `0`: a server that has outlived the timeout is killed and fails the test.
- The path of the socket file must not exceed 103 bytes; with a longer path the test fails and asks for a shorter `TMPDIR`.

The stand starts the servers from a copy of the server program, not from `/usr/sbin/mysqld`.

- An AppArmor profile of the host, such as `usr.sbin.mysqld` of the package `mysql-server` of Ubuntu, attaches by the path of the program and confines even a server inside a rootless podman container.
- The image `ubuntu-24.04` of the GitHub runners installs `mysql-server`, so a runner is expected to have this profile; the step `apparmor profiles` of the job `mysql` shows whether it is loaded.
- Under the profile the server does not read `/etc/my.cnf` and `/usr/share/mysql-<series>/`, listens on `/var/lib/mysql/mysql.sock` and cannot be removed by `podman rm`.
- The entrypoint of the container of a server is `sh` with a script that copies `/usr/sbin/mysqld` (`/usr/sbin/mariadbd` for MariaDB) into a new directory of the test, puts it first in `PATH` and runs `docker-entrypoint.sh`.
  - A new copy is made for each start of the container.
  - MySQL gets `--basedir=/usr`, because the copy takes the base directory from its own path and loses the messages, the plugins and the data of ICU of the image.
  - MariaDB gets `MYSQLD_BOOTSTRAP` with the path of the copy, so that `mariadb-install-db` starts the initialization server from it.
- After the server is ready the stand compares `@@socket` of the server with the socket of the image.
  - A mismatch stops the test with an error that names the AppArmor profile as a probable cause and shows the label of the process 1 of the container.
  - The error suggests `sudo aa-status | grep -E 'mysqld|mariadbd'`.
- The job `mysql` of `build.yaml` has two diagnostic steps: `apparmor profiles` lists the profiles of the runner before the checks, and `apparmor denials` prints the last 40 denials of the kernel log after a failure.

The servers start in parallel and a cold image takes long to pull, so some calls of podman have a limit of 3 minutes:

- `podman inspect` and `podman exec` of the wrappers of the programs;
- the read of the label of the process 1 after a socket error;
- the common deadline of `podman stop` and `podman inspect` of a stop, on top of the timeout of the stop.

The probe of readiness and the check that the container runs still make attempts of 10 seconds each until the readiness limit of the stand.

`TestMysqlDumps` runs on MySQL 8.4 and 9.7 and on MariaDB 10.11, 11.4 and 11.8. It backs up two databases with both values of `client`, both values of `run_on` and the transports `local` and `ssh`.

It restores the revision with `mega-doub restore` and loads the dumps into a new server. `TestMysqlDumpsFamily` checks the error of a source on a server of the other family. The tests need podman, `sshd` and `ssh-keygen`.

`TestMysqlPhysical` runs on the same versions. It copies a server under load with `stream`, with `unpack` and with `target_dir` and `prepare`, restores the revision and starts a server on each copy.

`TestMysqlPhysicalKilled` kills `mega-doub` in the middle of a copy with `target_dir`. The tests of physical copies need podman, `rsync`, `sshd` and `ssh-keygen`.

`TestMysqlFreeze` runs on the same versions. It backs up the data directory of a server with the source `files` under `mysql-ftwrl`, with the client `driver` on a local target and with the client `mysql` over ssh.

A write waits in the window and passes after the thaw, after `SIGKILL` of `mega-doub` and after `max_freeze`. The test needs podman, `awk`, `readlink`, `rsync`, `sh`, `sleep` that takes fractions of a second, `ssh`, `sshd` and `ssh-keygen`, and `go` when `MEGA_DOUB_BIN` is not set.

`TestMysqlFilesLeftovers` checks on MySQL 8.4 and MariaDB 10.11, on a local target and over ssh, that `backup` refuses to run both before `rsync` of a killed run starts and while it copies. It needs `ps` in addition to the programs of `TestMysqlFreeze`.

## Usage

```text
mega-doub [global flags] <command> [flags]
```

Commands:

- `init` – initialize the storage, see [Storage](#storage);
- `backup [--accept-large-expensive-downloads]` – collect the data of the targets, back it up, prune when `prune.enabled` is set and run the checks, see [Storage](#storage) and [Checks of backup](#checks-of-backup);
- `prune` – prune old revisions in the storage by `prune.keep`, see [Storage](#storage);
- `list [--revision N] [--files]` – list the revisions of the storage or the files of a revision, see [list](#list);
- `check [flags]` – check the revisions of the storage by their metadata, chunks or files, see [check and repair](#check-and-repair);
- `repair [--resurrect] [--rewrite] [flags]` – repair the storage with at least one of the two and the flags of `check`, see [check and repair](#check-and-repair);
- `restore --revision N [flags] [-- PATTERN...]` – restore a revision or a part of it into a directory, see [restore](#restore);
- `verify [--revision N] [--bytes BUDGET] [--report PATH]` – check that a revision restores by a test restore of a part of it, see [verify](#verify);
- `config validate [--resolve]` – validate the configuration file, with `--resolve` also resolve the secrets, see [Secrets](#secrets);
- `config show` – print the effective configuration of the file, without the overrides of `global.retry` from the environment, with the secrets masked, see [Output](#output);
- `version` – print `mega-doub <version> (<commit>)`, same as `--version` given without a command;
- `help [command]` – print help, same as `--help` and `-h`.

Global flags are accepted before and after the command name:

- `--config`, `-c` – configuration file, `/usr/local/etc/mega-doub/main.yaml` by default;
- `--log-level` – `debug`, `info`, `warn` or `error`, `info` by default;
- `--log-format` – `text` or `json`, `text` by default;
- `--no-progress` – draw no progress bar, whatever `global.progress` holds;
- `--dry-run` – plan the run without changes: resolve the secrets, log `command`, print the configuration, log `dry run, nothing to do` and exit with `0`; the storage is not opened, see [Output](#output).

## Configuration

The configuration is one YAML document, `/usr/local/etc/mega-doub/main.yaml` by default or the file given with `--config`. The commented example [golang/testdata/example.yaml](golang/testdata/example.yaml) shows the layout, and [golang/testdata/example-vault.yaml](golang/testdata/example-vault.yaml) takes the secrets from Vault with `vault:` references.

- The file is at most 1048576 bytes; an empty file, a file of comments only and a `null` document are errors.
- Loading is strict: an unknown key at any level and a repeated key in one mapping are errors, also for keys that come from an alias or `<<`.
- Anchors, aliases and the merge key `<<` are allowed anywhere; nesting deeper than 64 levels and excessive alias expansion are errors. The `templates` section holds anchors: a template is checked only where it is used, an unused one is not checked.
- `<<` takes one alias or a list such as `<<: [*a, *b]`; two `<<` keys in one mapping are an error. A local key overrides the same key from `<<`, an earlier template of the list overrides a later one. A repeated template name in `templates` is not detected.
- A missing key and an explicit `null` select the default; an explicit `0`, `false` or `''` is kept.
- `global.copy_dir`, `global.state_dir` and `global.restore_dir` default to `/var/lib/mega-doub/{copy,state,restore}/<instance>`, three directories next to each other.
  - `global.restore_dir` is the directory of restores: `restore` without `--dir` writes into `<restore_dir>/<revision>`, and `verify` uses a temporary `.verify-<random>` in it.
  - An explicit empty string is an error: `must be an absolute path`.
- Durations need a unit, such as `30s` or `12h`; only `0` is allowed without one. Sizes take an optional `K`, `M`, `G` or `T` suffix, a plain number is bytes.
- Booleans are `true`, `false`, `yes`, `no`, `on` and `off` in lower case, capitalized or in upper case, and `y`, `Y`, `n`, `N`; `1`, `0` and a quoted `'true'` are errors.
- `global.log_level` and `global.log_format` take the values of `--log-level` and `--log-format`; a flag given explicitly wins over the file.
- `global.progress` is the list of the elements of the progress bar of `backup`, `restore` and `verify`, in any order; the default is all six.
  - `bytes` – the bytes done and the total, `elapsed` – the time since the start, `rate` – the speed, `bar` – the bar itself, `percent` – the share done and `eta` – the time left.
  - The bar shows the elements in this order whatever the order of the list, and the other commands draw no bar.
  - An empty list `[]` and `--no-progress` turn the bar off, and `--no-progress=false` does not turn on the bar of an empty list.
  - A string, such as the former `auto`, `always` or `never`, is an error of loading that asks for a list.
  - An unknown or a repeated element is a problem of the validation at the element, such as `global.progress[1]`.
- `global.retry` defaults to the values of go-lib-ci: `max_retries_time: 111s`, `backoff_initial: 1s`, `backoff_step: 1s`, `backoff_step_attempts: 3` and `backoff_cap: 7s`; explicit values are kept as written. As in go-lib-ci, `max_retries_time: 0` selects the default, a negative value disables the retries and a positive one limits the total wait between the attempts of one request, the time of the attempts is not counted; a `backoff_*` value of `0` or below selects its default. The schedule applies to every request to Vault, see [Secrets](#secrets).
- The environment variables `MAX_RETRIES_TIME`, `BACKOFF_INITIAL`, `BACKOFF_STEP`, `BACKOFF_STEP_ATTEMPTS` and `BACKOFF_CAP` override `global.retry.max_retries_time`, `backoff_initial`, `backoff_step`, `backoff_step_attempts` and `backoff_cap`: the environment wins over the file, which wins over the default, and an empty variable counts as unset. They are read with every file that is read, `config show` included, and take a Go duration, such as `30s` or `-1s`, or an integer for `BACKOFF_STEP_ATTEMPTS`. The same rules apply: `MAX_RETRIES_TIME=0s` selects the default of go-lib-ci (111 seconds), a negative value disables the retries and a `BACKOFF_*` value of `0` or below selects its default.
- `global.timeout`, `12h` by default, limits `init`, `backup`, `prune`, `list`, `check`, `repair` and `verify` from the end of the validation of the file: the resolution of the secrets and the work of the command count.
  - `restore` has no limit: only a signal stops it, with the exit code `4`.
  - When the limit runs out, the run stops as on a signal, logs `level=ERROR msg="timed out"` with the field `timeout`, the effective value such as `12h0m0s`, instead of `interrupted` and exits with `4`.
  - A signal is logged as `interrupted` as before, and a signal that comes after the expiry adds that record.
  - A signal or the timeout stops the wait between the attempts of a request to the storage at once and a backup or a prune at the next check of duplicacy, which may take a while.
  - A request that comes while a backup uploads its revision at the end or while a prune changes the storage in its final step does not stop them: they complete, and the run still exits with `4`.
  - The limit and a signal stop the work cooperatively, so a write of the output that nobody reads delays the exit until the write ends.

Every problem of the file is logged at once as a separate record `level=ERROR msg="invalid configuration"` with the fields `file` (absolute path), `line`, `column`, `path` and `error`, ordered by position with the problems without a position last in the order they are found, and the exit code is `2`. An environment variable of `global.retry` that does not parse is such a problem too: its `file` is `<env NAME>`, such as `file="<env MAX_RETRIES_TIME>"`, its `path` is the key it overrides, such as `global.retry.max_retries_time`, it has no position, and the file is not validated then. After the file loads, every variable of `global.retry` taken from the environment is logged before the records of the validation as `level=DEBUG msg="retry option from environment"` with the fields `variable` and `value`, the value as written. The path names the key where it is used, with list indexes, such as `targets[1].sources[0].port`, `prune.keep[2]` or `storage.keys.b2_id`; a key with characters other than ASCII letters, digits, `_` and `-` is quoted in brackets as a Go string, such as `storage.keys["a.b"]` or `storage.keys[""]` for an empty one. The position is where the key or the value is written: a key or a value that comes from a template through `<<` and a value given by an alias are reported at their line in the template or at the anchor, once for every place that uses them, or once without a path when the path is not known, while an alias written as a key is reported where it is written. A field without a value is left out: a problem without a known position has no `line` and `column`, a problem whose path is not certain, such as a value of an alias used by fields of different types, has no `path`. `mega-doub config validate` checks the file and, when it has no problems and with `--resolve` all its secrets resolve, logs `level=INFO msg="configuration is valid"` with the absolute path in the field `config`; the `command` record of the other commands carries the same path.

A file that loads is validated next, a file that fails to load is not. The problems of the validation are logged all at once in the same way and give the exit code `2`; a problem of a field is reported at its value, an explicit `null` included, or at the key of the nearest present ancestor when the field is missing; a problem of `global.retry` that a value from the environment causes has the `file` `<env NAME>` of the variable and no position. Warnings are logged before the problems as `level=WARN msg="configuration warning"` with the same fields and `warning` instead of `error`, they do not change the exit code. The rules:

- `global.instance` matches `^[A-Za-z0-9_-]+$`, `global.parallel_targets` and `global.parallel_sources` are at least `1`, every element of `global.progress` is one of `bytes`, `elapsed`, `rate`, `bar`, `percent` and `eta` and is not repeated, `global.timeout` is above zero; an empty string is checked like any other value.
- `global.copy_dir` and `global.state_dir` are absolute paths that are neither equal nor inside each other.
  - They are compared as written after cleaning, without resolving links and with letter case: `/a/copy` and `/a/copy2` pass, while `copy_dir: /` holds any `state_dir`.
- `global.restore_dir` is an absolute path that is neither equal to `global.copy_dir` or `global.state_dir`, nor inside either of them, nor holds either of them; the problems are reported at `global.restore_dir`.
- A local storage, the path of a valid `storage.url` that is an absolute path or follows `flat://` or `samba://`, is compared the same way with each of the three directories that is an absolute path.
  - A backup would put the storage or the state of the run into the archive, and a restore would write into the storage.
  - It is neither equal to the directory, nor inside it, nor holds it. Every such directory gives its own problem at `storage.url`, in the order `global.copy_dir`, `global.state_dir`, `global.restore_dir`.
  - The problem is `must differ from <key>`, `must not be inside <key>` or `must not hold <key>`, with the key of the directory, such as `global.copy_dir`, as `<key>`.
  - A storage URL of another form is not compared.
- `global.retry`, with the overrides from the environment applied: the effective `backoff_cap`, after the defaults replace the values of `0` and below, is not less than the effective `backoff_initial`, and `(backoff_cap / backoff_step + 1) * backoff_step_attempts` of the effective values with integer division fits a signed 64-bit integer; there are no other limits.
- An empty string in a required field is reported as `required` only, without the checks of its format; an empty string in an optional field, such as `vault.address` or `vault.ca_file`, means it is not set.
- `vault.address` and `vault.token` are required when a secret reference starts with `vault:`, except `vault.token` itself and the fields that a local target does not allow; a malformed `vault:` reference counts too. `vault.address`, when set, is an `http` or `https` URL with a host, an optional port from `1` to `65535`, an optional path `/` and without user information, query and fragment; only the first broken rule is reported, without the address. An `http` address gives the warning `vault token is sent in clear text`. `vault.token` is not a `vault:` reference, `vault.timeout` is above zero and `vault.ca_file`, when set, is an absolute path.
- `storage.name` is not empty and not `ssh` in any letter case. `storage.url` has a form that duplicacy creates a storage from: an absolute path, such as `/srv/backup`, or `flat://` or `samba://` followed by an absolute path, such as `flat:///srv/backup`, for a local storage that is not the root directory; or a URL `<type>://[<user>@]<host>[/<path>]` of the type `sftp`, `sftpc`, `s3`, `s3c`, `minio`, `minios`, `wasabi`, `dropbox`, `b2`, `b2-custom`, `azure`, `acd`, `gcs`, `gcd`, `one`, `odb`, `hubic`, `swift`, `webdav`, `webdav-http`, `fabric`, `storj` or `smb` in lower case, such as `b2://bucket/prefix` or `sftp://user@host/path`. `sftp` and `sftpc` need a path, `azure` a container, such as `azure://account/container`, `webdav`, `webdav-http` and `smb` a user, `smb` a share followed by `/`, such as `smb://user@host/share/` or `smb://user@host/share/path`, and `b2-custom` a bucket after the download host, such as `b2-custom://host/bucket`; the values of the host and the port are not checked, an empty host is a form error, and a path of `sftp` and `sftpc` is not made of slashes only. The user information has no password, an empty one included, and a colon in the user, such as the Swift name `tenant:user`, counts as a password and is rejected: the password of a user is a key of `storage.keys`, such as `ssh_password`. Only the first broken rule is reported, the URL is never logged. `storage.snapshot_id` matches `^[A-Za-z0-9_-]+$`, `storage.password` is required, `storage.threads` is at least `1`, and every key of `storage.keys` and its value are not empty.
- With a valid `storage.url`, `storage.keys` has only the keys of its type, named without the prefix of `storage.name`, and all the required ones: `b2` and `b2-custom` require `b2_id` and `b2_key`; `s3`, `s3c`, `minio` and `minios` – `s3_id` and `s3_secret`; `wasabi` – `wasabi_key` and `wasabi_secret`; `azure` – `azure_key`; `gcs` – `gcs_token`; `gcd` – `gcd_token`; `dropbox` – `dropbox_token`; `acd` – `acd_token`; `hubic` – `hubic_token`; `swift` – `swift_key`; `webdav` and `webdav-http` – `webdav_password`; `fabric` – `fabric_token`; `storj` – `storj_key` and `storj_passphrase`; `smb` – `smb_password`; `one` – `one_token` with the optional `one_client_id` and `one_client_secret`, `odb` – `odb_token` with the optional `odb_client_id` and `odb_client_secret`. `sftp` and `sftpc` take the optional `ssh_password`, `ssh_key_file` and `ssh_passphrase`, a local storage takes no keys. A missing required key is reported at its path, such as `storage.keys.b2_id`, at the key `keys` or `storage`, and a key of another type or `password`, which is `storage.password`, at the key itself. `ssh_key_file`, `gcs_token`, `gcd_token`, `acd_token`, `hubic_token`, `one_token` and `odb_token` hold paths of files: an `env:`, `vault:` or `plain:` reference gives the path, while a `file:` reference gives the content of its file. The values of the keys and the storage itself are not checked, nor is the length of `storage.password`: duplicacy requires a storage password of at least 8 bytes when it creates the storage.
- Every element of `prune.keep` is `n:m` without spaces: keep one snapshot every `n` days for the snapshots older than `m` days, `n` of `0` removes them. Both numbers fit an integer, `m` is at least `1` and strictly decreases along the list, while `n` is not ordered; an element gets at most one problem. The format is always checked, a non-empty `prune.keep` is required when `prune.enabled` is set; `prune.threads` is at least `1`. The command `prune` requires a non-empty `prune.keep` also when `prune.enabled` is not set: without it `prune`, `--dry-run` included, logs `level=ERROR msg="invalid configuration"` with the fields `file`, `line` and `column` of the value or of the nearest present key, `path=prune.keep` and `error="required by the command prune"` before the secrets are resolved and exits with `2`. `prune.exclusive: true` gives the warning `exclusive prune removes the chunks at once, it is safe only when nothing else uses the storage`: an exclusive prune deletes the unreferenced chunks at once instead of keeping them as fossils, so it must run only while no backup of another instance or computer writes to the storage.
- `check.every` is not negative and is above zero when `check.enabled` is set; `check.threads` and `check.chunks_max_revisions` are at least `1`.
- An explicit `check.test_restore_every`, `check.chunks_every` or `check.files_every` is above zero while `check.enabled` and its level are set; a period taken from `check.every` is reported at `check.every` only.
- A budget `check.test_restore_bytes` of `0` or a share above `100%` is a problem while `check.enabled` and `check.test_restore` are set, see [Checks of backup](#checks-of-backup).
- A budget `-1` of the enabled level 3, `check.chunks: true` and `check.files: true` while `check.enabled` is set are warnings about the cost; they name the flag `--accept-large-expensive-downloads`.
- An empty or missing `targets` gives the warning `no targets configured`. Every target has a `name` that matches `^[A-Za-z0-9_][A-Za-z0-9_.-]*$`, so `.`, `..` and a name starting with `.` or `-` fail, unique among the targets, and a `transport` of `local` or `ssh`. A target without sources gives the warning `target "<name>" has no sources`.
- An `ssh` target requires `host`, `user` and `known_hosts`, an absolute path; `port` is from `1` to `65535`, `connect_timeout` is above zero and `auth` is a non-empty list of `agent`, `key` and `password` without repeats. `key` is required when `auth` has `key` and `password` when it has `password`; a `key` or a `password` without its method is allowed, a non-empty `key_passphrase` requires `key` in `auth`.
- A `local` target has none of `host`, `user`, `port`, `auth`, `key`, `key_passphrase`, `password`, `known_hosts` and `connect_timeout`, also through `<<`; every such field is reported at its key, an explicit `null` is allowed and `''` is not.
- Every source has an `id` that matches the pattern of `name` and is unique inside its target; the problems of the source type are reported too.
- A repeated `name` or `id` is reported at the key of every repeat after the first, an empty one only as `required`.
- The source types are [`files`](#files-source), [`rclone`](#rclone-source), [`mongodb`](#mongodb-source), the MySQL and MariaDB types and the PostgreSQL types:
  - `mysqldump`, `mariadb-dump`, `xtrabackup` and `mariadb-backup`, see [MySQL and MariaDB sources](#mysql-and-mariadb-sources);
  - [`pg_dump`](#pg_dump), [`pg_dumpall`](#pg_dumpall) and [`pg_basebackup`](#pg_basebackup), see [PostgreSQL sources](#postgresql-sources).
- The `hooks` of targets and sources follow the rules of [Hooks](#hooks).
- Every secret reference has the syntax of its prefix below, except the fields that a local target does not allow, a `vault:` reference in `vault.token` and the keys of `storage.keys` rejected as keys of another type or `password`; a broken reference is reported without its value.

### Secrets

A secret field – `vault.token`, `storage.password`, the values of `storage.keys`, `targets[].key`, `targets[].key_passphrase`, `targets[].password` and the secret fields of the sources – holds a reference:

- `plain:<value>` – the value itself;
- `env:<NAME>` – the environment variable `NAME`;
- `file:<absolute path>` – the content of the file without the surrounding whitespace;
- `vault:<mount>/<path>/<key>` – the key of a secret of the Vault KV version 2 engine at `vault.address`;
- a string without a prefix is taken as `plain:` with the warning `value without prefix is treated as plain`, so a typo in a prefix, such as `evn:X`, gives a plain value with this warning.

The commands `init`, `backup` and `prune` resolve every reference after the validation and before anything else, also with `--dry-run`. The commands that read the storage, `list`, `check`, `repair`, `restore` and `verify`, resolve only the references of `storage.*` and `vault.*`.

`config validate --resolve` resolves every reference after the validation, while `config validate` without the flag and `config show` do not resolve. The reference in `vault.token` is not resolved with them: the Vault client resolves it at the first `vault:` reference, so without `vault:` references `vault.token` is not read and Vault gets no request.

The references are resolved one by one in a fixed order of the fields of the configuration, which does not depend on the order of the sections in the file. A value is read once per run and is never written to the log or the output, while a failure is not remembered, so a later request of the same reference reads its source again; the Vault client below has two exceptions:

- `plain:` and a string without a prefix give the value as it is;
- `env:` gives the value of the variable as it is, the surrounding whitespace included; a variable that is not set or is empty is an error;
- `file:` gives the content of a regular file or of a link to one, such as a file in `/run/secrets`, without a leading UTF-8 byte order mark and the surrounding whitespace, a trailing CR included; a directory, a device, a named pipe, a socket, a file larger than 65536 bytes and a file that is empty after the trimming are errors;
- `vault:` reads the key from the Vault KV version 2 engine at `vault.address` with the token of `vault.token`: an `env:`, `file:` or `plain:` reference or a string without a prefix. An empty token and a token with a byte other than the printable ASCII characters from `0x21` to `0x7e` are errors that name neither the token nor its byte; as `env:` keeps the value as it is, a trailing newline or a space in the variable is an error too, while `file:` trims the surrounding whitespace. One client serves the run and makes its requests one at a time; `vault.timeout`, `30s` by default, limits one attempt of a request as a whole: the connection, TLS, the response headers and the body. A missing secret, a missing key, an empty or non-string value, a response body larger than 1 MiB (1048576 bytes), a failed connection and a response other than `2xx`, such as `vault returned 403`, are errors; redirects are not followed, so a `3xx` response is the error `vault returned <code>` too. The errors name the path of the secret but never the URL, the token or the body of the response; the error of a failed connection may name the host and the port. A failed connection, a timeout of an attempt and a `429` or `5xx` response are retried on the schedule of `global.retry`: its `max_retries_time` limits the wait between the attempts of one request, the time of the attempts is not counted, and the header `Retry-After` is ignored. The other errors are not retried: `403`, `404`, a `3xx` response and any other response outside `2xx` except `429` and `5xx`, a failed verification of the certificate, an `https://` address on a port that serves plain HTTP and a response body larger than 1 MiB, the error `vault response is too large`. Every failed attempt that is retried, the last one included, is logged as `level=WARN msg="vault request failed"` with the fields `operation`, such as `vault read depot/mega-doub/prod` for `vault:depot/mega-doub/prod/<key>`, `attempt`, the number of the attempt from 1, and `error`, which names neither the URL nor the token. A request that runs out of the retries on a failed connection, a timeout, `429` or `5xx`, also when the retries are disabled, is remembered for the run: Vault counts as unavailable, and the other `vault:` references get the same error at once without a request, so the budget is spent once per run. A cancellation of the run during a request or the wait between the attempts stops it with the exit code `4` and is not remembered. The proxy and the trusted certificates come from the environment: `HTTP_PROXY` for an `http://` address, `HTTPS_PROXY`, `NO_PROXY` and their lower-case forms, `SSL_CERT_FILE` and `SSL_CERT_DIR`; requests to loopback addresses bypass the proxy. For an `https` address the client uses TLS 1.2 at least and never turns the verification of TLS off, and `vault.ca_file` adds the certificates of its file to these trusted certificates; with an `http` address the client neither reads nor uses `vault.ca_file` at run time. `config validate` without `--resolve` checks only that the path of `vault.ca_file` is absolute, whatever the scheme of the address. For an `https` address the file is read when the client is created at the first `vault:` reference, after the token has resolved, so with an unresolved token the file is not read and its errors show only after the token is fixed, and it is parsed with Go `encoding/pem` and `crypto/x509`: it is a regular file of at most 1 MiB (1048576 bytes) with a leading UTF-8 byte order mark dropped, every PEM block that `encoding/pem` decodes is a `CERTIFICATE` without headers that parses, at least one block is there and only whitespace follows the last decoded block. Anything else is an error: a missing file, a file that is not regular or is larger than 1 MiB, a file without certificates, another type of a block, a block with headers, a certificate that does not parse and other data after the last block. The error of a block names its number, counted from 1 over the blocks that `encoding/pem` decoded only; for a block of another type it quotes the first 64 characters of the type with the escapes of Go `%q`, so an ASCII control byte takes four characters and another escaped character up to ten, and for a certificate that does not parse it adds the error of `crypto/x509`, which may quote a field of the certificate, such as a name or a URI. Apart from the type and the error of `crypto/x509`, no error quotes the content of the file, the base64 body of a block included. `encoding/pem` skips without an error everything it does not decode as a block, and the certificates of such a block are not added to the trusted ones: text before and between the blocks, a block with broken base64, a block with other text on its `-----BEGIN` or `-----END` line, as when two files are joined and the first does not end with a newline, a `-----BEGIN` line with a tab instead of the space, and lines separated by a byte other than `\n`, such as `\r` alone; a leading byte order mark is dropped only at the start of the file. An error comes only when no decoded block follows the skipped content: `no certificates found` or `trailing data after block N`. A certificate that did not get into the pool shows up as a TLS verification error when connecting to Vault only if the Vault server requires that certificate. The client is created once per run, and a failure to create it – the token does not resolve, `vault.ca_file` is broken or the system certificates fail to load – is remembered for the run: the other `vault:` references get the same error without a new attempt, an exception from the rule that a failure is not remembered, like the unavailable Vault above.

Every reference that fails is logged at once as a separate record `level=ERROR msg="secret resolution failed"` with the fields `path`, `kind` (`plain`, `env`, `file` or `vault`), `file` (absolute path), `line` and `column` of the value and `error`, which names the variable or the path but never the value, ordered by position, and the exit code is `2` with nothing in stdout. A failure of the token of Vault is logged once as a record with `path=vault.token`, the `kind` of the reference of the token, the position of its value and the full error, and every `vault:` reference that it fails gets a record with the short error `vault token is unresolved`; a failure of `vault.ca_file` or of the system certificates is logged with its full error at every `vault:` reference. When every reference resolves, `level=INFO msg="secrets resolved"` is logged with the number of the references in the field `count`. A boolean flag with a value is written as `--resolve=false` or `--dry-run=false`: `--resolve false` gives an extra argument and the exit code `2`.

## Collection

`mega-doub backup` collects the data of `targets` into `global.copy_dir` before the backup, see [Storage](#storage). The data of a source goes to `<copy_dir>/<target>/<source>`, the `name` of the target and the `id` of the source. The targets run in parallel up to `global.parallel_targets`, the sources of a target up to `global.parallel_sources`.

- Without targets nothing is collected and the run writes no records of the collection: it goes on with the steps of `backup`, see [Storage](#storage).
- A failed source or target does not stop the run: its data stays in the copy directory, but step 4 of `backup` removes the `.part` files, see [Storage](#storage). A skipped source is not a failure.
- After a failed source or target, or with a freeze marker or a marker of a hook left, the run exits with `1` when the backup and, with `prune.enabled`, the prune succeed, see [Exit codes](#exit-codes).
- An entry of `global.copy_dir` or of the directory of a target without a target or a source in the configuration stays in the copy directory, except `.part` files that step 4 of `backup` removes, see [Storage](#storage).

A signal or `global.timeout` during the collection stops it, and the run removes no `.part` files, does not back up and exits with `4`.

- A program on the host of mega-doub gets `SIGTERM` to its process group and `SIGKILL` 10 seconds later.
- When mega-doub itself gets `SIGKILL`, its programs on this host get no signal, since each runs in its own process group, and run to their end.
- Under systemd the default `KillMode=control-group` stops them together with the unit.
- After a run from cron the old `rsync` may still write into the copy directory: the next `backup` then refuses to run, except as described in [Files source](#files-source).
- Under `sudo` only the command that `sudo` starts gets the signals: its descendants that run as root, and the command itself when it ignores `SIGTERM`, may outlive the stop.
- On an `ssh` target only the remote program of the session gets the signals, its children are not tracked.

The collection logs these records, the values of the secrets of the storage in the fields `error`, `reason`, `text` and `item` replaced with `***`:

- `level=INFO msg="collection started"` with `run_id`, the identifier of the run, and `targets`;
- `level=INFO msg="source completed"` with `target`, `source`, `duration_ms`, `bytes`, `files` and `warnings`, then `level=WARN msg="source warning"` with `target`, `source` and `text` for every warning;
- `level=INFO msg="source item skipped"` with `target`, `source`, `item`, the name of the item, and `reason` for every item that a source did not collect and that is not an error;
  - It is written only when the source ends as ok or failed, also when `Run` fails and when the wrapper of the source fails after a successful `Run`; a source that ends as skipped or interrupted writes none.
  - After `source completed` and all `source warning` records of an ok source, and before `source failed` of a failed one.
  - The skipped items are not part of the summary.
  - A source must not put its own secrets, such as a database password, into an item name or a reason: only the secrets of the storage are masked.
- `level=ERROR msg="source failed"` with `target`, `source` and `error`, `level=ERROR msg="target failed"` with `target` and `error`;
- `level=WARN msg="source skipped"` with `target`, `source` and `reason`, `level=WARN msg="target skipped"` with `target` and `reason`;
- `level=WARN msg="copy entry not in configuration"` with `path`, relative to `global.copy_dir`, for every extra entry, or with `error` when a directory cannot be read; nothing is checked after a stop;
- `level=INFO msg="collection completed"` with `run_id`, `sources`, all the sources of the configuration, `failed`, `skipped`, `interrupted` and `duration_ms`, also after a stop.

A collection that the runner refuses to start logs `level=ERROR msg="collection failed"` with `error` and exits with `2`; a valid configuration does not lead there.

### ssh targets

The transport of an `ssh` target runs the commands that its sources execute through it over one connection, opened at the first command within `connect_timeout`. A lost connection is not opened again: the later commands through the transport fail.

A source may also open its own connections to the host of the target, as `files` does with a local `rsync` over its own SSH: a lost transport connection does not touch them, and the transport neither counts nor limits them.

- The login shell of `user` on the target must understand the quotes of POSIX `sh`.
- `agent` and `key` of `auth` are one method, `publickey`, at the place of the first of them: with `auth: [agent, password, key]` the key goes before the password.
- Many keys in the agent may exhaust `MaxAuthTries` of the server, then `key` goes first in `auth`.
- The key types of the host in `known_hosts` come first, a host key of another type is rejected with its fingerprint.
- A command of an `ssh` target cannot choose its working directory.
- The transport connection has `parallel_sources + 1 + held` service and `max(1, 10 - service)` data sessions.
  - `held` counts the service sessions that the sources of the target hold for their whole run: one for `mode: target_dir` of `xtrabackup` and `mariadb-backup`, one for a freezer that runs its program on the target.
  - A source with both holds two. Only the `parallel_sources` sources that hold the most count.
  - `sshd` refuses the sessions over its `MaxSessions`, `10` by default, and the source or the hook that needs one fails. When the sum of service and data sessions exceeds `MaxSessions`, raise it or lower `parallel_sources`.
  - The sum exceeds 10 when `parallel_sources + held` is at least 9: from 9 parallel sources without such sessions, from 5 when each of them holds one and from 3 when each holds two.
- The transport logs `level=INFO msg="ssh connected"` with `host`, `port` and `user`, and `msg="ssh keepalive failed"` at `DEBUG` with `host`, `port` and `error`; a lost connection shows in the errors of the commands.
- A method of `auth` that is not ready is skipped with `msg="ssh auth method skipped"` and the fields `method` and `reason`: at `DEBUG` for an agent without a socket, at `WARN` for a broken key or password.

## Files source

The source type `files` copies the paths of its target into `<copy_dir>/<target>/<source>` with the `rsync` of the system. It needs `rsync` on the host of mega-doub and on the target, and the OpenSSH client `ssh` on the host of mega-doub for an `ssh` target.

```yaml
sources:
  - id: etc
    type: files
    paths: ["/etc/./ssh", "/srv/www"]
    args: ["-aHAX", "--delete", "--exclude", "*.tmp"]
    rsync: rsync
    rsync_path: rsync
    sudo: false
    exit_codes:
      24: ok
```

- `paths` is required: a non-empty list of absolute paths on the target in the format of `rsync`, without NUL; `/./` and a trailing `/` keep their meaning in `rsync`.
- `args` are the options of `rsync` as they are, `[-aHAX, --delete]` by default. A list replaces the default as a whole, so it repeats the options of the default it needs, and an empty list `[]` gives none.
- `rsync` is the program on the host of mega-doub and `rsync_path` the program on an `ssh` target, `rsync` by default for both; an empty string is a problem.
- `sudo` runs `rsync` on the side of the data under `sudo -n`; without the key it is the `sudo` of the target.
- `exit_codes` gives `ok`, `warn` or `error` to a non-zero exit code of `rsync` from `1` to `255` and adds to the default `24: warn`; any other code is `error`.
- An `ssh` target needs `agent` or `key` in `auth` for `files`: otherwise the source gets the problem `files over ssh needs auth agent or key`.
- `config show` prints the effective `args`, `rsync`, `rsync_path` and `exit_codes`, an empty `args` as `[]`, and `sudo` only when it is set.
- The hooks of a `files` source follow [Hooks](#hooks): the `sudo` of a hook without the key comes from the target by the rules there, never from the `sudo` of the source.

mega-doub manages the transport, the layout of the copy, the temporary files and the statistics of `rsync`, so an element of `args` that touches them is a problem at the element, such as `targets[0].sources[1].args[2]`:

- the transport: `-e`, `--rsh`, `--rsync-path`, `-M`, `--remote-option`, `--server`, `--sender`, `--daemon`, `--config` and `--dparam`;
- the layout: `-R`, `--relative`, `--no-relative`, `--no-R` and `--files-from`;
- the temporary files: `-T`, `--temp-dir`, `--partial-dir`, `--inplace`, `--append`, `--append-verify` and `--delay-updates`;
- the statistics that mega-doub reads: `--stats`, `--info`, `-h`, `--human-readable`, `--no-human-readable`, `--no-h`, `-q`, `--quiet`, `--stderr` and `--msgs2stderr`;
- a run that copies nothing or changes the data of the target: `-n`, `--dry-run`, `--list-only`, `--remove-source-files`, `--remove-sent-files`, `--write-batch`, `--only-write-batch`, `--read-batch` and `--write-devices`;
- a run that only prints or detaches: `--help`, `-V`, `--version`, `--detach` and `--no-detach`, and the word `help` in the value of `--debug`;
- `--`, an empty element, an element that is neither an option nor the value of one, and a rule that clears the filters: `!` or `clear` in `--filter` or `-f`, `!` in `--exclude` or `--include`.

A short option is checked inside a group too, such as `-an`. The value of an option, after `=` or as the next element, is not taken for an option, and an unknown long option takes no value.

`rsync` runs once for all the paths, in short `<rsync> <args> -R --partial-dir=<dir> --stats --no-human-readable <paths> <copy_dir>/<target>/<source>/`; the options below come on top of it.

- `-R` keeps a path as a whole: `/srv/www` lands in `<copy_dir>/<target>/<source>/srv/www`.
- `/./` is the point where `-R` cuts the path: `/etc/./ssh` lands in `<copy_dir>/<target>/<source>/ssh`.
- On a `local` target the command excludes `global.state_dir` and the copy directory of the source, so the copy does not take itself; a path inside them is an error of the source.

A `local` target runs `rsync` on this host, under `sudo -n` with `sudo`. An `ssh` target runs the local `rsync` with its own `ssh` in `-e`, apart from the connection of the transport, see [ssh targets](#ssh-targets):

- `ssh` gets `-F /dev/null`, `StrictHostKeyChecking=yes`, the `known_hosts` of the target as `UserKnownHostsFile` without global known hosts, `ServerAliveInterval=30`, `port` and `user`.
- `connect_timeout` becomes `ConnectTimeout` in whole seconds, rounded up.
- `key` goes into a file `0600` in a directory `files-*` `0700` in `global.state_dir`, is passed as `IdentityFile` and removed after `rsync`; after a crash a later `backup` tries to remove it, see the end of this section.
- With `agent` in `auth` the keys of the agent of `SSH_AUTH_SOCK` are offered too; without it the agent is off and only `key` is offered.
- A `key_passphrase` reaches `ssh` through `SSH_ASKPASS` with `SSH_ASKPASS_REQUIRE=force`: a script in the same directory prints it from the environment of `rsync`, so the passphrase is in no command line.
- `rsync_path` is the program on the target: with `sudo` it runs as `sudo -n <rsync_path>`, so the sudoers rule of `user` must allow it without a password.
- Before the copy the source logs the version of `rsync` on this host and, for an `ssh` target, of `rsync_path` through the transport, without `sudo`.
- A failed query of the version is a warning of the source; mega-doub does not require a minimal version of `rsync`.

On a `local` target with `sudo` while mega-doub does not run as root, the copy belongs to the user of mega-doub, as with an `ssh` target, so mega-doub can read it:

- the source adds `--chmod=Du+rwx,Fu+r` and `--chown=<euid>:<egid>` of mega-doub after `args`: the owner may read the files and use the directories;
- `--chown` is not added when `args` has `--chown`, `--usermap` or `--groupmap`, which `rsync` does not take together with it: the owner is then up to these options;
- `--chown` also rewrites the named entries of the ACLs to the user of mega-doub, so the ACLs of the copy differ from the original;
- as root and on an `ssh` target the command stays as it is.

The interrupted and the removed files:

- `--partial-dir` is `<state_dir>/rsync-partial/<target>/<source>` with the mode `0700`.
  - An interrupted file goes there only when `rsync` ends itself, on an error or a signal it handles, not on `SIGKILL`.
  - The next run resumes it when `rsync` does not copy files whole.
- The directory is removed after a run that succeeds or ends with an exit code of `ok` or `warn`, and kept after a failure.
- `rsync` copies whole on a `local` target by default and with `--whole-file` in `args` on any target, so there is no resume; `--no-whole-file` in `args` turns it on for `local`.
- During a transfer `rsync` writes the temporary file `.<name>.<suffix>` in the directory of the file and removes it on an error or a signal; after `SIGKILL`, which a stop sends 10 seconds after `SIGTERM`, the file stays.
- With `global.state_dir` on another file system than the copy directory, an interrupted transfer may leave such a file in the copy.
  - A later run with a deletion option removes it only inside a directory of `paths`, and not when that run skips the deletion as below.
  - A run whose source fails may carry this file into the revision.
- A deletion option of `rsync`, such as the `--delete` of the default `args` or `--delete-delay`, removes from the copy what is gone on the target.
  - It works only inside the directories of `paths`: the neighbors of a single-file path stay.
- `rsync` skips the deletion after an I/O error on the sending side unless `args` has `--ignore-errors`.
- `args` without any deletion option keep in the copy the files that are gone on the target.
- Step 4 of `backup` removes the files whose names end with `.part` from the copy after every collection that is not interrupted, see [Storage](#storage): links are not followed, a directory with such a name stays.
  - Such files of the target do not go into the revision and `rsync` copies them again on every run, except behind a link right in `global.copy_dir`, see [Storage](#storage).

The exit code of `rsync`:

- `0` with the statistics of `--stats` is a success, `0` without them fails the source: `rsync` has copied nothing or its output has changed.
- A non-zero code goes by `exit_codes`: `ok` is a success, `warn` a success with a warning of the source and `error` fails the source; `24`, a file that vanished during the copy, is `warn` by default.
- `ok` and `warn` without the statistics give the warning `rsync printed no statistics`. After a signal or `global.timeout` the code of `rsync` is not taken through `exit_codes`.

The source logs these records besides the records of [Collection](#collection):

- `level=INFO msg="rsync version"` with `target`, `source`, `side`, `local` or `remote`, and `version`, the first line of `rsync --version`;
- `level=INFO msg="rsync stats"` with `target`, `source`, `files`, `transferred_files`, `bytes` and `transferred_bytes`;
- `msg="rsync output"` with `target`, `source`, `stream` and `line`: at `DEBUG` for a line of stdout that is not a statistic, at `INFO` for a line of stderr.

After `SIGKILL` of `mega-doub` its `rsync` goes on until the end of the copy. While it runs, the next `backup` stops before the collection and creates no revision: it exits with `3`.

It logs `rsync of a previous run is still running` with `target`, `source`, `lock`, `run_pid` (the killed `mega-doub`) and `rsync_pids`. Nothing is killed: wait for the end of `rsync`, or stop all processes of `rsync_pids` by hand and wait until they end. If an earlier step fails, as when `<state_dir>/hooks` cannot be read, `backup` ends with the record of that step instead.

- The check uses `flock` on files. Without it `backup` creates no revision and exits with `3`, and the record tells where it failed:
  - `lock failed`: `flock` does not work in `state_dir` itself, so the run lock is not taken and the check does not start;
  - `check of the previous rsync failed`: a lock in `<state_dir>/rsync-lock` cannot be checked, such as a lock file that does not open.
- `rsync_pids` comes from `ps` and may be empty. It lists the processes with the same `--partial-dir`, on a `local` target with `sudo` also `sudo` itself.
- The lock decides whether `backup` stops, not the list. On a `local` target only the first `rsync` process holds it: if that one dies while its children still work, `backup` does not notice them.
- Do not use `args` that read a list from stdin, such as `--exclude-from=-`: `rsync` closes stdin after the read and loses the lock.
- `rsync` started by a version without these locks is not noticed. Wait for its end before the first `backup` after the upgrade.
- Two instances with one `copy_dir` and different `state_dir` do not see each other.

A `backup` that passes this check also tries to remove the directories `files-*` and `xtrabackup-*` with copies of private keys that killed runs left in `state_dir`, with the record `key directory removed`. If the removal or the reading of `state_dir` fails, it logs the warning `remove key directory failed` with `path` and `error`: the directory stays until the next attempt, and `backup` goes on.

## PostgreSQL sources

The source types `pg_dump`, `pg_dumpall` and `pg_basebackup` copy a PostgreSQL cluster with the programs of PostgreSQL. The freezer provider `pg-backup` of [Freeze](#freeze) shares their connection fields.

- The client programs of PostgreSQL (`pg_dump`, `pg_dumpall`, `pg_basebackup` and `psql`) must be installed on the side that runs them: the target with `run_on: target`, the host of mega-doub with `run_on: local`.
- With `run_on: local` the major version of the client is not lower than that of the server.
- The server is PostgreSQL 15 or newer; an older one fails the source with `postgres server version <number> is not supported: 15 or newer is required`.

### Connection fields

A key that is absent or `null` gets its default; an empty string and `0` are kept as values.

- `bin_dir` – the absolute directory of the PostgreSQL programs; by default they are looked up in `PATH` of the side that runs them.
- `host` – a host name without spaces or the absolute path of a socket directory, `/var/run/postgresql` by default.
  - With `run_on: target`, `host` may be a list of hosts separated by commas with the rules of libpq, the same for `psql` and `pgx`; a socket directory with a comma in its name is not supported.
  - With `run_on: local`, `host` is one host or one socket directory: with a list the tunnel opens, its connection to the target fails with the record `tunnel connection failed`, and the source fails.
- `port` – from 1 to 65535, `5432` by default.
- `user` – the database user, not set by default.
- `password` – a secret reference, not set by default; an empty value means that mega-doub passes no password.
- `sslmode` – `disable`, `allow`, `prefer`, `require`, `verify-ca` or `verify-full`, not set by default.
- `run_on` – `target` or `local`, `target` by default, see [Programs and clients](#programs-and-clients).
- `run_as` – the operating system user that runs the programs through `sudo -n -u <user>`, not set by default and not allowed with `run_on: local`, see [run_as and sudoers](#run_as-and-sudoers).
- `client` – `psql` or `pgx`, `psql` by default.

`config show` prints the effective values of `host`, `port`, `run_on` and `client`. With `client: pgx` and `run_as` but without `password` the check warns: pgx cannot use the peer authentication that the programs get from `run_as`.

The environment of a program:

- A program with arguments always gets `PGHOST`, `PGPORT` and `PGAPPNAME=mega-doub`, and an empty `PGHOSTADDR`: `PGHOST`, `PGPORT` and `PGHOSTADDR` of the environment of the side that runs it have no effect.
- `PGUSER` and `PGSSLMODE` are passed only when `user` and `sslmode` are set, `PGDATABASE` only for a non-empty database name and `PGPASSWORD` only for a non-empty `password`.
- The `psql` session of `pg-backup`, a program in a pipe, gets a connection string with `host`, an empty `hostaddr`, `port`, `dbname` and `application_name=mega-doub`, and `user` and `sslmode` only when set.
  - It has no `passfile` and no variables of mega-doub: the password goes through stdin into `PGPASSWORD`, see [psql connection and password](#psql-connection-and-password).
- The variables above win over inherited variables of the same name. What else the program inherits depends on where it runs.
  - With `run_on: local` and with a `local` target without `run_as`, it inherits the whole environment of the mega-doub process.
  - With a `local` target and `run_as`, sudo gets the environment of the mega-doub process and applies its own rules; by default it resets the environment, so inherited `PG*` variables do not reach the program.
  - With an `ssh` target without `run_as`, it gets the environment of the login session that sshd opens for the user of the target, not that of the mega-doub process.
  - With an `ssh` target and `run_as`, sudo gets that login environment and applies its own rules in the same way.
- What mega-doub does not pass, libpq takes from the `PG*` variables, the files of the user and its defaults on the side where the program runs.
  - Without `user` and any other source libpq uses the name of the operating system user.
- With `run_as`, libpq reads the files of that user, such as `~/.pgpass` and `~/.pg_service.conf`; mega-doub does not clean the environment, and under sudo the sudoers rules decide what stays of it.
- `PGSERVICE` must not be set for mega-doub or where the programs run: libpq reads the service file before the environment, so its `host`, `port` or `dbname` override `PGHOST`, `PGPORT` and `PGDATABASE`.
  - The dump then goes to another cluster, or one database is written under the name of another.
  - The service file cannot replace the explicit parameters of the connection string of a pipe.

The programs run with `-w` and never ask for a password: the dump fails when the server requires one and libpq got none. The `password` of the source goes only through `PGPASSWORD`, and the passwordless methods, such as peer, work as usual.

The password never appears in the arguments, in the connection string or in the errors of the commands that mega-doub builds. mega-doub does not mask it in the output of the PostgreSQL programs themselves.

### Programs and clients

`run_on: target`, the default, runs the programs on the data side through the transport of the target. `run_on: local` runs them on the host of mega-doub, from `bin_dir` or from its `PATH`, and they reach the server through a tunnel via the target.

- The tunnel is the unix socket `.s.PGSQL.<port>` in a new directory `mega-doub-tunnel-*` of the temporary directory. The programs get that directory as `PGHOST`, the port of the source as `PGPORT` and an empty `PGHOSTADDR`.
- The tunnel closes when the source ends. A failed close is a warning `close tunnel: …` of the report after a successful run, otherwise it joins the error.
- The directory has the mode `0700` and the socket `0600`. The parent directory and all above it belong to root or to the current user and are not writable by the group or by others, unless the sticky bit is set.
  - `/tmp` and `/var/tmp` and the directories of the current user with the mode `0755` pass. The check does not read access control lists.
  - A directory that fails the check fails the source with an error that names the directory and the reason.
- The path of the socket is at most 103 bytes, the portable limit of unix sockets: a longer one fails with `tunnel socket path is too long`, so the temporary directory must be short.
- The tunnel copies data in both directions. On close it removes its directory and waits at most one second for its connections; one that the transport cannot interrupt ends when its peer answers or the transport closes.

The programs connect to a unix socket, where libpq does not use TLS, so with `run_on: local` the `sslmode` does not apply to them. The leg from the target to the server with a TCP `host` is not encrypted and the certificate of the server is not verified.

TLS is mandatory only with `sslmode` `require`, `verify-ca` or `verify-full`: with `prefer` and a server without TLS the connection is unencrypted with any client. For the programs it needs `run_on: target`.

Over TCP libpq (`gssencmode=prefer` by default) may choose GSSAPI encryption instead of TLS when a Kerberos ticket exists and the server has GSS. The connection is then encrypted without TLS, and the check of the certificate by `verify-ca` or `verify-full` does not happen.

Mandatory TLS with the check of the certificate needs `PGGSSENCMODE=disable` in the environment of every libpq program of a source: `psql`, `pg_dump`, `pg_dumpall` and `pg_basebackup`. mega-doub does not set it.

The client `pgx` has no GSSAPI encryption of its own: pgx v5 only authenticates with a registered GSS provider, and mega-doub registers none. The programs of a source with `client: pgx` are libpq all the same, so they need the variable too.

- Only `run_on: target` needs it: with `run_on: local` the programs reach the server through a unix socket, where there is no GSSAPI encryption.
- A `local` target without `run_as`: set it in the environment of the mega-doub process.
- An `ssh` target without `run_as`: the commands run in an exec session of sshd, so set it in `sshd_config` of the target with `SetEnv PGGSSENCMODE=disable` (OpenSSH 7.8 and newer).
  - Or in `/etc/environment`, when `UsePAM yes` is set and the PAM stack of sshd has `pam_env`.
  - Both reach the sessions of every user of the target; `SetEnv` in a block `Match User <login>` of `sshd_config` limits it to the backup user.
- With `run_as` the variable must first reach sudo by the way above, and sudo, which resets the environment, must keep it for the rule of these calls: `Defaults!MEGA_DOUB_SOURCE env_keep += "PGGSSENCMODE"`.
  - `MEGA_DOUB_SOURCE` is the `Cmnd_Alias` of [run_as and sudoers](#run_as-and-sudoers); for the `psql` session of `pg-backup` it is `Defaults!MEGA_DOUB_PSQL`, see [Sudoers rules of psql](#sudoers-rules-of-psql).

The client `psql`, the default, reads the version of the server and lists the databases with `psql` at the place of `run_on`. The client `pgx` does it in the mega-doub process and connects through the transport of the target for any `run_on`, so a host name is resolved on the side of the target.

- With `pgx` the `host` and the `port` always come from the fields or their defaults, not from `PGHOST` and `PGPORT` of the process.
- The unset `user`, `sslmode`, the password and the other libpq parameters come from the `PG*` variables and the pgpass file of the mega-doub process.
- `pgx` applies `sslmode`: in a source it serves only the queries of the version and of the list of databases, in `pg-backup` the whole session.
- `pgx` needs the client encoding UTF8: a database `postgres` in `SQL_ASCII` or `LATIN1` fails with `simple protocol queries must be run with client_encoding=UTF8`. Use `client: psql` for such a server.
- With `psql` and an unset `password` the environment and the password files of the side that runs `psql` are used, with `pgx` those of the host of mega-doub.

With `run_on: local` and `client: psql`, `psql` is needed on the host of mega-doub too; `pgx` needs no program.

### run_as and sudoers

With `run_as: <user>` a call without variables is started by `sudo -n -u <user> -- <program> <arguments>`. Only the `psql` session of `pg-backup` is such a call, see [Sudoers rules of psql](#sudoers-rules-of-psql).

Every call of `pg_dump`, `pg_dumpall`, `pg_basebackup` and of the `psql` of a source carries variables, such as `PGHOST` and `PGPORT`. For them sudo starts `env -u SHELLOPTS -u BASHOPTS sh -c '<wrapper script>' -- <program> <arguments>` as `<user>`.

- `env` drops the shell options that the session of `<user>` may carry, for example from `~/.pam_environment`: with `noexec` in `SHELLOPTS` the shell would run nothing and exit with `0`.
  - The program does not get these two variables.
- The variables go through stdin, so they never get into the command line of any process.
  - The wrapper checks the stream with the built-in commands of the shell only; the only external commands are `env`, started by sudo, and `cat`.
- The stream is a random mark, a colon, `export` lines with checks and the same mark. The wrapper reads all of it first and runs nothing unless the stream ends with the mark, so a cut stream starts no program.
- After the exports the wrapper checks with `case` that every variable holds exactly its value; on a failed `export` or check it fails with a non-zero code, `125` for a check, without starting the program.
- The output of the `export` lines and of the checks is discarded, so no value reaches the stdout or the stderr of the call.
- A name that the shell computes or refuses, such as `PIPESTATUS`, `UID`, `LINENO` or `RANDOM` in Bash, does not start the program. With a shell that treats it as an ordinary variable, such as `dash`, the value is delivered.
- A call with the name `_`, `SHLVL`, `BASH_ALIASES` or `BASH_CMDS` is refused before the start with an error that names the rule and the number of the entry, but not the value.
- The program gets the environment of the session plus the variables of the call, without `SHELLOPTS` and `BASHOPTS`. The wrapper needs `env` and `cat` on the target.
- The sudoers rule of the backup user must allow the command `env -u SHELLOPTS -u BASHOPTS sh -c '<wrapper script>' --` with any arguments for `(<user>)`, without a password, see the rule below.
  - A rule for the program alone does not match.
  - The script is one line with quotes and `$`, so it must be escaped in `/etc/sudoers` and checked with `sudo -l`.
- The wrapper executes the lines that it reads from stdin, so the rule effectively lets the backup user run any command as `<user>`, as the wrapper of `sudo` without `-u` does as root.
  - Choose `<user>` with the minimal rights.
- A call without variables, the `psql` session of `pg-backup`, is started by sudo directly, and the rule for the program is enough.

The rule is a `Cmnd_Alias`, because a `Defaults!` entry takes no command line arguments. The final `*` matches the program and its arguments; `<wrapper script>` is written as one argument with the escapes of [sudoers](#sudoers-rules-of-psql) for an argument:

<!-- markdownlint-disable MD013 -->

```text
Cmnd_Alias MEGA_DOUB_SOURCE = /usr/bin/env -u SHELLOPTS -u BASHOPTS sh -c <wrapper script> -- *
<login> ALL=(<user>) NOPASSWD: MEGA_DOUB_SOURCE
Defaults!MEGA_DOUB_SOURCE env_keep += "PGGSSENCMODE"
```

<!-- markdownlint-enable MD013 -->

- `/usr/bin/env` is the path of `env` that sudo finds in its `secure_path`; `sh` stays without a path, as sudo passes it.
- The `Defaults!` line is needed only for the variable `PGGSSENCMODE`, see [Programs and clients](#programs-and-clients).

### Items of a dump

`pg_dump` writes one file or directory per database. `pg_dumpall` and `pg_basebackup` write one artifact and have no item filter.

- An item name becomes a file name reversibly: bytes outside `[A-Za-z0-9._-]` and a leading `.` or `_` are written as `%XX` with uppercase hex digits.
- A name that ends with `.` or with `.part` in any case gets its last dot written as `%2E`, so it never looks like a temporary `*.part` file.
- File names never start with `_` or `.`, so such names stay free for service files.
- An empty item name is an error of the item; a name too long for the file system fails when the artifact is created, so it is an error of the item too.
- Item names are compared with case, only the ending `.part` without it. On a file system that ignores case, items that differ only by case land in one file and overwrite each other.
- On such a file system the cleanup may also remove a fresh artifact if the file system kept the older spelling of the name.
- If two selected items get the same file name from the forms, the source fails before any work and nothing is cleaned up.

Selecting the databases:

- `databases_include` and `databases_exclude` hold regular expressions (RE2) that match the whole name of the database, as `^(?:…)$`.
  - An invalid expression is a configuration problem at `<key>[<index>]` that does not repeat it.
- The order is fixed: the system databases `template0` and `template1`, then `databases_include`, then `databases_exclude`. An empty `databases_include` selects everything.
- The filter only returns the skipped items. The runner logs `source item skipped` for each with the reason `system item`, `not matched by <include key>` or `matched by <exclude key>`, see [Collection](#collection).
- An empty selection is an error of the source, `no items selected`, also when the filter skips all; the error of a cancel comes instead when the loop is canceled. Nothing is cleaned up.
- `parallel` is the number of the databases dumped at the same time, `1` by default; a value below `1` is an error. With `1` the databases go strictly in the order of the list, otherwise their order is not guaranteed.
- New databases do not start after the cancel is noticed, and the started ones get the same context.

Writing and cleaning:

- An artifact is written atomically: the data goes to `<path>.part` with the mode `0600`, a directory with `0700`, and is published by a rename after `fsync`.
  - A leftover `<path>.part` of an earlier failed run is removed first.
- When a directory is replaced, the previous one is first renamed to `.<name>.old`; the next run moves it back or removes it, so the previous artifact is never lost.
- The check of the data comes before the publication: the head and the tail of the data, up to 4 KiB each, and the checks of the format. A failed check keeps the previous artifact and names the check in the error.
- A database that fails before the publication keeps its previous artifact.
  - One that fails after it, such as on a failed directory sync after the rename, already has the new artifact and still counts as failed.
- A failed database does not stop the others. The error of the source is `N items failed: a, b, c` with the first three of them.
- After a run that is not canceled the source removes the artifacts of its formats that no database keeps: those of the previous format of a dumped database and those of databases that left the selection.
  - The artifact of a failed database, names that start with `_` or `.`, `*.part` and entries of no format of the source stay.
  - A link is removed itself, without its target; a link to a regular file counts as a file artifact, to a directory as a directory artifact, a broken one as both, any other link stays.
  - The cancel is checked before each entry, but a removal that has begun, also of a whole tree, goes to the end. A cancel during the cleanup is an error of the run.
  - A failed removal is a warning of the report and the cleanup goes on; a directory that cannot be listed gives a warning and no cleanup.

The check of `args` of a source type reads the options like getopt: an empty element, `--`, an element `--=…`, an operand and an option without its value are problems.

- A forbidden letter inside a group of short options is one problem per element.
- A long option is taken by its exact name first: a forbidden name is a problem, and a name that takes a value takes it after `=` or as the next element.
- A name that is not exactly in the tables and is a proper prefix of one of them is the problem `abbreviation of a long option`. Other long options are not checked.

### pg_dump

The source `pg_dump` dumps every selected database on the data side with `run_on: target` or on the host of mega-doub with `run_on: local` into one file per database.

- `databases_include` and `databases_exclude` select the databases, see [Items of a dump](#items-of-a-dump).
- `format` is `plain`, `custom` or `tar`, `custom` by default. The files are `<database>.sql`, `<database>.dump` and `<database>.tar`, with the name encoded as above.
- `unpack` is `false` by default and works only with `format: tar`: the dump goes to the directory `<name>.dir/`, an archive of the format `directory` that `pg_restore -j` reads, and the report counts its files.
  - The check of it is the regular file `toc.dat`. When `unpack` changes, the artifact of the other kind is removed after a successful dump of the database.
- `globals` is `true` by default: before the databases `pg_dumpall --globals-only -w` writes `_globals.sql` with the mode `0600` into the directory of the source. `args` is not passed to it.
  - The file holds the roles with the hashes of their passwords and the tablespaces. It reads `pg_authid`, so it needs a superuser.
  - Without one `_globals` fails on every run: set `globals: false` and dump the roles separately.
  - `pg_dumpall` connects to the database `postgres` and, if it does not exist, to `template1`: the role needs access to it in `pg_hba.conf`.
  - The error of `_globals` does not stop the databases, but the source ends with an error. The file is checked for the line `-- PostgreSQL database cluster dump complete` near its end.
  - With `globals: false` a previous `_globals.sql` and its `.part` are removed once a run that is not canceled reaches the databases; if the source fails earlier, they stay until the next such run.
  - A file that cannot be removed stays, and after a run without an error a warning is in the report.
- With `run_on: local`, `pg_dump --version` must not be older than the major version of the server, otherwise the source fails without any dump; the version of `pg_dumpall` is not checked separately.
- `args` are more options of `pg_dump`, none by default; a database name operand is not allowed.
  - Forbidden are the options that mega-doub sets: `-f/--file`, `-F/--format`, `-j/--jobs`, `-Z/--compress`, `-w/--no-password` and `-W/--password`.
  - Forbidden are the connection options `-d/--dbname`, `-h/--host`, `-p/--port` and `-U/--username`, and `-?/--help` and `-V/--version`.

The command line is `pg_dump --format=<format> [--compress=0] -w <args>`, the name of the database goes only into `PGDATABASE`. `custom` gets `--compress=0`: mega-doub compresses nothing itself, and a compressed dump breaks the deduplication of duplicacy, so the options of compression in `args` are forbidden.

Plausibility checks before a file is published:

- `plain`: the last 4 KiB of the file contain the line `-- PostgreSQL database dump complete`, not necessarily as the last one: `pg_dump` 17.6 and newer write `\unrestrict` lines after it.
- `custom`: the file starts with `PGDMP`.
- `tar`, named `tar` in the error `check tar failed`: the first 512-byte header has the magic `ustar\0` and the version `00`, a valid checksum, the name `toc.dat` and the type `'0'`, a regular file.

In a `plain` dump `pg_dump` writes a random key into the `\restrict` and `\unrestrict` lines: it protects a restore from `psql` commands that an untrusted database could plant in the dump.

- `--restrict-key` in `args` sets a fixed key, only with `plain` and of letters and digits. A fixed key is known in advance, so that protection is lost: use it only when that is understood.
- The key and the marker must fit into the 4 KiB window of the check, so keep the key well below 4000 characters, otherwise a valid dump is rejected.

### pg_dumpall

The source `pg_dumpall` dumps the whole cluster into the single uncompressed file `cluster.sql` with the mode `0600`. It takes the connection fields and `args`.

- `args` must not contain the options that mega-doub sets, nor an abbreviation of a forbidden long option, such as `--glob`, nor of a long option that takes a value, such as `--exclude-datab`.
  - Other options are passed as they are.
  - Set by mega-doub: `-f`/`--file`, `-w`/`--no-password`, `-W`/`--password`. Connection: `-d`/`--dbname`, `-l`/`--database`, `-h`/`--host`, `-p`/`--port`, `-U`/`--username`. Help and version: `-?`/`--help`, `-V`/`--version`.
  - Narrowing the dump to global objects: `-g`/`--globals-only`, `-r`/`--roles-only` and `-t`/`--tablespaces-only`.
- The dump holds the hashes of the passwords of the roles; `--no-role-passwords` removes them.
- `args` can narrow the dump, such as `-s`, `-a` or `--exclude-database`; the check of the marker `-- PostgreSQL database cluster dump complete` does not see it.
- With `pg_dumpall` 15.14, 16.10, 17.6, 18 and newer the `\restrict` key is random without `--restrict-key`, so two dumps of one cluster differ; the older ones write no `\restrict` line. `--restrict-key` is allowed.
- The role needs access to the database `postgres` for the check of the server version, `pg_dump` must be next to `pg_dumpall`, and the program does not read `PGDATABASE`.
- With `run_on: local` the version of `pg_dumpall` is checked, and a client older than the server fails before any dump.
- On a failure before the publication the previous `cluster.sql` stays; after the rename, such as a failed directory sync, the new one is in place and the run ends with an error.

### pg_basebackup

The source `pg_basebackup` takes a physical copy of the cluster. The place of the program is chosen by `run_on`.

- With `run_on: target` mega-doub runs `pg_basebackup -D - -F t -X <wal_method> -c <checkpoint> -w <args>` on the data side through the transport of the target.
- With `run_on: local` it runs `pg_basebackup -D <dst>/basebackup.part -F t -X <wal_method> -c <checkpoint> -w <args>` on its host and connects it through the tunnel.
  - The program must be in `PATH` or in `bin_dir` there. `run_as` is not supported with `run_on: local`.
  - A client older than the server fails before the copy with `pg_basebackup version <client> is older than postgres server version <server>`.
- The password of the replication role goes into `password` and reaches the program through `PGPASSWORD`.
- `wal_method` is `stream`, the default with `run_on: local`, `fetch`, the default with `run_on: target`, or `none`. `stream` with `run_on: target` is a configuration error.
  - `none` makes a copy without WAL: it restores only when the WAL written during the copy comes from a separate archive, made by `archive_command` or `pg_receivewal`.
  - `fetch` needs enough `wal_keep_size`, or a replication slot created separately that holds the WAL.
  - `-S`/`--slot` in `args` is not forbidden, but `pg_basebackup` itself rejects it with `fetch` and `none`: `replication slots can only be used with WAL streaming`. It works only with `stream`.
- `checkpoint` is `fast`, the default, or `spread`.
- `args` are more options of `pg_basebackup`, none by default. Forbidden are:
  - the options that mega-doub sets: `-D`/`--pgdata`, `-F`/`--format`, `-X`/`--wal-method`, `-c`/`--checkpoint`, `-w`/`--no-password` and `-W`/`--password`;
  - `-T`/`--tablespace-mapping`, compression (`-z`/`--gzip` and `-Z`/`--compress`), the connection options `-d`/`--dbname`, `-h`/`--host`, `-p`/`--port` and `-U`/`--username`, `-?`/`--help` and `-V`/`--version`;
  - `--no-manifest`, since `backup_manifest` is checked, and `-R`/`--write-recovery-conf`, since it makes the restored server a standby.
- `-i`/`--incremental` is allowed: a restore then needs `pg_combinebackup` and all the earlier copies of the chain.
- `unpack` is `false` by default; it writes the unpacked data directory `base`.
  - With extra tablespaces and `run_on: local` the run fails with `unpack is not supported with tablespaces: <oid>, …` and keeps the previous copy.
- With `run_on: target` the copy goes to `-D -`: a cluster with extra tablespaces is not copied at all, with any `unpack`. `pg_basebackup` fails with `can only write single tablespace to stdout, database has <N>`.
  - Such a cluster needs `run_on: local` with `unpack: false`, which keeps each tablespace as `<oid>.tar`.

The layout of the copy:

- `run_on: local`, `unpack: false`: the directory `basebackup` with `base.tar`, `backup_manifest` and, with `stream`, `pg_wal.tar` as regular files.
- `run_on: local`, `unpack: true`: the directory `basebackup` with only the directory `base`; `pg_wal.tar` is merged into `base/pg_wal`, `backup_manifest` lies in `base/backup_manifest` and the archives are removed.
  - The host of mega-doub needs free space for about two copies, since `base.tar` stays next to `base` until the unpacking ends.
- `run_on: target`: no directory `basebackup`, the copy is the file `<dst>/base.tar` with `backup_manifest` inside it or, with `unpack: true`, the directory `<dst>/base`.
- Extra tablespaces with `run_on: local`: each is a file `<oid>.tar` next to `base.tar`.

The previous copy is replaced as a whole only after the program and the checks succeed, switching `unpack` included; a failure before that leaves it as it is. After the copy took its place (`ErrPublished`) a failure fails the run, but the copy is the new one.

After a successful run the artifacts of the other form go away with their `.part` and `.old` leftovers: `base.tar` and `base` after `run_on: local`, `basebackup` after `run_on: target`.

- Each removed artifact is logged as `source item removed`, a failed removal is a warning of the report. After a failed run, and after `ErrPublished`, the artifacts of the other form stay.

Checks of the copy before it replaces the previous one:

- `run_on: target` without `unpack`: the stream is read to its end and must end with the end-of-archive blocks, and `base.tar` holds `backup_label` and `backup_manifest` as regular files.
  - Unless `wal_method` is `none`, `base.tar` holds a WAL segment in `pg_wal`.
- `run_on: local` without `unpack`: `base.tar` and `backup_manifest`, with `stream` also `pg_wal.tar`, are regular files in the directory `basebackup`; the content of the archives is not read.
- With `unpack`: `base/backup_label` and `base/backup_manifest` are regular files, and unless `wal_method` is `none` the directory `base/pg_wal` holds a WAL segment.

A non-zero exit code of `pg_basebackup` fails the run with its exit status.

The role needs `REPLICATION`, `CONNECT` on the database `postgres` and a line of `pg_hba.conf` for the database `postgres` besides the line `replication`, since the client reads the version first.

- With `stream` the server must allow two replication connections, since `pg_basebackup` opens a second one for the WAL: `max_wal_senders` needs at least two free walsenders.
- Without `-S`/`--slot` in `args` the program also creates a temporary replication slot, which needs a free one in `max_replication_slots`. `--no-slot` skips it, but the server may then remove WAL that the copy needs.

### Records of the PostgreSQL sources

- `level=INFO msg="postgres server"` with `version`, once per source.
- `level=INFO msg="postgres output"` for every non-empty stderr line of a program and `level=DEBUG` for a stdout line, with `program`, `stream`, `line` and, for `pg_dump`, `item`, the database; `pg_dumpall` has no `item`.
- `level=INFO msg="source item completed"` with `item`, `bytes` and `duration_ms`.
- `level=ERROR msg="source item failed"` with `item` and `error`. It is not written for an item whose error comes from the cancel of the loop; an item with this record is always counted in `N items failed`.
- `level=INFO msg="source item removed"` with `item` and the absolute `path` of an artifact that the cleanup removed.
- `level=WARN msg="tunnel connection failed"` with `network`, `address` and `error` when dialing the target fails: the accepted connection is closed and accepting continues. It is not written after the close.
- `level=WARN msg="tunnel accept failed"` with `error` when accepting fails other than by the close; it is retried after a pause from 5 ms doubling up to 1 s, and only the first failure of a series is logged.

## rclone source

The source type `rclone` copies the `path` of a remote storage of rclone into `<copy_dir>/<target>/<source>`. rclone runs inside the mega-doub process: its remote exists only in the configuration, `rclone.conf` is not read, and the `RCLONE_*` variables do not change the work of the sources, see [rclone in the process](#rclone-in-the-process). The commented [example](golang/testdata/example.yaml) has a source `reports`.

### rclone fields

The fields are `remote` (required), `path`, `filter_syntax`, `filters`, `delete_removed` and `flags`.

- `remote.type` is the rclone backend, such as `s3` or `sftp`; `remote.options` holds its options as strings and `remote.secrets` holds secret references.
- `path` is the path inside the remote and defaults to its root; it must not contain NUL or a line break (`\n`, `\r`).
- `filter_syntax` is `rclone` (default) or `regexp`, and `filters` is the ordered list of rules, `[]` by default, see [rclone filters](#rclone-filters).
- `delete_removed` defaults to `true`: the copy loses what the remote no longer has or the filters exclude. `flags` defaults to `{}`.
- A missing key and `null` mean the default.
- `config show` prints the five effective values `path`, `filter_syntax`, `filters`, `delete_removed` and `flags`, prints `remote` as written and the secrets as references.

### rclone remote options

An unknown backend or option is a problem. Options that need a secret are checked by their names and values.

- An option that rclone marks as a password or as sensitive goes only into `remote.secrets`; any other option may be there too, and a `plain:` reference is allowed.
  - For example, `host` and `user` of `sftp` or `access_key_id` of `s3` may go into `remote.secrets`.
- The same name in `options` and in `secrets` is a problem unless the reference in `secrets` is empty; `null` and `''` in `secrets` set nothing.
- The option `headers` of any backend and the options `s3.ibm_api_key`, `oracleobjectstorage.sse_customer_key`, `linkbox.web_token`, `shade.token`, `mega.2fa` and `protondrive.2fa` go only into `secrets`.
- `http.url`, `webdav.url` and `http_proxy` of `ftp` and `sftp` go into `secrets` when the value has a colon before the last `@` after the optional scheme, as in `user:pass@host`; `/`, `?` and `#` do not end the check.
- The value of `socks_proxy` of `ftp` and `sftp` goes into `secrets` when it has a colon before the first `@`, as rclone reads it.
- An address without such a colon stays in `options`. A value that only looks like a password, such as `@` in a path after `host:port`, has to go into `secrets` as well.
- `netstorage` requires a non-empty `secret` in `remote.secrets`, as rclone ends the process without it.

These backends and options are forbidden:

- The wrapper backends `alias`, `archive`, `cache`, `chunker`, `combine`, `compress`, `crypt`, `hasher` and `union` are not supported as a source.
- The options that read the terminal, run a program, log requests of the SDK, turn symbolic links into `.rclonelink` files, take credentials from the environment or skip the check of certificates:
  - `azureblob.env_auth`, `azureblob.use_az`, `azurefiles.env_auth`, `azurefiles.use_az`, `ftp.ask_password`, `mega.debug`, `s3.sdk_log_mode` and `local.links`;
  - `sftp.ask_password`, `sftp.ssh`, `webdav.bearer_token_command` and `no_check_certificate` of any backend.

### rclone flags

`flags` takes the names of the global rclone options of the blocks `main` and `filter`. A value is checked by the option type of rclone, and an unknown name or an invalid value is a problem.

- An empty value of any key means it is not set: it is not checked and it is not passed to rclone.
- Filter options such as `min_size` and `max_age` work through the filter of the source.
- `track_renames` is allowed, its strategy `track_renames_strategy` is not.
- Global options whose names start with `rc_` or `metadata_` are forbidden.

These global options are forbidden in `flags`, as mega-doub manages them or they change the destination or the output, reveal secrets, run a program or read the terminal; some of the names are not options of `main` and `filter`:

- Files and operation of mega-doub:
  - `config`, `cache_dir`, `temp_dir`, `partial_suffix`, `inplace`, `dry_run`, `interactive`, `delete_excluded`;
  - `delete_mode`, `backup_dir`, `suffix`, `compare_dest`, `copy_dest`, `links` and `ignore_errors`.
- Log, statistics and progress:
  - `log_level`, `stats_log_level`, `use_json_log`, `stats_unit`, `stats_file_name_length`, `stats_one_line`;
  - `stats_one_line_date`, `stats_one_line_date_format`, `progress`, `progress_terminal_title` and `max_stats_groups`.
- Secrets, terminal and remote control: `password_command`, `ask_password`, `dump`, `rc`, `client_pass`, `http_proxy`, `no_check_certificate` and `allow_https_downgrade`.
- Rules of the filter, which come from `filters`: `filter_rule`, `filter`, `filter_from`, `include`, `include_from`, `exclude`, `exclude_from`, `files_from`, `files_from_raw` and `files_from0`.
- Retries of the whole operation, which `global.retry` sets: `retries` and `retries_sleep`.
- External programs: `metadata_mapper` and `name_transform`.

### rclone warnings and limits

- A source in an `ssh` target gets a warning about the transport, a source in a `local` target with `sudo` a warning about `sudo`: rclone runs inside the process.
- `bwlimit`, `tpslimit` and `tpslimit_burst` are limits of the whole process: the smaller positive value of all sources wins, and the `bwlimit` schedules are merged by time of day. `off` and `0` do not take part.
- When sources set different values, `config validate` warns at the position of each flag.
- Schedules are compared by their action over a week, so equal schedules written differently do not warn. Sizes are compared by their exact byte values.

### rclone filters

`filters` is a list of rules, and `filter_syntax` is the syntax of their patterns: `rclone` (the default) or `regexp`. A rule is `+ <pattern>` to take, `- <pattern>` to skip or `!` to drop all the rules before it. Exactly one space follows the sign, and the pattern is not empty.

The rules are checked in their order against the path of each file relative to `path`, and the first rule that matches decides. A file that no rule matches is taken, unless rclone skips its directory with the syntax `rclone`. No rules take everything. A wrong rule is a problem with the index of the rule, counted from 0.

#### Syntax rclone

The pattern is a filter glob of rclone as it is, `{{regexp}}` included. A pattern that starts with `/` is anchored at the root of `path`, otherwise it matches the end of the path. rclone also skips a whole directory that its rules exclude, with every file in it, even a file no rule matches. See the filtering docs of rclone.

```yaml
filter_syntax: rclone
filters:
  - "+ /releases/**"
  - "- *.tmp"
  - '- {{\d+}}'
```

#### Syntax regexp

The pattern is a regular expression of Go searched anywhere in the path: `^releases/` matches the paths that start with `releases/`, `\.tmp$` the paths that end with `.tmp`, `/cache/` a directory `cache` at any depth but the top. A wrong expression is a problem that quotes the error of Go.

The separator is `/`, the path has no leading `/`, and `.` does not match a newline without `(?s)`. The rules never exclude a directory, so rclone walks the whole tree of `path`.

```yaml
filter_syntax: regexp
filters:
  - '+ \.tmp$'
  - "- ^releases/"
  - "- /cache/"
```

Here `releases/notes.tmp` is taken by the first rule, `releases/v1/app.tar` and `x/cache/a.bin` are skipped.

### rclone secrets

- The secret options of the backend are set in `remote.secrets`. Their values go to rclone inside the process and never to argv or the environment.
- The only secret value that reaches the disk is `remote.secrets.token`, saved to the token file when it has changed during a run, see below.
  - This holds for OAuth tokens and for other backends with a `token` option, such as filefabric and shade.
- `remote.secrets` holds plain values, not the obscured ones of `rclone.conf`: use the password in clear text, not the `pass` line, as the package obscures it itself and an obscured value would be obscured twice.
- Options that the backend reveals reach rclone obscured, and options that it sends as they are stay as they are: `fichier.file_password` and `fichier.folder_password` go as they are, `internxt.mnemonic` goes obscured.
- Log and error texts hide only the forms that the package lists. A value that rclone prints in another form is not hidden.
  - The forms are the value of every secret, its obscured form, its Go-quoted form (`%q`), the secret token and the saved one.
- The masks cover the tokens known at the start of the run; a token that rclone refreshes during the run is not in the masks.
- Lists get more forms: the CSV form of the whole list as rclone prints it, every item and its CSV form, the values of the `headers` pairs.
  - This holds for lists separated by commas and by spaces, such as `hdfs.namenode` and `sftp.set_env`.
- The password of an address like `https://user:pass@host/` is hidden in three forms: as written, decoded and as `url.URL` prints it. For `https://user:ab%2fcd@host/` these are `ab%2fcd`, `ab/cd` and `ab%2Fcd`.
- The password of a value like `user:pass@host` is hidden too.

#### rclone token file

- At the start rclone gets the token from the token file if its fingerprint matches the secret `remote.secrets.token`, otherwise the value of the secret. For an OAuth backend it is the JSON of `rclone authorize <backend>`.
  - The reference is of any kind: `plain:`, `env:`, `file:` or `vault:`, see [Secrets](#secrets).
- rclone refreshes an expired token in memory when it makes a request, and some backends also do it in the background.
- Refreshes that finish before the backend is stopped are saved. A refresh that the backend still runs at the stop, such as internxt does, may be lost.
- A `token` value that has changed during a run is saved to `<state_dir>/rclone/<target>/<source>.token.json` with the mode `0600`, together with the SHA-256 of the value that the reference of the secret resolves to.
- The package creates missing directories on the way with the mode `0700`; existing directories keep their mode.
- The state directory must be writable only by the user of the product: a process that can write there can replace the path between the check and the delete or the write of the file, and the package cannot prevent it.
- While the value of the secret stays the same, the next runs take the token from the file at their start. A new value of the secret makes the file unused, and rclone gets the token of the secret at the start.
- Every save checks the path first. A link and any other path that is not a regular file are never removed or replaced: the package gives a warning once, and the next run starts with the token of the secret.
- A path that cannot be checked gives a warning once, the same for the start and for a path that changes during the run. The path is not touched; at the start rclone gets the token of the secret.
- A path that becomes a link or other file during the run does not change the token of this run: rclone keeps the token it has, the one chosen at the start or refreshed since. Only the save and the next run see the new path.
- The package compares the token with the one that the next run takes: the last one that the package wrote, before the first write the token of the matching file taken at the start, else the one of the secret.
  - The file that holds the first two is the file of this run.
- A token that has not changed is not saved. If the file of this run is gone, the package writes it again, both for a file it wrote and for a matching file taken at the start.
- A token that has changed to a non-empty value is saved. A missing file is created, and an unreadable, broken or other regular file is replaced.
- A token that has changed, an empty one included, is the error `rclone token file is not a regular file` or `rclone token file cannot be checked` if the path is not a regular file or cannot be checked. Nothing is changed.
- If the token has not changed and the next run takes it from the file of this run, the same two errors apply to such a path. The next run does not read it and takes the token of the secret, so the token would be lost.
- If the token has not changed and the next run takes the token of the secret, a path that is not a regular file is no error, only the warning.
- A token that has changed to an empty value, as filefabric does, removes the file of this run: the one taken at the start or written by the package, if it still holds that token and the fingerprint of the secret.
  - The file must still be a regular file. Without such a file nothing is removed; another, broken, unreadable or other-token file stays. After the removal the next run takes the token of the secret.
- An empty token removes nothing else, not even with an empty secret: another or broken file stays. If a removal fails, the state does not change and the next save tries again.
- A regular file with a broken content (invalid or larger than the limit) gives a warning, and a regular file of another value of the secret gives none; in both cases rclone gets the token of the secret at the start.
  - If the token has not changed during the run and is not empty, the package removes such a file after the run, unless the path holds another file by then.
- A regular file that cannot be read gives a warning, and rclone gets the token of the secret at the start. If the token has not changed, the package does not remove the file.
- A token that has changed to a non-empty value replaces a broken, foreign or unreadable regular file.

### rclone path

- A `path` that points at a file is the error `path is not a directory`.
- For the backend `http` end the address of a directory with `/`: without it rclone sends `HEAD`, and an unreachable server gives `path is not a directory` too.
- A `path` that does not exist is the error `path not found` where the backend reports a missing directory, for example `local`, `sftp` or a missing bucket.
- Storages with prefixes, such as s3, do not tell a missing prefix from an empty one: see [rclone run](#rclone-run).

### rclone run

- Only regular files are copied, with their sizes and the tree. Empty directories are not copied.
- A file named `*.part` in the copy that rclone left from an unfinished transfer is neither counted nor reported.
- Storage objects named `*.part` are copied but are not in the counts of files and bytes or in the revision; `backup` removes them before the revision, so every run of `backup` downloads them again.
- Objects whose keys differ only in Unicode normalization (NFC and NFD) are copied as one: rclone compares the normalized names.
- `flags` are split into the main ones and the filter ones. The rules of `filters` and `filter_syntax` select what is copied.
- With `delete_removed: true` the run synchronizes the copy with the storage: files that vanished from it or are now excluded by the filters are deleted.
- With `delete_removed: false` the run only copies and deletes nothing.
- Old `*.part` files in the copy are deleted only with `delete_removed: true`; with `false` they stay until the cleanup of the command `backup`.
- With `delete_removed: true` an empty source while the copy holds files is the error `path is empty, the copy is kept`; it guards only an empty root, such as a typo in the name of a missing prefix.
- With `delete_removed: true`, a typo in `path` that points to another existing non-empty directory synchronizes the copy with it and deletes the extra files; so does a directory with only empty subdirectories.
- With `delete_removed: false` an empty source is a success.
- "Empty" means the root of the storage has no object and no directory before the filters. A root with only empty directories is not empty: the run synchronizes it and deletes the files of the copy.
- If the copy has no files (it is empty, holds only empty directories or only `*.part`), an empty source is a success.
- With `delete_removed: true`, filters that exclude every object of a non-empty storage delete the files of the copy without an error.
- If the filters exclude everything and the root holds excluded broken entries, such as broken links with `copy_links`, their listing errors fail the run and the copy is kept.
- With `delete_removed: true`, a file that appears between the listings of the root is kept if the repeated listing with the filters returns it and it passes the filters.
- A file excluded by the filters is not copied, and a storage that answers inconsistently may give an empty list again and the deletion.
- With `fast_list`, an `exclude_if_present` marker in the root excludes the whole tree: the error `directory not found`, the copy is kept, no synchronization with deletion.
- To remove a source, remove it from the configuration: an emptied storage is no safe way, as empty directories or filters that exclude everything still delete the files of the copy.
- With `delete_removed: true` and files in the copy, a missing prefix of a storage with prefixes is `path is empty, the copy is kept`, otherwise a success that copies nothing.
- A `local` source whose `path` holds the copy or lies in it is the error `path overlaps the copy` before any copying: nothing is changed or retried.
  - The check follows the file system: links count, also above a missing part of the copy path, and on a case-insensitive file system so does a path in another letter case.
- The run retries by `global.retry`. A failed attempt is logged as `rclone attempt failed` with `attempt` and `error` (no secrets): `warn` before the next attempt, `error` after the last.
- A cancelled run is not retried.
- A successful run logs `rclone completed` at `info`: `transferred_files`, `transferred_bytes`, `checks`, `deletes` (summed over the attempts), `errors` (of the last attempt) and `duration_ms`.
- A refreshed and saved token of the remote is logged as `rclone token saved` at `info`. A failed save or close of the remote is only a warning in the report.
- The result is one tree artifact: the directory of the source.

### rclone interruptions

- Synchronization deletes files only in the copy and only after a transfer without errors (the default delete mode); the run does not allow `delete_before` and `delete_during`.
- An interrupted attempt (cancellation, the end of the hooks window, an error, a panic) leaves the copy in an intermediate state of the synchronization.
- Flags that change the copy during the transfer change this state too: `track_renames` moves the files of the copy while the transfer runs.
- A later attempt of the same run synchronizes the copy with the current source; what an earlier finished synchronization deleted does not come back.
- rclone usually removes its own `<file>.<8 hex>.part` itself; it stays after a crash of the process or a failed removal.
  - The cleanup of `*.part` of `backup` removes it at the next collection that reaches the cleanup; an interrupted collection does not.
- The end of the hooks window cancels the context of the run and acts like a cancellation.
- A cancellation is the context error `rclone <target>/<source>: <error>` without retries; during the reading of secrets, before the rclone session, it is the error `resolve secret <name>: <error>` instead.
- The cancelled attempt has no record `rclone attempt failed` and the run has no record `rclone completed`; the records of earlier failed attempts stay, also when the cancellation comes in the pause after the last of them.
- A cancellation that interrupts the count of the copy after a successful transfer is the same error; a cancellation after the count is a success.
- A panic in a call of the source backend is an attempt error `panic in rclone: <value>` without a stack, with the setting secret values and the token known at the start masked; `global.retry` retries the attempt.
  - The calls are the methods of its Fs, files and directories, the reading and the listing, also from the worker goroutines of rclone; `NewFs` and `Shutdown` of the backend; the rclone code in the goroutine that copies.
- The shield stands on the source backend only: a panic of the backend of the local copy in a worker goroutine of rclone is not caught and crashes the process.
- A panic of rclone when opening the session or the local copy (the destination of the collection, not the copying) is a source error without retries.
- A panic in the own goroutines of a backend and in the rclone code in its worker goroutines outside a backend call is not caught: the process crashes.
- After a panic in the rclone code in the goroutine that copies, the worker goroutines of rclone of this attempt are stopped by the cancellation but not waited for: the next attempt can start before they exit.
- An error of `Shutdown` without a panic is the warning `close remote: …`; it does not fail the attempt and causes no retry. Only a panic of `Shutdown` fails an attempt that was successful before.
  - If the attempt already failed, its error stays that error and the panic of `Shutdown` is visible only in the warning `close remote: …`.
  - With a panic in `Shutdown` the token file keeps the token saved before `Shutdown`: a token refresh inside `Shutdown` itself is lost.
- The token is saved after an error, a cancellation and a panic of an attempt. A failed save is a warning of the report and a record `rclone token save failed` (`warn`, field `error`).
- On a failed run every other warning is a record `rclone warning` (`warn`, field `warning`).
- The masks are the whole value of each secret.
  - For the OAuth token (JSON) they also include the non-empty values of its `access_token` and `refresh_token`, for the token of the secrets and the one of the token file.
  - The token that an attempt reads from the file is added to the masks of the records of rclone from that attempt on.
- The parameters `access_token`, `refresh_token` and `token` of an address are always hidden: the value of the form `<name>=<value>` is replaced with `***` whatever the masks are.
  - The value ends before `&`, a space, a quote or the end of the text; the replacement applies to the error texts and to the records `rclone output` before the masks apply.
  - This includes the token that a backend refreshed during the run.
- Limits:
  - Idle HTTP connections of backends live up to 60 s.
  - The background OAuth refresh of some backends after `Shutdown` is not waited for.
  - A token that a backend refreshed during an attempt is not masked outside the parameters of an address in the records of rclone and in the error texts of this attempt.
    - The masks of its fields are added from the next attempt that reads the token file.

### rclone in the process

`backup` sets rclone up once before the collection, only when the configuration has a source of the type `rclone`. A failed setup is the error of every `rclone` source of the run, and the other sources are collected. `config validate`, `--dry-run` and the other commands do not set rclone up. The setup:

- keeps the config of rclone only in memory: `~/.config/rclone` is neither read nor written;
- notes that rclone reads `RCLONE_*` in its own init, before mega-doub can remove them: a wrong value gives a line in the standard error, and `RCLONE_FILTER_FROM=-` makes rclone read the standard input;
- removes every `RCLONE_*` from the environment of mega-doub and loads all the global options of rclone again with their defaults, so the work of the sources does not depend on these variables;
  - The record `rclone environment removed` at the level `debug` has the field `variables` with their names, without the values.
- puts the cache of the backend `iclouddrive` at its default place into the directory `mega-doub-rclone-<random>` in `TMPDIR`;
  - It is made only when the backend needs it, used only by this run and left in `TMPDIR` when mega-doub ends.
- leaves SIGINT and SIGTERM to mega-doub: rclone does not end the process on them; on Unix the accounting of rclone catches SIGUSR2 and switches `bwlimit` off and on, so SIGUSR2 does not end mega-doub either;
- shares the limits `bwlimit`, `tpslimit` and `tpslimit_burst` between all the sources of the process;
  - The record `rclone limits` at the level `info` has them as rclone prints and applies them: `1M` is `1Mi`, and `tpslimit_burst` is at least 1 while `tpslimit` is above 0.

The level of rclone follows `log_level` of mega-doub: `debug` shows all the output of rclone, including its verbose output such as a line for every copied file; `info` shows its notices, warnings and errors, `warn` its warnings and errors, `error` its errors only.

Every source of the type `rclone` runs in a session of its own, in parallel with the other sources. The flags of a source do not change `log_level`, `max_stats_groups`, `partial_suffix` (always `.part`), `inplace` (always off) and the limits, which mega-doub sets itself; `retries`, `low_level_retries`, `transfers` and `checkers` below 1 become 1.

A line of rclone becomes the record `rclone output` with the fields `target` and `source` of its source and `rclone_level`, the level of rclone: `debug`, `info`, `notice`, `warning`, `error`, `critical`, `alert` or `emergency`. The field `level` is the level of the record itself.

The record has `object`, the file or the storage of the line, when the line has one, and `text`. Its level is `debug` for `debug`, `info` for `info` and `notice`, `warn` for `warning` and `error` for the rest. The secrets of the source are replaced with `***` in `object` and `text`.

A line that belongs to no running source, such as one of a background job, gets `target` and `source` of the only running source, a late line of a finished source included. With none or several running sources it has neither field. The secrets of all the sources of the run are replaced in it.

While a source runs, the record `rclone stats` at the level `info` comes once a minute with the fields `transferred_files`, `transferred_bytes`, `checks`, `deletes` and `errors`.

## MongoDB source

The source type `mongodb` dumps the databases of a MongoDB deployment with the mongodump and mongoexport code of mongo-tools inside the mega-doub process, so neither host needs the MongoDB tools. The freezer provider [`mongo-fsynclock`](#mongo-fsynclock) shares its connection fields.

- The server is MongoDB 7.0 or newer, checked with `buildInfo`; after the check mega-doub logs the record `mongo server` with the fields `version` and `replica_set`, which is empty outside a replica set.
- The fields of the source are the [connection fields](#mongodb-connection-fields) plus the fields of [Items of a MongoDB dump](#items-of-a-mongodb-dump) and [Formats and layout](#formats-and-layout).
- The user needs the role `backup`; the user of the freezer needs `hostManager`, see [mongo-fsynclock](#mongo-fsynclock).

### MongoDB connection fields

MongoDB sources and the provider `mongo-fsynclock` share these keys. A key that is absent or `null` gets its default; for `uri` and `password` an empty string is the same as an absent key.

- `hosts` – a list of `host:port` with a port from 1 to 65535; the host has letters, digits, `.`, `-`, `_`, or is an IPv6 address in brackets. Default: `127.0.0.1:27017`.
- `uri` – a secret reference or a literal connection string that starts with `mongodb://` or `mongodb+srv://`; with it every other key except `through` is not allowed.
  - The database in the path of `uri` is only the default of `authSource`.
- `replica_set` – the replica set name. Without it the connection is direct only with a single host; with several `hosts` the driver finds the topology itself. Default: not set.
- `through` – `tunnel` or `direct`; the default is `tunnel` with an `ssh` target and `direct` with a `local` target, see [MongoDB connection](#mongodb-connection).
- `user` – the database user, a string that needs `password`; `password` – a secret reference that needs `user`.
- `auth_db` – the authentication database. Default: `admin`.
- `tls` – `true` or `false`. Default: `false`.
- `tls_ca` – an absolute path of the CA file on the host of mega-doub, passed to the tools as is; it needs `tls: true`.
- `read_preference` – `primary`, `primaryPreferred`, `secondary`, `secondaryPreferred` or `nearest`. Default: `secondary`, also without `readPreference` in `uri`, not the `primary` of the driver.

```yaml
hosts: [db1.example.com:27017]
user: backup
password: env:MONGO_PASSWORD
tls: true
tls_ca: /etc/ssl/certs/mongo-ca.pem
```

`config show` prints the effective values of `hosts`, `auth_db` and `tls` when `uri` is not used, for a source also `read_preference`, and `through` only when it is set.

A literal `uri` is checked by `config validate`; a `uri` from a reference is checked when the run starts. A connection string with a user and without a password is rejected except for the mechanisms that need none.

`mongodb+srv` works only with `through: direct`. With an `ssh` target and no `through` the effective value is `tunnel`, so such a `uri` is rejected when the run starts, not by `config validate`.

An explicit `through: tunnel` with a literal `mongodb+srv` is reported by `config validate`. A failed DNS lookup of a `mongodb+srv` host is the error `mongodb+srv lookup failed`.

From a `uri` the tools take the parameters as mongo-tools does: `compressors` and `socketTimeoutMS` have no effect, and timeouts are rounded up to whole seconds. `authMechanism=GSSAPI` is not supported and is rejected before any DNS lookup.

- A `uri` is rejected when it has a `?` in the user info, a `#` after the user info, a parameter name that is not made of ASCII letters, digits and `_`, or an `authMechanism` that is not in upper case.
- The log shows the connection as `scheme://[user@]hosts/?authSource=…&replicaSet=…&tls=true&readPreference=…`, never with a password or other parameters.

### MongoDB connection

- `through: tunnel` – every connection of the driver, including the connections to the members of a replica set, goes through the transport of the target.
- `through: direct` – the connection is made from the mega-doub process.
- With the `local` transport `tunnel` works as `direct`, and `config validate` and the run log a warning.
- A replica set over SSH needs members declared by addresses that the target can reach, since the driver dials them through the target.
- The default `read_preference: secondary` does not find the server of a replica set with a single member. Use `primaryPreferred` or `secondaryPreferred`, or connect without `replica_set`.

### Items of a MongoDB dump

- `databases_include`, `databases_exclude` – lists of regular expressions on the whole name of a database. All databases are included by default; `databases_exclude` is `local` and `config` by default.
- `collections_include`, `collections_exclude` – lists of regular expressions on the whole name of a collection, without the database. All collections are included by default, none excluded.
- mongodump skips the system collections itself, so the source has no exclusion of `system.*` of its own; `system.js` of a regular database is dumped.
- Views are kept as their definition without data, a time series collection as its buckets, and an empty collection as an empty `.bson` file.

The collections skipped at the start of the run are logged as `source item skipped` with `item` `<database>.<collection>`. A database without a selected collection at the start is skipped with the reason `no collections selected`. No database to dump is the error `no items selected`.

- Without an archive or `oplog` a database dumped by the run lists its collections again just before its dump and filters them without new skip records; a later collection may be missing, a new database is not dumped.
- A database whose name is empty, is `.` or `..`, or holds a slash, a backslash or a NUL byte fails with an error about its name before anything is written; the other databases go on.
- A collection dropped during the dump is a warning, or an empty or complete file, or a failed database, depending on the moment: a selected collection without files fails the database while the server still lists it.
- `parallel_collections` – the collections of a database dumped at the same time, `4` by default, at least `1`; it applies only to the directory form.
- `timeout` – the limit of the whole run of the source, `4h` by default, above zero; after it the source fails with `timeout <value> exceeded`.

### MongoDB users and roles

The database `admin` with the users and the roles goes into the copy by default: mongodump writes `system.users`, `system.roles` and `system.version` and skips only `system.keys`. `local` and `config` hold the data of the node and stay out.

The selection applies to `admin` as to any database. `databases_include` without `admin` or `admin` in `databases_exclude` keep the users out of the copy; collection keys that leave out any of `system.users`, `system.roles` and `system.version` give a partial copy of them or none, which this section does not cover. The items below hold when the selection takes `admin` with all three collections.

- The role `backup` reads all of it. A user who cannot read the users and roles fails `admin` and the source on every run; a copy in a directory, `bson` or `json`, still writes the other selected databases, and the backup exits with code `1` when it wrote at least one of them; with `archive: true` the archive fails as a whole and nothing is published.
- A user without the action `listDatabases` gets only the databases on which it holds a privilege, such as `find` or `insert`. When `admin` is missing from them, it fails with `listDatabases did not return the database`, with the same result as above. When the collections of every other database are listed and none of them is selected, the source fails with `no items selected`, as with `admin` left out; a database whose collections cannot be listed fails with `admin`.
  - With `oplog` this check is off, and such a user may get a copy without the users and roles.
- To leave the users and roles out, set `databases_exclude: [local, config, admin]`.
- `format: json` writes `admin/system.users.json` with the password hashes, but `mongoimport` refuses `system.*` collections, so a json copy does not restore the users. Use `bson` or leave `admin` out.

### Formats and layout

- `format: bson`, the default, writes the directory `<copy_dir>/<target>/<source>/<database>/` with the `*.bson` and `*.metadata.json` files of mongodump under its names. The name of the database is encoded.
  - A view has only its definition, `*.metadata.json`; a time series has `system.buckets.<name>.bson` before MongoDB 8.3.
- `archive: true` writes one file `dump.archive` per source with the same selection. mongodump reads the whole server: the dropped data crosses the network but is not written.
  - The role needs reading every database, as `backup` gives, even for a narrow selection.
  - The archive dumps one collection at a time, so `parallel_collections` has no effect on it.
  - Without `oplog` a collection created during the dump may be missing from the copy.
  - Without `oplog` a collection created during the dump that mongodump reads but the selection leaves out is cut with a warning, silently in a database that existed at the start and is filtered out or internal.
  - Without `oplog` the source sorts the prelude of the archive, see [Restore of a MongoDB copy](#restore-of-a-mongodb-copy); with `oplog: true` the archive differs between runs even for unchanged data.
  - The check of the archive covers only the header and the prelude; a cut of the body is caught by the dump error.
- `format: json` exports every selected collection with mongoexport into `<database>/<collection>.json`: one document per line in canonical Extended JSON, both names encoded by the rule of the directory.
  - JSON keeps no indexes, collection options or view definitions; views are skipped with the reason `view: json keeps no definition`.
  - A time series collection exports its measurements by the logical name and imports as a regular collection.
  - The collections of a database are exported one by one, so `parallel_collections` has no effect.
  - A subdocument such as `{"$numberLong": "7"}` comes back from `mongoimport` as the number 7, as Extended JSON cannot tell it from a type wrapper.
  - A first or last document with a field such as `{"$date": "2024-01-01"}` fails the check of the file and the database. Use `bson` for such data.
- `archive` and `oplog` with `format: json` are a configuration problem at `format`.
- A change of `format`, `archive` or `oplog` removes the form of the other mode after a successful run: `source item removed` with `item` `dump`, `oplog`, `prelude` or the name of the database.
- A database is written into a `.part` directory that replaces the old one only after the checks. After a failed database the `.part` directory is removed.
  - If the removal fails or the dump did not stop within its limit, the `.part` directory stays until the next run of the database.
- While another dump of the same database runs, or an instance that did not stop keeps working, the database fails with `another dump of the database still runs`.
  - Two paths that reach one directory through a link count as the same directory.

### MongoDB oplog

`oplog: true` dumps the whole server with its oplog for a consistent copy without a freeze, see [mongo-fsynclock](#mongo-fsynclock) for the other way.

- `oplog` allows no selection: any non-empty list of the four above is a problem, whatever `archive` is, and the default `databases_exclude` is empty.
- The copy holds `admin`, the allowed `config` collections and, of `local`, only the entries of `local.oplog.rs` written during the dump.
- It needs a member of a replica set, not a sharded cluster: a shard node gives a copy of its own shard. Outside a replica set the error is `oplog requires a replica set member`.
- The role needs the rights of `backup`, including reading `config.transactions` and `local.oplog.rs`.
- With an archive or `oplog` these are not dumped, even when the selection picks them: `local`, the internal databases and the `config` collections other than those below.
  - The `config` collections that stay are `chunks`, `collections`, `databases`, `settings`, `shards`, `tags` and `version`.
  - Each one is a `source item skipped` record with the reason `not in a dump of the whole server`. The directory form dumps every collection of `config` that the selection picks; `config` is excluded by default.
- With `oplog: true` and `archive: false` the directories of the databases lie in the root of the source directory next to `oplog.bson` and `prelude.json`, both with the mode `0600`.
  - With `archive: true` the oplog and the prelude lie inside `dump.archive`.
  - A failure or a cancel while the directories and the two files are replaced can leave a mix of old and new, and it is a source error.
  - With `archive: true` everything that appears during the dump stays in the copy; the directory form keeps a new collection of a dumped database and removes a new database with a warning.

### Restore of a MongoDB copy

First restore the copy into a directory with `mega-doub restore`, see [restore](#restore), then load it with the tools of MongoDB on the server of your choice.

`<uri>` is a connection string with a user that has the role `restore`; for `--oplogReplay` MongoDB requires a role with the action `anyAction` on the resource `anyResource`.

Leave the database out of the path of `<uri>` and name the authentication database with `?authSource=admin`: a database in the path limits `mongorestore` to it, and `--oplogReplay` refuses it.

- A directory of a database: `mongorestore --uri '<uri>' --db <database> --dir <copy>/<encoded database>`. The names of the directories are encoded, so restore each database by its real name.
  - The names encode as `%XX` every byte out of `[A-Za-z0-9._-]`, a leading dot or underscore, a trailing dot and the dot of a trailing `.part` in any case.
  - For example, the database `it_dumps_ёж` is the directory `it_dumps_%D1%91%D0%B6`.
  - Without `--db`, point `--dir` at the copy and map the encoded name: `--nsInclude '<encoded database>.*' --nsFrom '<encoded database>.$coll$' --nsTo '<database>.$coll$'`.
- An archive: `mongorestore --uri '<uri>' --archive=<copy>/dump.archive`. The archive keeps the real names.
  - Without `oplog` the source writes the prelude in the order of the database and the collection, so its order no longer changes between runs.
  - On the stand of the tests an unchanged server gives the same file; this is no guarantee for every server.
  - With `oplog: true` mongodump writes them in its own order, and the archive differs from run to run.
- Users and roles: a `bson` copy with `system.users`, `system.roles` and `system.version` of `admin` restores them without extra options and merges them into those of the server.
  - A user that the server already has keeps the password of the server.
  - `--drop` replaces all users and roles of the server with those of the copy, including the administrator who runs the restore.
  - Do not exclude `admin.system.version`: `mongorestore` takes the version of the authorization schema from it, and without it the restore of the users fails.
- A copy with `oplog: true`: add `--oplogReplay`; for the directory form point `--dir` at the source directory that holds `oplog.bson`.
  - `--db` is not allowed with `--oplogReplay`, so first rename every encoded directory to the real name of its database.
- `format: json`: `mongoimport --uri '<uri>' --db <db> --collection <c> --file <file>`, one call per file.
  - The names of the file are encoded, so pass the real names: without `--collection` `mongoimport` takes the encoded name, such as `c%20%D0%B6` instead of `c ж`.

### MongoDB log

The `mongo output` records carry the messages of the tools. The records of a source keep its `target` and `source`; a record about a single database also has `item`.

- Each message is one record `mongo output` with the field `text`; a multiline message stays one record, tabs and inner line breaks stay, the trailing CR and LF are removed.
- `Always` and `Info` messages use the level `info`, `DebugLow` and `DebugHigh` use `debug`. For the records of a source the log level `debug` enables all four, `info` the first two, `warn` and `error` none.
- In `text` and `item`, a URI that starts with `mongodb://` or `mongodb+srv://` in any letter case is replaced with `***` up to the next whitespace; attached punctuation goes with it.
- The literal secrets of the source are replaced too, in every form that can appear outside a URI.
- A call of the global logger of mongo-tools that no source owns has neither `target` nor `source`.
- `backup` sets up this output only when the configuration has a `mongodb` source or the `mongo-fsynclock` provider, before the recovery of the freezes.
  - `config validate`, `config show`, `--dry-run`, `init` and `prune` do not set it up.
- The global logger writes at the verbosity Info when the log level is `info` or `debug`, and no record is above `info`.

Records of the dump:

- The records `source item completed`, `failed`, `skipped` and `removed` name a database or a collection in `item`; their other fields are in [Records of the PostgreSQL sources](#records-of-the-postgresql-sources).
- `level=WARN msg="mongodump did not stop"` and `level=WARN msg="mongoexport did not stop"` after a cancel: the tool has one minute to stop, and the error of the database wraps the record.

On a cancel mega-doub waits for the dump at most 1 minute; a tool that has not stopped by then keeps working in the background. A dump whose start returns after that limit does not begin.

Known limitation: mongo-tools leaves a goroutine behind when writing a file fails.

## MySQL and MariaDB sources

The source types `mysqldump` and `mariadb-dump` dump databases, `xtrabackup` and `mariadb-backup` copy a whole server, and the freezer [`mysql-ftwrl`](#mysql-ftwrl) holds a global read lock. A source of each type needs only `type` and `id`:

```yaml
sources:
  - type: mysqldump
    id: databases
```

### MySQL connection fields

The MySQL and MariaDB sources and the `mysql-ftwrl` freezer provider share these fields:

- `bin_dir` – the directory of the programs. Without it the programs come from `PATH` where they run.
- `host` – the path of the Unix socket when it starts with `/`, otherwise a host name or an address reached by TCP. Default: `/var/run/mysqld/mysqld.sock`.
- `port` – default: `3306`.
- `user` – the database account. Without it the program decides, for example from its option files.
  - A dump that checks privileges gets `--user` of the checked session, see [rights of the dump](#rights-of-the-dump-on-routines-and-triggers).
- `password` – a secret reference, optional.
- `defaults_file` – an absolute path to an option file on the side where the program runs, not set by default.
  - The `driver` client does not read option files, so `defaults_file` with it is a configuration warning.
- `run_on` – `target` (default) or `local`.
- `run_as` – the operating-system user of the program: it runs as `sudo -n -u <run_as>`. It is not allowed with `run_on: local`.
- `client` – `mysql` (default) or `driver`.

`config show` prints the effective values of `host`, `port`, `run_on` and `client`.

The rules below are those of the client programs, such as `mysql` and `mysqldump`. The physical copies by `xtrabackup` and `mariadb-backup` pass the address and the password in their own way, see [physical copies](#mysql-physical-copies).

The address is always in the arguments, with `--user=<user>` added when `user` is set:

- for a socket `--socket=<host> --host=localhost --port=<port> --protocol=SOCKET`, with `--protocol` last;
- otherwise `--protocol=TCP --host=<host> --port=<port>`.

The arguments win over the same options of the option files. An option that replaces the address still applies, such as `dns-srv-name` of the MySQL client 8.4 and later.

### MySQL option files and password

- Without `password` and `defaults_file` the program reads its usual option files, such as `/etc/my.cnf`, `/etc/mysql/my.cnf`, `~/.my.cnf` and the MySQL login path file `~/.mylogin.cnf`.
  - With `run_as` it reads the files of that user in the home directory that sudo sets. For example, `run_as: root` reads the credentials of `/root/.my.cnf`.
- With `defaults_file` the program gets `--defaults-file=<defaults_file>` as its first argument and reads only that file. A missing file is an error of the program.
  - The global option files and `~/.my.cnf` are not read, so move the settings you need from them, such as TLS, into this file.
  - MySQL ignores a world-writable option file with a warning, so `defaults_file` must be writable only by its owner.
- A MySQL login path in `~/.mylogin.cnf` overrides `defaults_file` and the password. The MySQL programs therefore skip login paths with `--no-login-paths` when `password` or `defaults_file` is set; MariaDB has none.

The password:

- The password goes to the program in an option file through a pipe: it is never in the arguments or in the environment, and mega-doub does not write it to a disk.
- With `run_as` sudo can write it to the disk of the target when it logs the input of commands, see [run_as and sudoers of MySQL](#mysql-run_as-and-sudoers).
- The global option files and `~/.my.cnf` are not read then, so they cannot override the password.
- With `defaults_file` the pipe includes that file and then sets the password, which wins over a password of the file; the other settings of the file apply.
- If `defaults_file` is not a readable regular file for the user of the program, the run fails before the program starts with `defaults_file is not readable: <path>`.
- The include line cannot hold a path with `#` or with a space at its end, such as a space, a tab or a name ending with `à`. Such a `defaults_file` fails the run before the start.
- A password with a line break or a NUL character cannot be passed and fails the run.
- With `run_as` and `password` sudo starts `sh -c '<script>' sh <defaults_file> <program> <arguments>` as `<run_as>`, where `<defaults_file>` is the path of `defaults_file` or an empty argument.
  - See [run_as and sudoers of MySQL](#mysql-run_as-and-sudoers).

The variables `MYSQL_*` of the environment where the program runs are not cleared, but the arguments and the option file of mega-doub win over them. The errors of mega-doub never hold the password; the output of the programs is not masked.

### MySQL client and tunnel

With `run_on: local` the programs run on the host of mega-doub, and a tunnel through the target leads to the server: to its unix socket when `host` starts with `/`, otherwise to `host:port` over TCP.

- With `host:port` the tunnel listens on a TCP port of `127.0.0.1` of the host of mega-doub while a source or a freeze holds the connection, and any user of that host can connect to it.
  - The server sees a connection from the address of the target and still checks the credentials.
  - An account without a password for `localhost` or for the address of the target becomes available to those users. Use a password, or a socket in `host`: its tunnel opens no TCP port.
- For a server without TLS set the option of the server in `defaults_file`: `skip-ssl` for MariaDB, `ssl-mode=DISABLED` for MySQL. `mysqldump` rejects `skip-ssl`.
  - Over TCP `caching_sha2_password` of MySQL then also needs `get-server-public-key`, or the login can fail with `Authentication requires secure connection`.

With `client: driver`, mega-doub queries the server itself with go-sql-driver/mysql instead of running `mysql` or `mariadb`.

- Every connection goes through the transport of the target for any `run_on`: over ssh, a `host` that starts with `/` is reached as a unix socket of the target and another `host` as `host:port`, resolved on the target.
- The client opens one connection per query for the version and the list of databases and closes it.
  - `_globals.sql`, the check of the rights and `mysql-ftwrl` keep one connection for their queries.
- The client reads no option files: `~/.my.cnf` and login paths do not apply to it, and `defaults_file` with it is a configuration warning.
- `run_as` does not apply to the client. Without `password` it cannot log in as the programs of `run_as` do, by `auth_socket` or `~/.my.cnf`, so `run_as` without `password` is a configuration warning on `client`.
- Set `user`: without it, the client logs in with an empty user name.
- The client uses no TLS. Over a socket, the password of `caching_sha2_password` goes through the socket in clear text.
  - Over TCP the client encrypts it with the RSA public key that the server sends, which does not authenticate the server. ssh encrypts only the way to the target.
- The cancellation of a run closes the connection; the server stops the query when it notices that.

### MySQL programs and versions

- The stand checks the servers MySQL 8.4 and 9.7 and MariaDB 10.11, 11.4 and 11.8.
  - A server older than MySQL 8.4 or MariaDB 10.11 is refused with its version in the error. Newer series pass this limit but are not checked.
  - A server of the other family is an error.
- `mysql` or `mariadb`, depending on the source type, runs the queries of the sources and the session of `mysql-ftwrl` with `client: mysql`, at the place of `run_on`. With `client: driver` they are not needed.
- A physical copy with `client: mysql` needs the client for the version of the server; with `client: driver` it does not.
- `mysqldump` and `mariadb-dump` run at the place of `run_on`.
  - With `run_on: local` the dump program must be of the family of the server and of a series not older than it. The version of `mysql` or `mariadb` is not compared.
- `xtrabackup` and `mariadb-backup` run only on the target. Their series `major.minor` must equal that of the server, or the source fails before the copy; the patch version is not compared.
- MySQL 9.7 needs `xtrabackup` 9.7; the stand takes the image `9.7.1-rc1.1`.
- All these programs come from `bin_dir`, without it from `PATH` where they run. A source has one `bin_dir`: a directory with `xtrabackup` alone, without `mysql`, needs `client: driver`.
- `rsync` is needed only for `mode: target_dir`, from `PATH` on the host of mega-doub and on an ssh target. Its version is not checked.
- On the target a physical copy with a password needs `sh`, `stat`, `mktemp`, `rm` and a writable tmpfs `/dev/shm`.
  - `xtrabackup` with `stream` and `mode: target_dir` of both programs need `sh`, `mktemp` and `rm` also without a password.

### MySQL run_as and sudoers

Every command below runs as `<run_as>`, except `rsync`. A rule for the program alone does not match a command that goes through `sh`.

- The queries of the client, the dump program, `--version` of the copy program, and `--backup` of `mariadb-backup` and of `mode: target_dir`: without `password` the program itself, with it `sh -c <script> sh …`.
- `--version` of the client, `mysql` or `mariadb`, with `client: mysql` – optional.
  - It runs only after a failed query of the server version, to add the family and version of the program to the error when they differ from the server's.
  - Without a rule for it, the error of the query stays as it is, and the source fails anyway.
  - Its form is the same as that of the queries: without `password` the program itself, with it `sh -c <script> sh …`.
- `xtrabackup --backup` with `mode: stream` is always `sh -c <script> sh …`: the wrapper creates and removes an empty scratch directory.
- `--prepare` is the program itself, without a password and `defaults_file`.
- The holder of the directory of `mode: target_dir` is `sh -c <script> sh <remote_tmp>`.
  - `<remote_tmp>` is in its clean form: `/var/tmp/` and `/var//tmp` become `/var/tmp`, `/` stays `/`.
- `rsync` of a source with `mode: target_dir` does not run as `<run_as>`.
  - With `run_as` it runs as root through `sudo -n`: `rsync --server --sender …` on an ssh target, `rsync …` on a local target.
  - Without `run_as` there is no sudo and no rule is needed.
- The paths of the directory of `mode: target_dir` in `--backup`, `--prepare` and `rsync` change at every run, so their rules need a pattern.

With a password the stdin of `sudo` starts with it, so sudo that logs the input of commands writes it to its I/O log on the disk of the target, as with `psql` in [sudo and its logs](#sudo-and-its-logs).

Turn that off for the alias of each rule with a line after its `Cmnd_Alias`, and drop the tag `LOG_INPUT:` from the rule:

```text
Defaults!MEGA_DOUB_MYSQL !log_input, !log_stdin
```

The MySQL programs get the password neither in the arguments nor in the environment, so `log_subcmds` adds no password to the logs. `intercept` rejects the program that `sh` starts, so add `!intercept` to the line where it is on.

To get the exact line of a rule, let sudo, 1.9.4 or later, log its refusals as JSON: its usual text records do not show the arguments exactly. Add this line to sudoers and run `mega-doub backup`:

```text
Defaults:<login> log_format=json, logfile=/var/log/sudo-mega-doub.json
```

Every `reject` block of the file is a refused command:

- The file repeats the key `reject`, one block per refusal. Read every block: a tool such as `jq` shows only the last one.
  - After a refused query of the version, the next block can be the optional `--version` of the client.
- The rule is `command`, then the elements of `runargv` from the second one, in their order, separated by one space.
- Decode each JSON string first, so `\\` is one backslash and `\"` is `"`. Then escape it as in [Sudoers rules of mysql](#sudoers-rules-of-mysql); the spaces of the script stay as they are.
- An empty element, such as the missing `<defaults_file>`, is a backslash and a space right after the element before it, with no space before the backslash, as after the second `sh` in the rule with a password there.

Check a rule as root with `sudo -l -U <login> -u <run_as> <command>`: a rule that matches gives the exit code `0` and prints the command. The next command is refused only after the previous one passes, so run again after adding rules.

The blocks hold the environment of sudo, on a local target also the passwords of `env:` references. Remove the line and the file when the rules are ready.

A rule of a client that reads its queries from stdin, such as for `_globals.sql`, the check of the rights or `mysql-ftwrl`, equals a shell as `<run_as>` and any SQL as the database user. This holds for the `sh -c` form too.

### MySQL dumps

- `type: mysqldump` dumps a MySQL server with `mysqldump`, `type: mariadb-dump` dumps a MariaDB server with `mariadb-dump`.
- Every selected database goes into `<copy_dir>/<target>/<source>/<name>.sql`, with the name encoded, see [Items of a dump](#items-of-a-dump).
- The databases `information_schema`, `performance_schema`, `mysql` and `sys` are never dumped.
- `databases_include` and `databases_exclude` are regular expressions on the whole name.
- `parallel`, `1` by default, is the number of databases dumped at once.
- `global.parallel_sources` limits the sources of one target that run at once; it does not act on `parallel` and does not count other targets of the same server.
- mega-doub always passes `--single-transaction --routines --events --triggers --skip-dump-date`, and for `mysqldump` also `--set-gtid-purged=OFF`, then `args`, then `--` and the name of the database.
  - An option of `args` that turns one of these off wins.
- With `--set-gtid-purged=OFF` the dump holds no `SET @@GLOBAL.GTID_PURGED`: its restore does not set `GTID_PURGED` of the server it goes into, and the dump gives no GTID position for a replica.
  - Whether the restore works on another server depends, as for any SQL dump, on its version, its existing objects and the rights of the account.
- A dump replaces the previous file only when the program exits with `0` and its last 4 KiB hold `-- Dump completed` as a whole line, which the programs write at the end of a complete dump.
  - A database that fails before that keeps its previous file, and a failed database does not stop the others.
  - A failure after the rename, such as a failed sync of the directory, leaves the new complete file and still fails the database.

`args` must not hold the options that mega-doub sets or that break the dump of one database into its file. They are recognized in any form that the programs accept:

- any case, `_` for `-`, a group before a dot as in `--client.host`, abbreviations;
- any chain of the prefixes `loose-`, `maximum-`, `enable-`, `disable-`, `skip-` and `autoset-`;
- also in the place of the value of an option, which a program takes as an option after a `loose-` option that it does not know.

Both programs refuse:

- the connection and option files, `--databases` and `--all-databases`, the output into files (`--result-file`, `--tab`), `--dump-date`;
- the actions on the server (`--flush-logs`, `--master-data`, `--dump-slave`, `--delete-master-logs`, `--lock-all-tables`);
- `--debug`, `--log-error`, `--help` and `--version`.

Only `mysqldump` refuses these:

- `--set-gtid-purged`, `--source-data`, `--dump-replica`, `--delete-source-logs`, `--init-command`, `--init-command-add` and `--bind-address`;
- the accounts (`--users`, `--include-user`, `--exclude-user`) and the login path options.

Only `mariadb-dump` refuses `--ignore-database`, `--dir` and `--system`.

`args` may narrow a dump (`--no-data`, `--where`, `--ignore-table`): the check of `-- Dump completed` does not see that. Options that change the format (`--xml`, `--compact`, `--skip-comments`) remove that line, and a dump with them fails unless its own data puts such a line into the last 4 KiB.

The check of `args` sees only `args`: the options of the groups `[client]`, `[mysqldump]` or `[mariadb-dump]` in the option files that the program reads, such as `defaults_file`, still apply.

### MySQL accounts

The field `globals` of the dump sources is `true` by default, and `config show` always prints it. The source then writes `_globals.sql` into its directory after the list of databases and before their dumps.

- The file holds the accounts, their grants and the default roles of the server. It has the mode `0600` because it holds password hashes; the hashes never reach the log or the error messages.
- The internal accounts `mysql.infoschema`, `mysql.session` and `mysql.sys` of MySQL and `mariadb.sys` of MariaDB, all `@localhost`, are skipped.
- `CREATE USER` becomes `CREATE USER IF NOT EXISTS`, and MariaDB roles become `CREATE ROLE IF NOT EXISTS`, with `PUBLIC` left out.
- The account of the dump needs `SELECT ON mysql.*`. Without it the item `_globals` fails on every run and the source reports `_globals: …` before the errors of the databases; the databases are still dumped.
  - The only way out is `globals: false`, which also removes a previous `_globals.sql` and its `.part` file with the record `source item removed`.
  - A failed removal is only a warning of the source: the file with the password hashes stays and goes into the revision.
- With `globals: false` mega-doub does not save the accounts, so save them by your own means.
- The item `_globals` writes the records `source item completed` and `source item failed` with `item=_globals`, like a database does.

The servers damage names with letters outside ASCII in the grants on routines. `_globals.sql` therefore builds the grants on procedures, functions and packages with such a database, routine, user or host name from `mysql.procs_priv`, the same way with both values of `client`.

Such a grant works after the load only until the next `FLUSH PRIVILEGES` or restart of the server, as on the source. This is a defect of the server.

`_globals` fails in two cases; rename the object or the account, or set `globals: false`:

- the server may have cut off a name with letters outside ASCII in `mysql.procs_priv`;
  - that is a database or routine name that fills its column or is one character shorter, a user name that fills its column or is one character shorter and has no such account, or a host name that fills its column;
- `SHOW GRANTS` prints a grant that `mysql.procs_priv` does not have, because the table merges some names, such as `ъ` and `њ`.

Load `_globals.sql` after the dumps of the databases: grants on tables, columns and procedures need those objects to exist. For the restore:

- MariaDB `GRANT … IDENTIFIED BY PASSWORD` lines change the passwords of existing accounts, such as `root`.
  - This includes `healthcheck` of the container of the official MariaDB image, so the health check of that container breaks.
- `CREATE USER IF NOT EXISTS` leaves existing accounts as they are, but the `GRANT` and `SET DEFAULT ROLE` lines still add grants to them and set their default roles.
- Partial revokes of MySQL need `partial_revokes=ON` on the receiving server.
- MariaDB with a password validation plugin and `strict_password_validation=ON` (the default) rejects every `IDENTIFIED BY PASSWORD` line with error 1290: turn the option off for the load.
- A MySQL default role that the source has only from `mandatory_roles` needs the same `mandatory_roles` on the receiving server, or `SET DEFAULT ROLE` fails with error 3530.
- MariaDB users with the `ed25519` plugin need that plugin loaded on the receiving server.
- The creator of MariaDB roles gets `ADMIN OPTION`.

A user without a global `SELECT` can dump the databases with `globals: false`. It needs `SELECT, SHOW VIEW, TRIGGER, EVENT` on every database, `PROCESS` on `*.*` and the rights on routines of the next section.

On MySQL 9.7 `mysqldump` writes `Error: … column_masking_policy` for such a user and exits with `0`. The dump has the tables, views, triggers, procedures, functions and events, but no masking policies.

### Rights of the dump on routines and triggers

The dump programs leave out, without an error, the procedures and functions that the account may not see. So before the dump of a database the dump sources check the grants of the account.

A database whose routines the account may not see fails on every run, and the error names the privilege to grant. The other databases and `_globals` go on. If `SHOW GRANTS` itself fails, every database fails with that reason.

The account needs one of these:

- MySQL: `SHOW_ROUTINE` on `*.*`, or `SELECT` on `*.*` without a partial revoke of `SELECT` for the database;
- MariaDB: `SELECT` or `ALL PRIVILEGES` on `*.*`, on `mysql.*` or on `mysql.proc`, or `SHOW CREATE ROUTINE` on `*.*`;
- MariaDB 11.4 and later also: `SHOW CREATE ROUTINE` or `ALL PRIVILEGES` on the database.

Set `user` to a name; an empty `user: ''` works like an unset one. Without a name the dump logs in as the same account as the client of mega-doub: `user` in the option file groups of the dump program, such as `[mysqldump]` or `[mariadb-dump]`, has no effect. An anonymous session fails every database.

The error comes also for a database without routines and for the definer of all of its routines, because the grants do not tell that there are no others.

To back up without the routines on purpose, put `--skip-routines` into `args`; `--disable-routines` and `--routines=0`, `off` or `false` work too. The privileges on routines are then not checked. The check stays on if a later argument may turn the routines on again.

The dump programs also leave out, without an error, the triggers that the account may not see. A database whose triggers the account may not see fails on every run, and the error names the `TRIGGER` privilege to grant and `--skip-triggers`. The other databases and `_globals` go on.

The account needs `TRIGGER` or `ALL PRIVILEGES` on `*.*` or on the database. Privileges on tables do not count, even on all the tables of the database.

One of these is enough: the account, the roles of the session taken together, or `PUBLIC`. It must have the privilege in every grant of its own whose database matches the name. The same rule holds for the grants on `mysql.*` that show the routines. On MariaDB, when a role is granted to `PUBLIC`, `PUBLIC` and the roles of the session count together as one.

The rule of every matching grant holds on MySQL with `partial_revokes=OFF` too. So an account with an active role may fail although the dump would be whole: grant the privilege in every matching grant.

When grants of the account match the database and lack the privilege, such as one on `app%`, the error names them, because a new and more precise grant would hide their other privileges. Otherwise it names the database itself. Grant the privilege on every database it names.

On MySQL a revoke of `TRIGGER` or `ALL PRIVILEGES` for the database fails it, whatever else is granted. With `partial_revokes=ON` the name of the database in a grant is compared literally, otherwise as a pattern. The name in a revoke is always literal: with a revoke on `app_1` the database `app-1` passes.

The error comes also for a database without triggers, and for an account that is the definer of every trigger in it, because the grants do not tell about hidden ones. A database that lacks both rights gets one error with both reasons.

To back up without the triggers on purpose, put `--skip-triggers` into `args`; `--disable-triggers` and `--triggers=0`, `off` or `false` work too. The privilege is then not checked. A later `--add-drop-trigger` does not bring the triggers back into the dump, it only brings back the check.

A role that `init-command` of an option file turns on does not count, as the dump program does not run it: make it a default role.

The check does not see the privileges of an anonymous account `''@…` on the same database, which the server may apply instead of those of the account: then the triggers, and on MariaDB the routines, are lost without an error. Grant the privileges on `*.*` or drop the anonymous account.

The grants are not read and `--user` of the checked session is not passed only when both the routines and the triggers are turned off.

### MySQL physical copies

`type: xtrabackup` copies a MySQL server with Percona XtraBackup, `type: mariadb-backup` a MariaDB server. The program runs on the target (`run_on: local` is rejected) as `run_as` and must read the data directory of the server.

- `mode: stream`, the default, writes `backup.xbstream` (xtrabackup) or `backup.mbstream` (mariadb-backup) into the directory of the source and checks the stream on the fly.
  - `unpack: true` writes the files of the stream into `backup/` instead. A successful run removes the other forms.
  - `prepare` and `remote_tmp` are not allowed with `stream`, whatever their value.
- `mode: target_dir` is described in [target_dir](#mysql-target_dir). `unpack: false` is allowed there and `config show` prints it; only `unpack: true` is refused.
- `parallel`, `1` by default, is `--parallel` of the program, the number of its threads in one source.
- `global.parallel_sources` limits the sources of one target that run at once; it does not act on `parallel` and does not count other targets of the same server.
- The password never goes into argv or the environment: a wrapper `sh` writes `[client] password=…` into a file in `/dev/shm` whose name it removes first and gives the program `--defaults-file=/dev/fd/3`.
  - `/dev/shm` must be a tmpfs writable by `run_as`; tmpfs pages may go to swap.
- xtrabackup does not know `--protocol`: `host: localhost` is rejected, set the path of the socket or an address such as `127.0.0.1`. With `password` or `defaults_file` it gets `--no-login-paths`.
- For a stream xtrabackup gets an empty scratch directory under `$TMPDIR` of the wrapper, `/tmp` without it (sudo of `run_as` usually drops `TMPDIR`).
  - The wrapper removes it after the run unless the wrapper is killed. On `TERM`, `INT` and `HUP` the wrapper sends `TERM` to xtrabackup.
- A copy succeeds only with the exit code `0` and `completed OK!` in stderr. A copy of MariaDB also needs the line `Acquiring BACKUP LOCKS...` in the output.
- Lines with `[ERROR]` of a successful copy become warnings of the source, such as a missing `SELECT` on `performance_schema.replication_group_members`: grant it to drop the warning.
- The rights of the user on MySQL are `BACKUP_ADMIN, PROCESS, RELOAD, LOCK TABLES, REPLICATION CLIENT` and `SELECT` on `performance_schema.log_status`, `keyring_component_status`, `replication_group_members`.
- The rights of the user on MariaDB are `RELOAD, PROCESS, LOCK TABLES, BINLOG MONITOR`.

`args` must not hold the following, in any form that the programs accept:

- the options of the connection, the stream and the directories, `--parallel`, compression and encryption;
- other operations (`--prepare`, `--copy-back`, `--export`, incremental copies and others);
- the options that change the server (`--history`, `--register-redo-log-consumer`, `--kill-long-queries-timeout`, `--safe-slave-backup`, `--dump-innodb-buffer-pool`);
- `--no-server-version-check`, `--log-bin`, `--log`, `--debug`, `--core-file`, `--help` and `--version`;
- `--no-lock` of `mariadb-backup`, and `--page-tracking` and `--redo-log-arch-dir` of `xtrabackup`.

`--databases`, `--tables`, `--lock-ddl`, `--no-lock` of `xtrabackup` and similar are allowed: they narrow the copy or change its consistency, and the source does not see that. A narrowed copy must not replace the data directory, see [Restore of databases](#restore-of-databases). `--datadir` and the other options of the location of the data of the server are allowed too.

Such options, also `--innodb-data-home-dir`, `--innodb-undo-directory` and `--aria-log-dir-path`, change where the program reads the data, and a wrong value copies the wrong files or fails.

**The copy of `mode: stream` is not prepared**, and neither is the copy of `mode: target_dir` without `prepare: true`. Before a restore unpack a stream and run `--prepare` with a program of the same series as the server, see [Restore of databases](#restore-of-databases).

### MySQL target_dir

- `mode: target_dir` copies the server with `--backup --target-dir` into a new temporary directory on the target, then copies the directory into `<copy_dir>/<target>/<source>/backup` with `rsync`.
- `prepare: true` runs `--prepare` on the temporary directory before `rsync`, so a full copy can be restored by moving the files into an empty data directory. It is `false` by default.
- `remote_tmp`, `/var/tmp` by default, is the directory on the target for the temporary directory.
- The temporary directory is `<remote_tmp>/mega-doub-<instance>-<run id>.<random>` with mode `0700`, owned by `run_as` or by the login of the target.
  - The records `target directory created` and `target directory removed` carry its path.
- Free space under `remote_tmp`: a full copy of the data files plus the growth of `--prepare`. Put `remote_tmp` on a volume with room; `/tmp` on a tmpfs and the volume of the data directory are poor choices.
- The directory goes away after every run, failed, cancelled or interrupted runs included: a shell on the target owns it and removes it when the run ends or the connection of mega-doub breaks.
  - It stays after a `SIGKILL` of that shell, a reboot of the target or a failed removal, for example of a file that `run_as` cannot delete.
- A failed removal fails the source and names the directory.
  - When the run is cancelled or interrupted, during the copy or during the removal after a complete copy, the source ends as interrupted, and the record `target directory not removed` at `ERROR` names the directory.
- A `SIGKILL` of mega-doub itself does not stop the program on the target: it may run on to its end and write part of the copy into a new directory of the same path.
  - Remove such `mega-doub-*` directories under `remote_tmp` by hand.
- The new `backup` replaces the previous one only after `rsync` succeeds; a run that fails before that leaves the previous `backup` as it was.
  - When only the removal of the temporary directory fails, the source fails or ends as interrupted, but the new `backup` is already in place.
- `rsync` compares the files by their content (`--checksum`, with `--no-times`) and uses `--link-dest` of the previous `backup`, so a file with unchanged content and attributes (mode, owner and group) becomes a hard link.
  - A changed file is copied even with the same size and mtime. A file whose mode or owner changed is copied too, since a hard link shares them with the previous `backup`.
  - The comparison reads the whole temporary directory and the previous `backup` on every run, and the files of `backup` do not keep the mtime of the files of the server.
- A target over ssh needs `auth: [agent]` or `auth: [key]`: `rsync` goes through OpenSSH.
- The shell that owns the directory holds a session of the connection for the whole copy, see [ssh targets](#ssh-targets).
  - With many parallel sources the commands of the sources of one target wait in turn for a free data session, and the wait counts towards `global.timeout`.
- The artifact is the directory `backup`, as with `unpack: true`; switching the mode removes `backup.xbstream` and `backup.mbstream` after a successful run.

### MySQL stream check

With `unpack: true`, a stream of `xbstream` or `mbstream` is written as a directory of files; the format is set by the option, not guessed. The stream is checked while it is read, without a separate pass, and a check without writing gives the same count and size of files.

- The magic and the CRC32 sum of the data of every chunk are checked.
- Empty and absolute paths, paths with `..` or NUL and paths of 512 bytes and longer are refused; nothing is written outside the target directory.
- The data of a file continues at its current position, except for a repeated copy of a file in the MariaDB dialect, which starts with a data chunk with the rewrite flag.
  - A repeated copy of an empty file has only an end chunk and fails the check.
- A file without an end chunk fails the check.
- Data chunks, the sparse chunks of xtrabackup, the position, rename and remove chunks of mariadb-backup and unknown chunks with the ignorable flag, which are checked and skipped, are supported besides end chunks.
- The first error stops the unpacking and fails the operation with the path of the chunk and its offset in the stream. The files written before the error stay in the target directory; the caller removes them.

### DDL during a MariaDB copy

With `mariadb-backup` the source fails when a table of Aria without partitions is renamed during the copy (MDEV-44249), unless an option below leaves it out under its old name:

- `--databases`, `--databases-exclude`, `--databases-file`;
- `--tables`, `--tables-exclude` or `--tables-file`.

MariaDB builds before 10.11.8 and 11.4.2 are an exception: they copy Aria under a lock, so a `RENAME` there neither damages the copy nor fails the source.

The error lists the renamed tables: with `stream` and `unpack` with the whole chain of names, with `target_dir` with the last name only. The names are as in the file names, with special characters encoded by the server (a dot is `@002e`). The previous artifact, if any, stays and `mega-doub backup` exits with `1`.

A later `DROP` of the renamed table or of its database during the copy leaves no error about lost rows of this table, with `stream` and `unpack` also when it is created anew. Other renames in the same copy still fail the source with such an error.

For this rename with a drop, `stream` fails only when `mbstream -x` cannot unpack its stream, of a MyISAM table too. This depends on the order of the files of the log tables in the data directory of the server, so the same DDL may fail on one server and succeed on another.

That error names one renamed file with its old and new name. It keeps the previous artifact, if any; `unpack: true` reads such a stream.

A change of the engine of the renamed table is still an error with `stream` and `unpack`, with `target_dir` it may leave none. A second `RENAME` after `PARTITION BY` may leave no error of the rename. The rename may be harmless, the source cannot tell. Repeat the backup without DDL.

With `target_dir` other DDL that looks like a `RENAME` in the output of the program may fail the source too: a drop with a new creation or two changes of the engine in one copy. `target_dir` relies on that output and fails a copy with `.frm` files when the output has no lines of copied `.frm` files.

These changes are not detected, so avoid DDL on Aria and MyISAM during the copy:

- `TRUNCATE` of Aria, `DROP` + `CREATE` and `CREATE OR REPLACE` of Aria and MyISAM (MDEV-44527);
- a swap of names of MyISAM or partitioned Aria tables;
- a rename of a table left out by the six options above;
- a table or view created under the name of a table of Aria or MyISAM dropped during the copy, which the copy may lack.

`--no-lock` is rejected in `args` of `mariadb-backup`. Set in an option file (`[mariabackup]`, `[mariadb-backup]`, `[xtrabackup]`) it fails the source.

### MySQL log

- `mysql server` with `version` and `flavor` of the server. It is written before the check of the family and the series, so the record stays even when the server is refused.
  - A source writes it for either `client` at the first successful query of the version; later queries reuse the saved version.
  - `mysql-ftwrl` writes it once per session, for either `client`.
- `mysql output` with `program`, `stream` and `line`: stdout of the queries of the client at `debug`, its stderr and the output of the dump and copy programs at `info`.
  - The messages of the driver have `program: driver` and `stream: stderr` at `info`, a record per line.
  - The records of the dump programs also have `item` with the database name.
  - The stdout of the queries for `_globals.sql` is not logged: it holds password hashes.
- `target directory created`, `target directory removed` and `target directory not removed`, see [target_dir](#mysql-target_dir).
- `source item completed`, `source item failed` and `source item removed` with `item` for the databases, `_globals` and the forms of a physical copy that a run removes.

## Hooks

A target and a source of any type take the key `hooks`: the optional programs `pre`, `renew` and `post`, which freeze the data around the collection, and `max_freeze`. A source also takes `freeze`, see [Freeze](#freeze). The sources of a target run inside the hooks of the target.

```yaml
targets:
  - name: db01
    transport: ssh
    # host, user and the other fields of the ssh target
    hooks:
      max_freeze: 0
      pre:
        command: [/usr/local/sbin/freeze-db, --lease]
        timeout: 60s
        retries: 0
        run_on: target
        sudo: false
        env: [PGHOST]
      renew:
        command: [/usr/local/sbin/freeze-db, --renew]
        timeout: 10s
        every: 30s
      post:
        command: [/usr/local/sbin/thaw-db]
    sources:
      - id: data
        # type and the fields of the source type
        hooks:
          pre:
            command: [sync]
```

Every hook has these fields:

- `command` is required: the program and its arguments, run without a shell, so a shell command goes through `[sh, -c, '…']`.
- `timeout`, `60s` by default, limits one attempt; `retries`, `0` by default, adds attempts after a failed one.
- `run_on` is `target`, the default, for the host of the target or `local` for the host of mega-doub; for a `local` target both are this host.
- `sudo` runs the hook through `sudo -n --`. Without the key it is the `sudo` of the target, but `false` for `run_on: local` of an `ssh` target.
  - `sudo` gets `sh -c '. /dev/stdin; exec "$@"' -- <program> <arguments>` on this host and on an `ssh` target, so the sudoers rule of the backup user must allow that `sh` command.
- `env`, `[]` by default, names the variables of the environment of mega-doub that the hook gets.
- `every` of `renew` only is the interval of the renewal. Without it `pre` must give the interval, see the commands below, otherwise the target or the source fails after `pre`.

`max_freeze` limits the freeze window: a positive value is the limit, a negative one means none, `0`, the default, means one hour with `renew` and none without it.

The validation reports these problems: an empty `command` or an empty program, a `timeout` that is not above zero, a negative `retries`, a `run_on` other than `target` and `local`, and `renew` without `pre`, `requires hooks.pre`.

- A name of `env` matches `^[A-Za-z_][A-Za-z0-9_]*$`, does not start with `MEGA_DOUB_` and is not repeated.
- `every` is above zero and above the effective `timeout` of `renew`.
- `renew` without `post` and `max_freeze` without `pre` and `freeze` give warnings.
- A problem names its path, such as `targets[0].sources[1].hooks.renew.every`.

`config show` prints `hooks` only where they are given, with the defaults of the fields of every hook filled in, except `every`. It prints `command` and `env` as they are written, so a secret must not be an argument of `command`.

### Phases

`backup` runs `pre` of a target before its sources and `pre` of a source before its work. The sources of a target run in parallel up to `global.parallel_sources`, so the work of one source may start before `pre` of another. With `pre` or `freeze`, `post` runs after the freeze window ends, which may come before the end of the work; without them, `post` runs after the work. The backup of the copy directory follows the collection.

- A target without `pre`, `renew` and `post`, or a source without them and without `freeze`, runs without hooks and markers. A marker of the hooks exists only for a scope with both `pre` and `post`.
- A source with `freeze` and without `pre` runs in a guard without a marker of the hooks; a freezer that is a `Recoverer` still keeps its freeze marker `<source>.freeze`, see [Freeze](#freeze).
- A failed `pre` runs `post` if it is set, fails its target or source; the exit code is `1` when the revision is created, see [Exit codes](#exit-codes).
- A failed `pre` of a target fails its sources that have not run, and a stop by the hooks of a target fails its running sources.

The freeze window lasts from the end of `pre`, with a freezer from the end of `Freeze`. It ends at the start of `post`, with a freezer at the start of `Thaw`, which `post` follows; without `pre` and `freeze` there is no window and `post` runs after the work.

A source releases its target when it is fixed: when it reports its read data, or else when its run ends.

- A source with `pre` or `freeze` that reports its read data starts to end its window: a running `renew` is canceled and awaited, then `Thaw` runs with a freezer, and `post` follows, if it is set.
- The window ends after that wait, so a slow `renew` lengthens it. The source releases its target after `Thaw` and `post` return, so a slow `Thaw` delays it; without both, the release follows the window.
- A source without `pre` and `freeze` that reports its read data releases its target at once; its `post`, if set, runs after the work.
- A source that ends its work without a report starts to end its window, if it has one, in the same way, runs `post` if set, and then releases its target; without hooks it releases it on return.
- A target with `pre` starts to end its window when every source has released it: a running `renew` is canceled and awaited, then `post` runs, if it is set. A target has no `Thaw`.
- Without `pre` a target has no window, and its `post` runs after its sources return.
- A long read does not keep the target frozen only for a source that reports; any other source holds it until its run ends, with its `Thaw` and `post`.

`renew` runs on the grid of its interval from the start of the window, and a tick that passes during a call is skipped. The deadline of a call is one interval from its actual start, so after a late start it lies past the next tick. A retry starts only when its `timeout` fits before the deadline, so it can begin after that tick.

A `renew` that runs at the end of the window is canceled, and `Thaw` and `post` wait for its end.

A failed `renew` and a window longer than `max_freeze` end the window fail-closed: the work is canceled, the target or the source fails, and `Thaw` with a freezer and `post` do not wait for the work but wait for the canceled `renew` to end.

### Environment

- Every hook gets `MEGA_DOUB_INSTANCE`, `MEGA_DOUB_RUN_ID`, `MEGA_DOUB_TARGET`, `MEGA_DOUB_SOURCE`, empty for a target, `MEGA_DOUB_PHASE` and `MEGA_DOUB_ATTEMPT`, from `1`.
- `MEGA_DOUB_PHASE` is `pre`, `renew`, `post` or `recovery`, see [Markers](#markers).
- A hook on this host without `sudo` inherits the whole environment of mega-doub, including the values of the `env:` references of the storage and the sources.
  - The masks of hooks do not hide them: a hook that prints the environment puts it into `hook output` as it is, so a hook must not print the environment or secrets.
- On an `ssh` target and under `sudo` a hook gets `MEGA_DOUB_*`, the names of `env` and the variables set by `::mega-doub::set` in the hooks of its target and source, not the rest of the environment of mega-doub.
- Under `sudo` the usual `env_reset` applies and the transport passes these variables inside `sudo`.
  - `!env_reset` gives a hook that runs as root the whole environment of mega-doub with the values of the `env:` references, `env_keep` the variables it lists, secrets too if it names them, so neither must be set.
- The variables that the hooks of a target set reach the hooks of its sources as they are when the source starts.

### Commands

A hook talks to mega-doub with the lines of its stdout that start with `::mega-doub::`, the other lines go to the log:

- `::mega-doub::set NAME=value` in `pre` and `renew` sets a variable for the later hooks of the target or the source and of the sources of a target;
- `::mega-doub::mask value` in any phase hides the value in the records from then on; a source gets the masks of its target as they are when the source starts;
- `::mega-doub::warn text` in any phase logs the warning `hook warning`, which does not change the exit code;
- `::mega-doub::skip reason` in `pre` skips the target or the source: `post` runs only if it is set, and the run logs `target skipped` or `source skipped`; a failed `post` gives `target failed` or `source failed` instead;
- `::mega-doub::renew-every 30s` in `pre` sets the interval of `renew` instead of `every`.

A command that is unknown, broken or not allowed in the phase fails the hook. The error names the number of the line of stdout and the name of a known command, but not the line itself.

```sh
set -eu
token="$(/usr/local/sbin/freeze-db --lease)"
printf '%s\n' "::mega-doub::mask ${token}"
printf '%s\n' "::mega-doub::set LEASE_TOKEN=${token}"
echo '::mega-doub::renew-every 30s'
```

- A value of `set` is stored in the marker as plain text with the mode `0600`: a secret from `set` must get its `mask` before its first output.
- A `mask` in stdout hides the value in the next lines of stdout and in the whole stderr of the attempt: stderr reaches the log after the program ends.
- An attempt holds at most 1 MiB of stderr, the oldest lines beyond it are logged at once with the masks known then.
- A background process that keeps the output of a hook open delays its end: on this host for 10 seconds, after which the output is cut, on an `ssh` target up to `timeout`.
  - A hook must redirect the output of its background processes.
- A stopped hook under `sudo` gets the signal through `sudo`, so its descendants that run as root may outlive the stop.
- `retries` is bounded by the budget of `global.retry`: a negative `max_retries_time` disables the retries of the hooks.
- The hooks of one `ssh` target share its service sessions, see [ssh targets](#ssh-targets), so `pre` and `post` must be short.

### Markers

A target or a source with `pre` and `post` keeps a marker in `<state_dir>/hooks` from before `pre` until a successful `post`: `<target>.json` or `<target>/<source>.json`. A failed `post` leaves it.

- The marker holds `post`, the run, the variables of `set` and the masks as of its last write.
- It is written before `pre`, rewritten after `pre`, after a `renew` that changed the variables or the masks, and before `post`, also when `pre` or `renew` failed.
- A run killed during `pre` leaves a marker without the variables of that `pre`, so `post` must work without them.

Before the collection, also without targets, `backup` runs the `post` of every marker that an earlier run has left, killed or with a failed `post`, so `post` must be idempotent.

- The `post` of a marker gets `MEGA_DOUB_PHASE=recovery`, `MEGA_DOUB_RUN_ID` and the variables of the old run, the values of the names of `env` come from the current environment.
- A marker whose `post` succeeds is removed; a marker whose `post` fails stays, and its target fails with `post of a previous run is not recovered` without its hooks and sources.
- A marker of a target that the configuration no longer has stays with the error `unknown target`.
- To remove it, put the target back for one run, so that the recovery runs `post`, or run `post` by hand and remove the file of the marker.
- A marker left after the recovery gives the exit code `1`, the backup of the copy directory goes on.
- A `post` that fails after a stop of `backup` logs no `hook failed`: the run exits with `4`, and the marker, if the hooks have one, stays for the recovery of the next run.
- A directory of the markers that can not be read stops `backup` before the collection with the exit code `3`.
- `init`, `prune` and `--dry-run` do not touch the markers.

A lock bound to a database session can not be a shell hook, it ends with the client that the hook starts. `FLUSH TABLES WITH READ LOCK` ends when the client exits, and `pg_backup_start()` and `pg_backup_stop()` of PostgreSQL 15 run in one connection: the freezer providers `mysql-ftwrl` and `pg-backup` serve them, see [Freeze](#freeze).

### Freeze

The key `hooks.freeze` of a source names a freezer provider and sets its fields at the level of `provider`; a target takes no `freeze`. The providers of the binary are [`pg-backup`](#pg-backup), [`mongo-fsynclock`](#mongo-fsynclock) and [`mysql-ftwrl`](#mysql-ftwrl); a provider is set in `hooks.freeze` of a source of any type, not only of the type that shares its connection fields.

```yaml
hooks:
  freeze:
    provider: pg-backup
    run_as: postgres
```

The order of a run is `pre`, `Freeze`, the work, `Thaw`, `post`.

- `Freeze` runs after `pre`, the rewrite of the marker, the skip check and the interval check; if any of them fails, `post` runs without `Freeze`.
  - Without `pre`, `Freeze` runs at once, after the freeze marker if the freezer keeps one.
- `Thaw` runs only after a successful `Freeze`. If `Freeze` fails, also by a cancel, the window does not open and there is no `freeze window` record; the work and `Thaw` do not run, and `post` still runs.
  - The error is `freezer <name> freeze: <reason>`.
- If `Thaw` fails, the error is `freezer <name> thaw: <reason>`. The join of the `Thaw` error and the `post` error, with every part once, is the result of the closing; it hides a skip.
- If `Freeze` fails with a freeze marker and `Recover` fails too, the error is `freezer <name> freeze: <reason>` joined with `freezer <name> recovery: <reason>`, `post` runs, and the marker stays for the next run.
- The reason is masked with the masks of the guard, including those that `pre` declared.
- `Freeze` and `Thaw` run under the context of the work, `post` under a context that a cancel does not stop. A source with `hooks.freeze` gets the context of the work of its target.
  - It is also canceled when the work of the target returns, when the window of the target outlasts `max_freeze` or when a renewal of the target fails. `release` of the target does not cancel it.
- `Thaw` is called at most once and always before `post`; concurrent ends wait for the same result. A running `renew` is awaited before `Thaw`.

The freeze window opens at the end of `pre` or, with a freezer, at the end of `Freeze`: if `Freeze` returns `nil` it opens even when the context is already canceled, and the work then gets the canceled context. It closes once at the first of these ends:

- the work returns, panics or calls `release`;
- the window outlasts `max_freeze`, or a renewal fails.

Then `renew` stops, the length of the window is decided, and `freeze window`, `Thaw`, `freezer thawed` or `freezer failed` and `post` follow. `max_freeze` and the grid of `renew` count from the start of the window.

- A cancel does not close the window: work that ignores it keeps the freeze until it returns. `Thaw` then gets the canceled context.
- When the window outlasts `max_freeze` or a renewal fails, the work is canceled and `Thaw` and `post` run without waiting for it. If the work panics, the panic goes on after `Thaw` and `post`.
- If `max_freeze` is used up before the work starts, the work is not called, and `Thaw` and `post` run at once.

The validation and the configuration:

- An unknown provider is a load error at `hooks.freeze.provider`, a missing one at `hooks.freeze`, an unknown key of the block at `hooks.freeze.<key>`.
- `freeze` in the hooks of a target is the validation error `freeze is only allowed in source hooks` for any value but `null`. `freeze: null` and a missing key are skipped and activate nothing.
- The problems of the provider are at `targets[N].sources[M].hooks.freeze.<field>`.
- `max_freeze` with `freeze` and without `pre` gives no warning, `renew` without `pre` stays an error.
- A `freeze` other than `null` makes the hooks of the source active, so the guard is built for it, as for `pre`, `renew` or `post`.
- `config show` prints the fields of the provider under the hooks of the source after `post`, a `plain:` reference and a value without a prefix as `plain:***`, the other references as written.
- The provider is built from its name for a source with `freeze` only. It gets the directory of the source as the directory of its result, and the label `mega-doub-<instance>-<run_id>`.
- If it cannot be built, because it is unknown, its builder fails, its configuration is missing or it returns no freezer, there is no `pre`, no marker, no work and no `post`.
  - The source fails with `freezer <provider> freeze: <reason>`, never as a skip, and the record `freezer failed` has `phase=freeze` and the reason as it is.

#### Freeze marker

A freezer that implements `hook.Recoverer` keeps the marker `<state_dir>/hooks/<target>/<source>.freeze` from just before `Freeze` until a successful `Thaw` or a successful `Recover`: the `Recover` right after a failed `Freeze`, at the start of `Do` or at the start of the command.

- A freezer without `Recover`, such as `pg-backup`, keeps no marker, and so does a source whose freezer is not a `Recoverer`, with or without `pre`.
- The marker is a one-line JSON file of version 1 with the fields `version`, `provider`, `target`, `source`, `written`, `instance` and `run_id`.
  - It is not a `*.json` file, so the recovery of the markers of the hooks does not see it.
- A failed `Freeze` calls `Recover` at once, with the data of the marker that this same `Do` wrote, so a marker that can not be read does not skip `Recover`. A failed `Thaw` and a failed `Recover` leave the marker.
- When `Recover` fails right after a failed `Freeze`, the source fails with the error of `Freeze` joined with `freezer <name> recovery: <reason>`, `post` still runs and the marker stays for the next run.
  - The error `freeze of a previous run is not recovered` does not come from this case.
- A source with `freeze` and without `pre` runs in a guard without the marker of the hooks.
  - When the provider is a `Recoverer`, the guard still keeps the freeze marker; the marker of the hooks (`<source>.json`) needs a guard with `pre` and `post` together.

#### Recovery of freezes

The next `backup` recovers a marker that stays, in two places.

- At the start of the command, before the markers of the hooks, `RecoverFreezes` walks `<state_dir>/hooks/<target>/<source>.freeze`.
  - It builds the freezer from the current `hooks.freeze` of the source with the label `mega-doub-<instance>-<run_id>` of the marker and calls `Recover`.
- At the start of `Do` of a source with a marker, `Recover` runs before `pre`. If it fails, the source fails with `freezer <name> recovery: <reason>` without hooks and work, and the marker stays.
- A recovered freeze removes the marker and writes `freezer recovered`. A failed recovery keeps the marker and writes `freezer recovery failed`, see [Records of the hooks](#records-of-the-hooks).
- A source whose marker the recovery at the start of the command has left then fails with `freeze of a previous run is not recovered` without hooks and work, and the other sources of the target run.
- A marker of a target, a source or a provider that the configuration no longer has, or of a freezer without `Recover`, stays too.
  - The error is `unknown target`, `unknown source`, `freezer is not configured`, `provider <x> differs from <y>` or `provider <x> can not recover a freeze`.
  - The provider is checked first: a marker of another provider gives `provider <x> differs from <y>` also for a freezer without `Recover`.
- The exit code of a run with a freeze marker left is `1`, also when no target is configured. A cancelled run gives the code `4`.
  - After the cancellation a failure other than `context.Canceled` still writes `freezer recovery failed`.
- A directory of the freeze markers that can not be read stops the recovery first: it writes `freezer recovery failed` with `error` only and gives the code `3`, and `marker recovery failed` is not written for it.
- The directory can become unreadable between the walk of the freezes and the walk of the markers of the hooks (`hook.Recover`): then `marker recovery failed` is written with `error` only and the code is `3` too.
- To remove a marker that stays by hand, bring the source and the provider back for one run so that the recovery can succeed, or release the freeze yourself and delete the marker file.
- Recovery follows the current configuration of the source: if the connection of the source changed before the recovery, the freeze of the former server stays and must be released by hand.

#### pg-backup

The provider `pg-backup` puts a PostgreSQL session into the non-exclusive backup mode with `pg_backup_start` for the freeze and ends it with `pg_backup_stop` on the thaw. PostgreSQL 15 or newer is required.

- The connection fields are those of [Connection fields](#connection-fields): `client`, `bin_dir`, `host`, `port`, `user`, `password`, `sslmode`, `run_on` and `run_as`.
- `wait_for_archive` is `true` by default: `pg_backup_stop` waits until the last WAL segment of the backup is archived.
- `checkpoint` is `fast`, the default, or `spread`: the kind of the checkpoint at the start of the backup.
- `client: psql`, the default, keeps the session in a `psql` process that gets the queries on its stdin.
- `client: pgx` opens the session itself through the target; the peer authentication of `run_as` is not available with it.
- The session sets `statement_timeout = 0`, `idle_session_timeout = 0`, `transaction_timeout = 0` (PostgreSQL 17 and newer only), `tcp_keepalives_idle = 60`, `tcp_keepalives_interval = 10` and `tcp_keepalives_count = 6`.
  - So the server does not end it during a long copy. With `psql` they are set by `SET` after the check of the version, before `pg_backup_start`.

The result in the root of the directory of the source:

- After a successful thaw the file `backup_label` is always there; a copy without it is not usable.
- `backup_label` must lie in the root of the data directory, so the `paths` entry of the `files` source ends with `/./`, such as `/var/lib/postgresql/17/main/./`.
  - Without `/./` the data lands in a subdirectory and `backup_label` beside it; a restore without `backup_label` in the data directory starts from the checkpoint of `pg_control`.
- The file `tablespace_map` appears only when the cluster has tablespaces outside the data directory, and then it is required for the restore too. Without them its absence is normal.
- The `files` source copies the data directory with `-a`, the default `-aHAX` included, which keeps links as links: `pg_tblspc/<oid>` stays a link, and the copy has no files of tablespaces outside the data directory.
  - Add the directories of tablespaces outside the data directory to `paths` of the same `files` source as the data directory: its freeze window then covers them. A separate source does not fit.
  - The `/./` of each tablespace path must put it in its own subdirectory: `/srv/pg/./tblspc_main` gives `tblspc_main`.
    - The names differ between all the tablespaces of the source: `/srv/a/./data` and `/srv/b/./data` both land in `data/`.
    - The name must not be one in the data directory of PostgreSQL (`base`, `global`, `pg_*` and the like), nor `backup_label` or `tablespace_map`, the files that the freeze writes to the root.
    - With `/pgdata/./` and `/base` the tablespace lands in `base` of the cluster, and the copy cannot be restored.
  - The restore moves that subdirectory to the path from `tablespace_map`. The `/./` and `-R` rules are in [Files source](#files-source).
- If a result file cannot be written, both are removed and the thaw fails with the error `backup is not usable`. The same error comes when the session is lost or the context is canceled during the freeze.
- The restore also needs the WAL from the start to the end of the backup. The operator archives it with `archive_mode` and `archive_command`.
  - With `wait_for_archive: true` the thaw waits for the archiving of the last segment.
- On a standby `pg_backup_stop` waits for the archiving only with `archive_mode = always`. With `archive_mode = on` and `wait_for_archive: true` it does not wait, and the operator checks the archive.

The log and the thaw:

- Every line of the stderr of `psql`, such as the NOTICE of `pg_backup_stop` about the archiving of WAL, is the record `postgres output` with `program=psql` and `stream=stderr`.
- When a query fails, `psql` ends, and the error of the freeze or the thaw holds the tail of its stderr.
- The thaw closes the stdin of `psql` and waits for it; a `psql` that ends before the thaw means a lost session.
- On an `ssh` target `psql` with `run_on: target` holds one service session of the ssh connection for the whole freeze, and the target gets one more for it, see [ssh targets](#ssh-targets).
  - It takes no data session, so the dumps of the target do not wait for the thaw to get one.
  - `client: pgx` and `run_on: local` hold no session.

##### psql and TLS

With `run_on: target` `psql` runs on the target as the `run_as` user.

- With a socket `host`, `/var/run/postgresql` by default, the peer authentication of that user works without a password.
- With a TCP `host`, such as `db.example`, the server applies the method of the `pg_hba.conf` line for TCP connections, for example a password, and the freeze fails without it.
- With a TCP `host` mandatory TLS needs `PGGSSENCMODE=disable` in the environment of `psql`, or libpq may choose GSSAPI encryption; where to set it, with `run_as` too, see [Programs and clients](#programs-and-clients).

With `run_on: local` `psql` runs on the host of mega-doub and connects through the tunnel via the target by a unix socket, where libpq ignores `sslmode`.

- With a TCP `host` every `sslmode` that requires TLS (`require`, `verify-ca` and `verify-full`) is rejected: the leg from the target to the server would go without TLS or without the check of its certificate.
- The key `sslmode` of the configuration wins over the service and the environment, so `disable`, `allow` or `prefer` in it lets the freeze start.
- Without the key `psql` takes its `sslmode` as libpq does, and the check follows it: the key `sslmode` of the `PGSERVICE` service of the environment of mega-doub, else its `PGSSLMODE`, else `require` for `PGREQUIRESSL=1`.
  - Else it is `verify-full` when `sslrootcert`, of the service or `PGSSLROOTCERT`, is `system`. The freeze then fails before `psql` starts.
- A passed check gives `psql` the `sslmode` that it found, the default `prefer` included, in its connection string, which wins over the service and the environment.
  - So a later change of the service file or the environment does not change it.
- A value that is not `disable`, `allow`, `prefer`, `require`, `verify-ca` or `verify-full`, such as an empty `PGSSLMODE` or `sslmode=bogus` in the service, fails the freeze before `psql` starts, with the source named.
- A `sslrootcert` of `system` that appears after the check is refused by libpq itself as a weak `sslmode`.
- It fails too when a service is set and its `sslmode` cannot be told:
  - the service file cannot be read;
  - a line is 1023 bytes or more with its line feed, up to the end of the group of the service;
    - libpq stops reading at the first line of the next group, that line included, so a long line in a group before the service counts, and one after its group does not;
  - the group has a line without `=`, a line with the key `service`, a line with an empty key or a key with white space, or an LDAP lookup;
    - `sslmode = verify-full` is such a line: libpq takes the key with the trailing space for an unknown one and rejects the line;
  - the service is not in the files of the user and `PGSYSCONFDIR` is not set, since libpq has the directory of the system `pg_service.conf` compiled in.
- Any other line with a key that libpq does not know passes this check, and `psql` itself refuses it when it connects, so TLS is never dropped silently.
- Without an `sslmode` that requires TLS, `psql` with `run_on: local` and a TCP `host` sends the leg from the target without TLS; `pgx` with `prefer` tries TLS and goes on without it when the server has none.
  - Mandatory TLS needs `sslmode` `require`, `verify-ca` or `verify-full` with `client: pgx` or `run_on: target`.

##### psql connection and password

The connection string of `psql` holds `host`, `port`, an empty `hostaddr` and `dbname`, so `PGHOST`, `PGPORT`, `PGHOSTADDR`, `PGDATABASE` and the `host`, `port` or `hostaddr` of a `PGSERVICE` service on the side of `psql` do not change the server.

- An unset `user` comes from the `PGSERVICE` service of that side, else from its `PGUSER`; with none of them it is the name of the operating system user that runs `psql`.
  - That user is `run_as`, else the login user of the target, the user of mega-doub with `run_on: local`.
- `sslmode` comes from the service and `PGSSLMODE` of that side only where there is no check: with `run_on: local` and a TCP `host` the connection string holds the checked value.

With `password`, `psql` runs inside `sh` as the user of `psql`. The `sh` reads the password from the first line of its stdin and runs `psql` with it in `PGPASSWORD`.

- mega-doub never writes the password to a disk or to a command line. It overrides a `PGPASSWORD` of the environment of that side, and a `password` of a `PGSERVICE` service of that side wins over it.
- On Linux `/proc/<pid>/environ` is readable only by its user and root, so the password is as protected as a file with the mode `0600` of the user of `psql`; the commands that `psql` runs, such as `\!`, inherit it.
- The password must contain no line feed, no carriage return and no NUL byte.
- Without `password`, `sh` is not used: libpq of `psql` takes the password from `PGPASSWORD`, `PGPASSFILE` or `~/.pgpass` of that user, or the server asks for none, as with peer or trust.

##### sudo and its logs

With `run_as` on a target the login user needs a sudoers rule for the command of `psql` as `run_as` without a password. The first line of the stdin of `sh` is the password and the rest is every query.

- When sudo logs the input of commands, with `log_input` or `log_stdin` in its `Defaults` or the tag `LOG_INPUT:` in a rule, its I/O log on the disk of the target holds the password and the queries.
- The password is also in the environment of the `psql` that `sh` starts as a sub-command.
  - When sudo logs sub-commands (`log_subcmds`) or intercepts them (`intercept` in `Defaults` or the tag `INTERCEPT:`), it records every sub-command.
  - Its event in a log in the JSON format or on a log server then holds the environment of the sub-command with `PGPASSWORD=<password>`.
- Turn all of that off for the alias of the rules below with a line after the line of `Cmnd_Alias`, and drop the tags `LOG_INPUT:` and `INTERCEPT:` from the rule:

```text
Defaults!MEGA_DOUB_PSQL !log_input, !log_stdin, !log_subcmds, !intercept
```

- `!log_input` and `!log_stdin` keep the stdin, with the password, out of the I/O log, and `!log_subcmds` stops the log of the sub-commands, so no event holds their environment.
- `!intercept` stops sudo from intercepting the sub-commands: it would check `psql` against the rules, find none for it in the rule below and reject it, so `psql` would not start.
  - The denial is logged like any other, with the environment of sudo in a log in the JSON format or on a log server.

With `run_as` on a target with the local transport, which is the host of mega-doub itself, sudo is started by the process of mega-doub and inherits its whole environment, so a password from an `env:` reference is in it. `run_on: local` starts no sudo.

- sudo writes that environment as `submitenv` into every event of an allowed or a denied command that it logs in the JSON format, to a log file or syslog with `log_format` set to `json`, or to a log server (`log_servers`).
  - It also writes it into `log.json` of the I/O log of the command, which any of `log_stdin`, `log_ttyin`, `log_stdout`, `log_stderr` and `log_ttyout` turns on: `log_input` sets the first two, `log_output` the other three.
- The four options above do not change it, and sudo has no option that leaves `submitenv` out of an event. The log in the default format `sudo` and the event of the exit have no environment.
- So with such a target and such a log take the password not from `env:` but from `file:` or `vault:`, which mega-doub reads itself and never puts into the environment, or keep the allowed command out of these logs.
  - A `vault.token` from `env:` is in the environment, though.
- The lines below turn off the event and, with all five options that turn on an I/O log, its I/O log.
  - The rule must have none of the tags `LOG_INPUT:` and `LOG_OUTPUT:`, which set these options again after the `Defaults` lines:

```text
Defaults!MEGA_DOUB_PSQL !log_allowed, !log_stdin, !log_ttyin
Defaults!MEGA_DOUB_PSQL !log_stdout, !log_stderr, !log_ttyout
```

- sudo then writes no event of the allowed run and no I/O log of it; a denied command, such as one that the rule does not match, still logs the environment of sudo.
- With an `ssh` target sudo gets the environment of the ssh session of the target, not that of mega-doub, so none of this applies.
- When `visudo -c` reports an option of either line as unknown, that sudo has no such option, and the option is dropped from the line.

##### Sudoers rules of psql

Every `<…>` below takes the value in the form that mega-doub passes to sudo, not the raw value of its key. sudo compares the arguments of a command with the rule as they are, without normalizing them.

- `<bin_dir>` is the `bin_dir` of the freezer as a path without a trailing `/`, a repeated `/` and the components `.` and `..`, as `path.Join` writes it.
  - So `bin_dir: /usr/bin/` gives `/usr/bin/psql` and `bin_dir: /opt/pg/17//bin` gives `/opt/pg/17/bin/psql`.
- Write the path so in both rules: in the rule with `password` it is an argument, and a path in another form does not match.
- Without `password` the command is `psql` with any arguments. Without `bin_dir` the rule names the full path of `psql` that sudo finds in its `secure_path`:

```text
Cmnd_Alias MEGA_DOUB_PSQL = <bin_dir>/psql
<login> ALL=(<run_as>) NOPASSWD: MEGA_DOUB_PSQL
```

With `password` the command is `sh` with exactly these arguments, written on one line with the escapes of sudoers, and `psql` needs no rule of its own:

<!-- markdownlint-disable MD013 -->

```text
Cmnd_Alias MEGA_DOUB_PSQL = /usr/bin/sh -c IFS\= read -r p || exit 1; PGPASSWORD\=$p exec "$@" sh <bin_dir>/psql -X -w -A -t -q -v ON_ERROR_STOP\=1 host\='<host>' hostaddr\='' port\='<port>' user\='<db_user>' sslmode\='<sslmode>' dbname\='postgres' application_name\='mega-doub'
<login> ALL=(<run_as>) NOPASSWD: MEGA_DOUB_PSQL
```

<!-- markdownlint-enable MD013 -->

- `/usr/bin/sh` is the path of `sh` that sudo finds in its `secure_path`. Without `bin_dir` the argument after `sh` is just `psql`, which `sh` finds in the `PATH` that sudo gives it.
- `<host>` and `<port>` are those of the freezer, `/var/run/postgresql` and `5432` by default, `<port>` as a decimal number.
- `user\='<db_user>'` and `sslmode\='<sslmode>'` are there only when the fields `user` and `sslmode` are set; a field set to an empty string gives `user\=''`.

sudoers reads the path of a command and its arguments differently, so a value takes the escapes of its place.

- In the path of a command, such as `<bin_dir>/psql` of the rule without `password`, each space, `,`, `:`, `=` and `#` gets a backslash before it: `bin_dir: '/opt/pg 17/bin'` gives `/opt/pg\ 17/bin/psql`.
- sudoers takes no path of a command with a backslash, `*`, `?`, `[` or `]`: for the rule without `password` such a `bin_dir` must name another directory of the same `psql`, such as a symbolic link to it, `/opt/pg17/bin`.
- In the rule with `password` every value is in an argument and is written in two steps. First, as in the connection string, a single quote and a backslash of the value get a backslash before them.
- Then, for sudoers, each backslash of the result, those of the first step included, is written as `\\\\`.
  - Each space, `=`, `,`, `:`, `#`, `*`, `?`, `[` and `]` gets a backslash before it, so that sudoers keeps every space.
  - The host `/run/pg it's` is written as `host\='/run/pg\ it\\\\'s'`.
- `<bin_dir>` in an argument takes only the second step: `bin_dir: '/opt/pg 17/bin'` gives `/opt/pg\ 17/bin/psql` there too, and `bin_dir: '/opt/pg\17/bin'` gives `/opt/pg\\\\17/bin/psql`.
- sudoers reads a tab as a space in both rules, so a value with a tab cannot be written; for `bin_dir` take a symbolic link without it, as above.
- Each freezer with `run_as` on a target needs its own alias, with its own name in the lines of `Cmnd_Alias`, `Defaults` and `<login>`, such as `MEGA_DOUB_PSQL_MAIN` and `MEGA_DOUB_PSQL_ARCHIVE`.
  - One name twice makes `visudo -c` fail.

Either rule lets `<login>` run any SQL as the database role of `run_as` and, through the meta-commands of `psql` such as `\!`, `\o |` and `\copy … program`, any command of the operating system as `run_as`, since `psql` reads its commands from the stdin that `<login>` writes.

- So each rule equals a shell as `run_as`; with `run_as: postgres` that is the owner of the cluster and a superuser of the database.
- A dedicated operating system user for `run_as` is safer: its database role with the same name needs only the peer line in `pg_hba.conf` and the grant below.
- The role name is an identifier in double quotes with a `"` inside it doubled; the quotes keep the case and the characters of the name, so `pg-backup` gives `TO "pg-backup"`.

```sql
GRANT EXECUTE ON FUNCTION pg_backup_start(text, boolean), pg_backup_stop(boolean)
  TO "<run_as>";
```

#### mongo-fsynclock

The provider `mongo-fsynclock` locks the writes of one MongoDB server with `fsyncLock` for the freeze and releases the lock with `fsyncUnlock` on the thaw. It goes into `hooks.freeze` of a source of any type, such as `files`, and takes the [connection fields](#mongodb-connection-fields) of one server.

- These are problems of the validation: `replica_set`, more than one entry in `hosts`, `read_preference`, `mongodb+srv`, `loadBalanced=true` and `directConnection=false`; also a literal `uri` of more than one server.
- A `uri` from a secret reference such as `env:` is checked only when the provider opens the server: `config validate` passes it, and the freeze fails if it names more than one server.
- The locked server is the one whose files the source copies; it can be a secondary.
- The server must be MongoDB 7.0.2 or newer: 7.0.0 and 7.0.1 ignore `forBackup`.
- The role `hostManager` (actions `fsync` and `unlock`) is enough; `inprog` is not needed.
- Writes to the server wait for the whole copy. Freeze a dedicated server or a secondary kept for copies, not the working primary.

`Freeze` takes `fsyncLock` with the flag `forBackup` and waits for writing transactions for at most 90 seconds; after that it fails.

The lock must be the only one on the server: another `fsyncLock`, including one of a second source of the same run, makes `Freeze` fail with an error.

The server keeps the lock after the connection is lost and after mega-doub dies, and a restart of `mongod` releases it. So the freeze marker, written before `Freeze`, and the next run release it with one `fsyncUnlock` when the server shows the lock.

- Do not take `fsyncLock` on the server by hand while a marker exists.
- The server does not store the owner of the lock: a recovery that releases a lock releases one lock of the server, possibly a foreign one. This is why the lock must be the only one.

The recovery acts only when the outcome of the lock is unknown:

- a new process finds the marker of an earlier one;
- the reply to `fsyncLock` is lost, or is an error other than `LockTimeout` (code 24) and a refusal of rights;
- the reply to `fsyncUnlock` is lost or is an error.

After the reply `LockTimeout` or a refusal of rights to `fsyncLock` and after a release that succeeded, the outcome is known: the recovery sends nothing and the marker is removed. Otherwise the recovery connects to the server and asks `currentOp`:

- The connection or `currentOp` fails: the recovery ends with an error, the marker stays and the next run repeats the recovery.
- The server shows the lock: the recovery sends one `fsyncUnlock`.
  - The release succeeds, or the server replies that it is not locked: the marker is removed.
  - The release fails otherwise: the recovery ends with an error, the marker stays and the next run repeats the recovery.
- The server shows no lock and the reply to `fsyncLock` of this very process was lost: the recovery ends with an error and sends nothing, the marker stays.
  - The request may still reach the server later; the next run checks again and releases the lock if it arrived.
- The server shows no lock in every other case: the recovery sends nothing, ends successfully and the marker is removed.
  - Such cases are the next run after a killed `fsyncLock`, a waiting `fsyncLock` that timed out, or an error reply to `fsyncLock`.

If the recovery fails again and again, check the server, release the lock with `fsyncUnlock` or by a restart of `mongod`, and the next run removes the marker.

#### mysql-ftwrl

The provider `mysql-ftwrl` in `hooks.freeze` of a source holds the global read lock (`FLUSH TABLES WITH READ LOCK`, FTWRL) of a MySQL or MariaDB server between `Freeze` and `Thaw` in one database session. The connection fields are those of [MySQL connection fields](#mysql-connection-fields).

```yaml
hooks:
  freeze:
    provider: mysql-ftwrl
    flavor: mysql
```

The field `client` selects how the session is made; any other value is an error:

- `mysql`, the default: the program `mysql` or `mariadb` runs at the place of `run_on`, under `run_as` when it is set, and one session goes through its stdin.
- `driver`: the Go MySQL driver of mega-doub, see [client and tunnel](#mysql-client-and-tunnel). `run_on` does not change its path: it always dials the server through the transport of the target.

`flavor` is `mysql` or `mariadb`, the family of the server; any other value is the configuration problem `flavor: must be one of mysql, mariadb`.

- With `client: mysql`, also when `client` is not set, it is required and selects the program: `<bin_dir>/mysql` or `<bin_dir>/mariadb`, without `bin_dir` just the name.
- With `client: driver` it is optional. When it is set, the family that `VERSION()` reports is compared with it, and a mismatch fails `Freeze` with both families and the version.
- With `flavor: mysql` and a `mysql` that is the client of MariaDB, such as a link to `mariadb`, a session with a password or `defaults_file` fails on the unknown option `--no-login-paths` before the check of the family.

`lock_wait_timeout` sets that variable of the session: from `1s` to `1h` in whole seconds, `60s` by default. The server applies it to each stage of FTWRL, so the whole wait for the lock can last several times longer.

While FTWRL waits for long queries, the server delays all writes. MySQL also delays reads of the tables used by those queries, and after a failed FTWRL it goes on delaying them until those queries end.

The user needs `RELOAD` and `REPLICATION CLIENT` on MySQL, or `RELOAD` and `BINLOG MONITOR` on MariaDB.

With a password the command of `client: mysql` is `sh` with a one-line script that reads the first line of stdin and gives the program `[client] password=…` as `--defaults-file=/dev/fd/3`, so the password never gets into the command line.

The arguments of the session keep the option files of the user from hiding a failed statement or changing the delimiter and the escaping of the output: `--skip-force`, `--skip-reconnect`, `--skip-raw` and `--delimiter=;`.

Options in an option file that the program reads and that change its output, such as `verbose`, `silent` or `column-type-info`, break the answers of the session, so `Freeze` fails.

The log has the record `mysql server` once per session and a record `mysql output` for every line of the stderr of the program or of the driver.

##### Coordinates of the binary log

On a successful thaw the provider writes `binlog_status.yaml` in the directory of the source. With the binary log on, it holds the coordinates and the GTID set when it is not empty:

```text
binlog: 'on'
file: mysql-bin.000003
position: 157
gtid: 3e11fa47-71ca-11e1-9e33-c80aa9429562:1-5
```

With the binary log off, the file has only the state `binlog: 'off'`. A failed thaw leaves no `binlog_status.yaml`, even one that the work of the window has put in the directory.

##### Files under the lock

**`mysql-ftwrl` does not make a file copy of a running InnoDB consistent.** The lock stops writes of the clients, but the server still flushes its files in the background. A copy of a live data directory with `files` may not start: with MariaDB 11.8 this happened after heavy writes.

Take a snapshot of the file system in the window, or use `xtrabackup` and `mariadb-backup`.

In the data directory of a running server a changed file may stay old in the revision. `backup` compares the size and mtime of a file with their record in the previous revision.

If the size is the same and the mtime, in whole seconds, differs by at most one, the file is not read and the new revision keeps the old content. A file with an mtime at least two whole seconds later than the recorded one is read by the next `backup`.

##### End of the lock

- The server releases the lock when the session closes, when the process exits and on `KILL`, so there is no marker and no recovery step.
- After `SIGKILL` of `mega-doub` the server drops the lock by itself: nothing has to be done for the lock. About the `rsync` of the killed run see [Files source](#files-source).
- A connection that breaks without closing (the provider host is lost, the network is cut) keeps the lock until the server notices the break.
  - This takes no longer than `wait_timeout` of the session, 31536000 s, about a year. The operator releases the lock earlier with `KILL` of the session of the provider user.
- If the session is lost before the thaw, the run fails with `phase: thaw` and the message `global read lock was lost before thaw`, and `binlog_status.yaml` is not written.
- When `max_freeze` ends the window, the lock is released and the source fails.
  - If `Thaw` succeeds and the revision is created, `backup` exits with `1` and the revision holds `binlog_status.yaml`, but do not take the files next to it as a complete copy of this window.
  - A failed `Thaw` leaves no `binlog_status.yaml`. A failure of the storage gives the exit code `3`.

A cancel of the run while the session still waits for FTWRL differs by the server:

- MySQL may keep the wait of the session until `lock_wait_timeout` or until the blocking query ends, even after the program is stopped or the connection of the driver is closed, and goes on delaying writes.
- MariaDB ends the wait when the client goes away.
- `max_freeze` does not stop this wait: its timer starts only after the freeze returns.
- The program itself is stopped or gets the end of stdin, depending on the form of the command and on the transport.
- Under `run_as` with a password, and through `ssh`, the program may stay until the answer of the server.

On an `ssh` target `client: mysql` with `run_on: target` holds one service session of the ssh connection for the whole freeze, and the target gets one more for it, see [ssh targets](#ssh-targets).

It takes no data session, so the dumps of the target do not wait for the thaw to get one. `client: driver` and `run_on: local` hold no session.

##### Sudoers rules of mysql

`run_as` works only with `run_on: target`. The command has one of two forms, and the rule allows exactly the arguments of the form in use.

`<bin_dir>`, `<host>`, `<port>` and `<user>` take the form in which mega-doub passes them, as in [Sudoers rules of psql](#sudoers-rules-of-psql).

The arguments, in this order:

- `--defaults-file=…`: `/dev/fd/3` with a password; `<defaults_file>` without a password when `defaults_file` is set; absent otherwise.
- `--no-login-paths`: only for `mysql`, and only with a password or `defaults_file`.
- The address. For a socket, a `host` that starts with `/`: `--socket=<host> --host=localhost --port=<port> --protocol=SOCKET`. For TCP: `--protocol=TCP --host=<host> --port=<port>`.
- `--user=<user>` when `user` is set.
- The arguments of the session, listed below.

The arguments of the session:

```text
--batch --skip-column-names --skip-safe-updates --skip-vertical
--skip-auto-vertical-output --skip-html --skip-xml --skip-table --skip-show-warnings
--column-names --unbuffered --skip-force --skip-reconnect --skip-raw --delimiter=;
--default-character-set=utf8mb4
```

In an argument of a rule each `=`, `,`, `:`, `#`, `*`, `?`, `[` and `]` gets a backslash before it, and each backslash is written as `\\\\`: sudoers and its match of the arguments as a pattern each take one level of the escapes.

A space inside a value gets a backslash too, as in [Sudoers rules of psql](#sudoers-rules-of-psql).

The examples are for `bin_dir: /usr/bin`, `flavor: mysql`, the socket `/var/run/mysqld/mysqld.sock`, port `3306` and `user: backup`.

Without a password and without `defaults_file` sudo starts the program directly:

<!-- jscpd:ignore-start -->
<!-- markdownlint-disable MD013 -->

```text
Cmnd_Alias MEGA_DOUB_MYSQL = /usr/bin/mysql --socket\=/var/run/mysqld/mysqld.sock --host\=localhost --port\=3306 --protocol\=SOCKET --user\=backup --batch --skip-column-names --skip-safe-updates --skip-vertical --skip-auto-vertical-output --skip-html --skip-xml --skip-table --skip-show-warnings --column-names --unbuffered --skip-force --skip-reconnect --skip-raw --delimiter\=; --default-character-set\=utf8mb4
<login> ALL=(<run_as>) NOPASSWD: MEGA_DOUB_MYSQL
```

<!-- markdownlint-enable MD013 -->

With a password the command is `sh` with the script as one argument, then `sh`, `<defaults_file>` or an empty argument, the program and its arguments; the program needs no rule of its own. In the example `defaults_file` is not set, so the empty argument is written as a backslash and a space after the second `sh`:

<!-- markdownlint-disable MD013 -->

```text
Cmnd_Alias MEGA_DOUB_MYSQL = /usr/bin/sh -c set +avx; unset p f; IFS\= read -r p || exit 1; f\=$1; shift; if \[ -n "$f" \] && { \[ ! -f "$f" \] || \[ ! -r "$f" \]; }; then printf 'defaults_file is not readable\: %s\\\\n' "$f" >&2; exit 1; fi; exec 4<&0; { if \[ -n "$f" \]; then printf '!include %s\\\\n' "$f"; fi; printf '\[client\]\\\\npassword\=%s\\\\n' "$p"; } | { exec 3<&0 0<&4 4<&-; exec "$@"; } sh\  /usr/bin/mysql --defaults-file\=/dev/fd/3 --no-login-paths --socket\=/var/run/mysqld/mysqld.sock --host\=localhost --port\=3306 --protocol\=SOCKET --user\=backup --batch --skip-column-names --skip-safe-updates --skip-vertical --skip-auto-vertical-output --skip-html --skip-xml --skip-table --skip-show-warnings --column-names --unbuffered --skip-force --skip-reconnect --skip-raw --delimiter\=; --default-character-set\=utf8mb4
<login> ALL=(<run_as>) NOPASSWD: MEGA_DOUB_MYSQL
```

<!-- markdownlint-enable MD013 -->
<!-- jscpd:ignore-end -->

- `/usr/bin/sh` is the path of `sh` that sudo finds in its `secure_path`.
- With `defaults_file` its path stands in place of that backslash and space, for example `sh /etc/mysql/backup.cnf /usr/bin/mysql`.
- Check a rule as root with `sudo -l -U <login> -u <run_as>` followed by the command and all its arguments: a rule that matches gives the exit code `0` and prints the command.
  - Without the command `sudo -l` only lists the rules and does not match them.
- With a password add the `Defaults!` line of [run_as and sudoers of MySQL](#mysql-run_as-and-sudoers): without it the I/O log of sudo can hold the password.
- For `mariadb` the program is `/usr/bin/mariadb` and `--no-login-paths` is absent.

Either rule lets `<login>` run any SQL as the database user of the freezer and, through the commands of the client such as `system` and `\!`, any command of the operating system as `run_as`, since the program reads its commands from the stdin that `<login>` writes.

- So each rule equals a shell as `run_as`; choose a dedicated operating system user with the minimal rights.

### Records of the hooks

The field `source` is left out for a target.

- `level=INFO msg="hook output"` with `target`, `source`, `phase`, `stream` and `line` for every line of the output that is not a command;
- `level=WARN msg="hook warning"` with `target`, `source`, `phase` and `text`;
- `level=WARN msg="hook failed"` with `target`, `source`, `phase`, `attempt` and `error` before a retry, `level=ERROR` after the last attempt, none for a `post` after a stop of `backup`;
- `level=INFO msg="freezer frozen"` with `target`, `source` and `provider`;
- `level=INFO msg="freezer thawed"` with `target`, `source`, `provider` and `freeze_ms`, the whole milliseconds from the end of `Freeze` to the start of `Thaw`;
- `level=ERROR msg="freezer failed"` with `target`, `source`, `provider`, `phase`, `freeze` or `thaw`, and `error`, the masked reason without its prefix;
  - It is not written when the context of the work is canceled and the error of the freezer is `context.Canceled`; other errors are still written.
- `level=INFO msg="freeze window"` with `target`, `source` and `freeze_ms`;
- `level=ERROR msg="freeze window exceeded"` with `target`, `source`, `freeze_ms` and `max_freeze`;
- `level=ERROR msg="lease renewal failed"` with `target`, `source` and `error`;
- `level=WARN msg="marker recovered"` with `target`, `source` and `marker`, the path of the marker;
- `level=ERROR msg="marker recovery failed"` with `target`, `source`, `marker` and `error`, or with `error` only for a directory of the markers that can not be read.
- `level=INFO msg="freezer recovered"` with `target`, `source`, `provider` and `marker_age_ms`, the whole milliseconds from `written` of the freeze marker, not less than 0.
- `level=ERROR msg="freezer recovery failed"` with `target`, `source`, `provider`, the provider of the marker and empty when the marker can not be read, and `error` with the secrets masked.
  - A directory of the freeze markers that can not be read gives `error` only and ends the recovery with the code `3` before the markers of the hooks.
  - No record is written after the cancellation of the run when the error is `context.Canceled`.

## Storage

`mega-doub init` initializes the storage of `storage.url` as `duplicacy init` does without flags. A storage without a config gets a config encrypted with `storage.password` with the default chunk sizes of duplicacy and the subdirectories `chunks` and `snapshots`, and the run logs `level=INFO msg="storage initialized"`.

A storage that has a config is only opened with the password and stays as it is, and the run logs `level=INFO msg="storage already initialized"`, so a repeated `init` changes nothing. Both records have the fields `instance` and `storage`, the URL of the storage without the password of its user information, and the exit code is `0`.

duplicacy requires a storage password of at least 8 bytes when it creates the config.

Without `--dry-run`, `init` logs `level=INFO msg="secrets resolved"` and `level=INFO msg=command`, prints nothing to stdout, takes the run lock, see [Output](#output), and opens the storage with `storage.threads` threads.

`init` does not create or change `global.copy_dir`, while `global.state_dir` gets the file `lock` and the subdirectory `duplicacy` with the settings of duplicacy.

With `--dry-run` it logs `command`, prints the configuration, logs `dry run, nothing to do` and touches neither the lock, nor `global.state_dir`, nor the storage, see [Output](#output).

Every attempt of `init`, `backup`, `prune` and of the commands that read the storage to open it that fails with a transient error, such as a refused connection, is logged as `level=WARN msg="storage request failed"` with the fields `operation`, `storage init <storage.name>`, `attempt` and `error`, and is retried on the schedule of `global.retry`.

A failure of the opening – a wrong password, a config that cannot be read, a permanent error of the storage or the retries running out – is logged as `level=ERROR msg="storage operation failed"` with the fields `operation`, `init` for `init` and `open` for the other commands, `id` and `error`.

The field `id` is the log ID of duplicacy when the error comes from duplicacy, and `error` is the full error with its cause and the values of the secrets replaced with `***`. The exit code is `3`.

A signal or `global.timeout` during the opening stops the wait between the attempts at once, but an attempt that is already running is not interrupted: the run waits for it to return, then exits with `4` and the record `interrupted` or `timed out` instead of `storage operation failed`.

A run that takes the run lock holds it meanwhile, so a storage that has accepted the connection and does not answer may delay the exit.

The limits of `duplicacy init` stay: the first initialization of a shared storage must be made once and from one host, and a backend that answers an error with a missing config gets its config overwritten, which makes the old content unreadable: S3 and S3C on the statuses 403 and 404, Azure on an error with 404 in its text, and Storj on any error. A run whose attempt writes the config and then fails with a transient error before the write is confirmed, such as a lost response of the upload or a dropped connection while a subdirectory is created, finds the config at its next attempt, creates the missing subdirectories and logs `storage already initialized`. A run that stops after the config is written and before the subdirectories are created – by a signal, `global.timeout`, the retries running out or a permanent error – leaves the config without them, and a later `init` finds the config and does not create them, as `duplicacy init` does not: they have to be created by hand.

`mega-doub backup` and `mega-doub prune` need an initialized storage: run `init` once, then `backup`. Without `--dry-run` each of them:

- logs `level=INFO msg="secrets resolved"` and `level=INFO msg=command` and prints nothing to stdout;
- takes the run lock, see [Output](#output), and opens the storage without initializing it, with the larger of `storage.threads` and, when the run prunes, `prune.threads` threads;
- puts the file `lock` and the subdirectory `duplicacy` into `global.state_dir`, as `init` does, and `backup` also the markers of the hooks, see [Markers](#markers);
  - `backup` also puts there the freeze markers of a freezer that is a `Recoverer`, see [Freeze](#freeze), all in `<state_dir>/hooks`;
  - `backup` also keeps there the lock files of the sources that `rsync` copies, in `<state_dir>/rsync-lock`, see [Files source](#files-source);
- needs `global.state_dir` and `global.copy_dir` that do not overlap a local storage, see [Configuration](#configuration).

A storage without a config stays without one: the run logs `level=ERROR msg="storage is not initialized"` with the fields `instance`, `storage`, the URL as in the records of `init`, and `hint`, `run 'mega-doub init' first`, and exits with `3`; duplicacy may still create the empty directory of a local storage.

With `--dry-run` both log `command`, print the configuration, log `dry run, nothing to do` and touch neither the lock, nor `global.state_dir`, nor `global.copy_dir`, nor the storage.

`backup` works under the run lock in this order:

1. The freezes, then the post hooks of the markers of earlier runs are released and run, see [Freeze](#freeze), [Markers](#markers).
2. With targets the storage is opened and the session of mega-doub is closed at once, but a backend connection, such as SFTP, may stay open to the end of the run; a failed opening stops the run before the collection.
3. With targets their data is collected, see [Collection](#collection).
4. The `.part` files are removed from the copy directory, also those that the sources of this run have left.
5. The storage is opened, with targets for the second time, the copy directory is backed up and, with `prune.enabled`, the storage is pruned.
6. With a new revision the checks of the section `check` run in the same session, see [Checks of backup](#checks-of-backup).

At the end of step 1 `backup` stops if `rsync` of a killed run still works, else it removes the key directories of killed runs, see [Files source](#files-source).

A missing `global.copy_dir` and its parents get `0700` in step 1, an existing one keeps its mode.

The creation and the removal are the preparation of `global.copy_dir`. The removal takes every entry of the directory and its subdirectories whose name ends with `.part` in this letter case, an incomplete file of a source, unless it is a directory; the other entries stay.

The links inside the directory are not followed: a link with such a name is removed itself and its target stays, and a directory with such a name stays, while `global.copy_dir` itself may be a link to a directory, which duplicacy follows too.

The preparation removes files only in the directory that `global.copy_dir` is or links to, never through a link inside it, so a link right in that directory with an absolute target outside it, which duplicacy follows, keeps the `.part` files of its target, and they go into the revision.

When anything is removed, the run logs `level=INFO msg="partial files removed"` with the field `count`, also before a failure or a stop of the preparation.

Then it backs up the copy directory with `storage.threads` threads and the tag `storage.tag` as a new revision of `storage.snapshot_id` and logs `level=INFO msg="backup completed"` with the fields `instance`, `storage`, `snapshot_id`, `revision`, `files`, `bytes`, `new_chunks`, `new_bytes`, `uploaded_bytes`, `skipped` and `duration`, such as `1.5s`; a copy directory without files is a failure.

With `prune.enabled` the backup is followed by a prune.

`prune` prunes the revisions of `storage.snapshot_id` by `prune.keep` with `prune.threads` threads and `prune.exclusive` and logs `level=INFO msg="prune completed"` with the fields `instance`, `storage`, `snapshot_id`, `nothing_to_delete`, `deleted`, `fossilized`, `resurrected` and `failed`, the chunks that the prune has changed, and `duration`.

A failure of the preparation or of the backup is logged as `level=ERROR msg="storage operation failed"` with `operation=backup`, a failure of the prune with `operation=prune`, and the exit code is `3`; a failure of the backup or of the prune has the fields `id` and `error` as above, while a failure of the preparation has no field `id` and its `error` is the text of the file system error with the prefix `prepare copy directory:` and a space, in which the values of secrets are not replaced; when the backup succeeds and its prune fails, the record `backup completed` stays. A signal or `global.timeout` stops the preparation before its next entry and a backup or a prune at the next check of duplicacy with the exit code `4` and without `storage operation failed`; a backup or a prune that completes after them logs its record and exits with `4`, and a backup then does not start its prune.

## Checks and restore

`list`, `check`, `repair`, `restore` and `verify` read the storage of `storage.url`. They need an initialized storage: without its config the command logs `level=ERROR msg="storage is not initialized"` with the fields `instance`, `storage` and `hint` and exits with `3`.

- They resolve only the secrets of `storage.*` and `vault.*`, so a secret of a target or of a source, such as a `vault:` reference to an unreachable Vault, does not matter to them.
- `list`, `check`, `verify` and `restore` take no run lock and work next to a running `backup`; `repair` takes the run lock as `prune` does, see [Output](#output).
- `global.timeout` limits `list`, `check`, `repair` and `verify`, while `restore` has no limit: only a signal stops it, and the exit code is `4`.
- A revision that does not exist is the record `revision not found` with the exit code `2`; a failure of the storage is `storage operation failed` with `3`.
  - Both records have the fields `operation` and `error`, and `id` only when the error comes from duplicacy: `list --revision N` of a missing revision has no `id`.
- A transient error of the storage in a short read of a list or of metadata is retried on the schedule of `global.retry`; a whole check or restore is never repeated.
- `--dry-run` resolves the secrets, logs `command`, prints the configuration, logs `dry run, nothing to do` and exits with `0`; the storage is not opened.
- `list`, `check`, `verify` and `restore` never change the stored data: the config, the chunks, the fossils and the files of the revisions stay as they are.
  - Opening the storage may create empty service directories, including a missing local root.

### list

```text
mega-doub list [--revision N [--files]]
```

`mega-doub list` writes a table to stdout: a header line and one line per row, with the columns separated by two spaces. The log records go to stderr.

- Without flags it lists the revisions of `storage.snapshot_id` in the columns `REVISION TIME TAG FILES BYTES`.
  - The time is RFC 3339 in the local zone; an empty tag and a zero count of files or bytes are shown as `-`.
- `--revision N` lists only the revision `N` in the same columns, and `--revision 0` is the same as no flag.
- `--revision N --files` lists the entries of the revision in the columns `MODE SIZE TIME PATH`; `--files` without a positive revision is an invocation error.
  - `MODE` is written like `-rw-r--r--`, with `d` for a directory and `L` for a link; `SIZE` is in bytes and `TIME` is RFC 3339 in the local zone.
  - `PATH` is relative to `global.copy_dir`, as the patterns of `restore` expect it, and a directory ends with `/`. The entries are read with one thread.
- A cell with a control character, such as a tab in a tag or a path, or with bytes that are not UTF-8 is printed as a quoted string, so every row stays on one line.
- No revisions without `--revision` is `level=ERROR msg="no revisions"` with the fields `instance`, `storage` and `snapshot_id`, the exit code `3` and an empty stdout.
- A failed write of the table is `level=ERROR msg="output write failed"` with the field `error` and the exit code `2`; a part of the table may be written.
  - A write that is blocked cannot be interrupted by a signal, and a closed pipe may end the process with `SIGPIPE`.

### check and repair

```text
mega-doub check [--revision N|A-B]... [--all] [--id SNAPSHOT_ID] [--files] [--chunks]
  [--fossils] [--stats] [--tabular] [--persist] [--threads N]
mega-doub repair [--resurrect] [--rewrite] [flags of check]
```

`mega-doub check` checks the revisions that it selects and leaves stdout empty; `repair` takes the same flags and, after the check, repairs what it can.

#### Selection

- Without `--revision` and `--all` the command takes all revisions of `storage.snapshot_id`; `--id` takes another `snapshot_id` of the storage.
- `--revision` is repeatable, and each occurrence is a number from `1` or an ascending range `A-B` of at most 65536 revisions, such as `--revision 2 --revision 4-6`.
- `--all` takes every `snapshot_id` of the storage with all its revisions or with the ones of `--revision`; it cannot be used with `--id`.
  - A revision of `--revision` that one of them lacks is `revision not found` with the exit code `2`.
- `--stats` and `--tabular` cover all `snapshot_id` values and all revisions, so they take neither `--revision` nor `--id`.
  - `--tabular` wins over `--stats`.
  - The statistics are in the field `text` of the records `level=INFO msg=duplicacy` with `id=SNAPSHOT_CHECK`, and a higher log level hides them.
  - `--tabular` puts the whole table into one record with escaped line breaks.
  - With `--files` the counts and sizes of unique chunks are unreliable: the values of a revision are zero and the totals may overstate the uniqueness.

#### Depth

- Without `--files` and `--chunks` the check looks only at the metadata and tells whether every chunk exists; no data is downloaded.
- `--chunks` downloads and verifies every chunk once. The chunks that the cache `verified_chunks` of `global.state_dir` already holds are skipped, and the new successes are added to it.
  - On `arm64` a chunk that an old official Duplicacy such as 3.0.1 wrote with a wrong erasure coding hash passes with a warning, but every check reads it again until `repair --chunks --rewrite` rewrites it.
- `--files` restores every file of every selected revision in memory and wins over `--chunks`.
- A manual `--chunks` or `--files` needs no consent flag and does not depend on the schedule of the checks of `backup`.
- `--fossils` looks for a missing chunk among the fossils and does not bring them back.
- `--persist` goes on after a chunk or a file that fails, if it can, and reports the damage at the end; it promises neither a result nor the end of the check.
- `--threads` is the number of threads, `check.threads` by default.

#### Records of check and repair

- `level=INFO msg="check completed"` has the fields `check_level` (`presence`, `chunks` or `files`), `revisions`, `missing_chunks`, `corrupted_chunks`, `empty_chunks`, `corrupted_files` and `duration_ms`.
  - The exit code is `0`.
  - The same result without damage but with no revision to check is a success too.
- Damage that the check has found is `level=ERROR msg="check failed"` with the same fields and `error`, and the exit code is `6`; the counts may be partial, and a zero may mean that no value was reported.
  - Missing, corrupted and empty chunks are counted once per chunk, corrupted files once per revision: a file damaged in two revisions counts twice.
- A storage error without a result is `storage operation failed` and the exit code `3`, even if the check has seen damage before the error; no counters are logged then.
- An unknown `snapshot_id` is the exit code `3`, and a revision that does not exist is `2`. A signal or a timeout gives `4` and keeps a result that is already logged.
- Incompatible flags are rejected before the configuration is read, also with `--dry-run`: `level=ERROR msg="invalid invocation"` with the fields `error` and `hint` and the exit code `2`.
  - The combinations are `--all` with `--id`, `--stats` or `--tabular` with `--revision` or `--id`, `--resurrect` with `--files` and `--rewrite` without `--files` and `--chunks`.
- The record `command` has the fields `all`, `snapshot_id` for one ID, `revisions` (sorted, unique, empty for all), `files`, `chunks`, `fossils`, `stats`, `tabular`, `persist` and `threads`.
  - `repair` adds `resurrect` and `rewrite`.
  - With both `--files` and `--chunks`, both fields stay `true`.

#### Paths of the state

- Before a local storage is opened, `check` and `repair` look for symbolic links in `global.state_dir` and in the cache that lead into the storage.
  - An overlap or a path that cannot be resolved is the exit code `3` before the run lock and the session; the paths must stay stable during the run.
  - `--dry-run` does not run this check.

#### repair

- `mega-doub repair` requires `--resurrect`, `--rewrite` or both; without them it is `--resurrect or --rewrite is required` and the exit code `2`.
- `--resurrect` turns the fossils that revisions reference back into chunks, implies `--fossils` and cannot be used with `--files`.
- `--rewrite` rewrites chunks that erasure coding has recovered and requires `--chunks` or `--files`; both repairs together need `--chunks` and no `--files`.
- `repair` takes the run lock of `prune`: when another run holds it, the command logs `another run is in progress` and exits with `3` at once, without waiting.
- After the session is open and before the first repair, `repair` logs `level=WARN msg="repair may modify storage"` with the instance, the URL of the storage without secrets, the selection and the flags of the repair.
  - `--dry-run` shows the configuration, opens no session, takes no lock and logs no warning.
- `level=INFO msg="repair completed"` has the fields `resurrected`, `rewritten` and `duration_ms`.
- `level=ERROR msg="repair failed"` has the fields `check_level`, the counters of the damage as in `check failed`, `resurrected`, `rewritten` and `error`.
  - The damage that is left after the repair is the exit code `6`; the other errors of the storage are `3`.

### restore

```text
mega-doub restore --revision N [--dir DIR] [--overwrite] [--delete] [--ignore-owner]
  [--hash] [--persist] [--threads N] [-- PATTERN...]
```

`mega-doub restore` writes the files of the revision `N` of `storage.snapshot_id` into a directory. Without `--revision` it is `--revision is required` and the exit code `2`.

#### Directory

- Without `--dir` the directory is `<global.restore_dir>/<revision>`. A relative `--dir` is made absolute from the current directory, and the record `command` holds the absolute path.
  - A missing directory is created with its parents and the mode `0700`.
  - A current directory that is not available is `restore refused` with the exit code `2`, also with `--dry-run`.
- A directory that has entries is refused without `--overwrite` before the files are restored: `level=ERROR msg="restore refused"` and the exit code `2`.
  - With `--persist` the lists of the files are downloaded before this check, and a failure to download them is `storage operation failed` with `3`.
- The command also refuses a directory that is equal to `global.copy_dir`, `global.state_dir` or the directory of a local storage, is inside one of them or holds one of them.
  - The paths are compared as written, after cleaning: symbolic links, also the directory itself or its parents, are not resolved, and duplicacy follows the links inside the directory.
  - This refusal is `restore refused` with the exit code `2` and comes before anything is written.
  - `--dry-run` does not check the directory, since it opens no storage.
- A `.duplicacy` directory that the restore has created in the directory is removed at the end when it is empty; one that existed before stays.

#### Patterns

- Patterns come after `--` and have the syntax of the filters of duplicacy: `+` includes, `-` excludes, a bare path includes, `i:` and `e:` are regular expressions, and `@<file>` reads patterns from a file.
- A leading `--` or `++` of a pattern is cut to one sign. A pattern before `--` is an invocation error: `pattern ... must follow --`.
- The paths are the ones of `list --files`. With only including patterns, a path that none of them matches is excluded.
- A symbolic link inside a directory that the target lacks needs that directory selected too, such as `+sub/` with `+sub/link`; otherwise the restore fails with `3`.
- Patterns without a filter, such as only empty lines and comments, are an error, since they would restore the whole revision.
- Without patterns the whole revision is restored.
  - A revision whose regular files are all empty makes duplicacy fail with the exit code `3`; patterns that select none of these files restore nothing.

#### Files

- Without `--hash` a regular file that has the size of the revision and a modification time within one second of it is taken as unchanged and skipped without reading.
  - With `--hash` an existing file is read and skipped only when its hash equals that of the revision; otherwise it is rewritten and the chunks that it already has are reused.
  - An empty file of the same time is skipped in both modes. Directories and symbolic links are not skipped, and their metadata is restored.
- `--overwrite` allows a directory that has entries and rewrites the files that differ from the revision; extra files stay.
- `--delete` removes the entries of the directory that the revision lacks, after the files are restored. An entry that cannot be removed, such as a directory that is not empty, stays without an error.
  - `--delete` with patterns is `--delete cannot be used with patterns`, and with `--persist` it is an invocation error; both give the exit code `2`.
- `--ignore-owner` does not set the user and the group of the revision on the restored entries; without it they are set.
- `--threads` is the number of download threads, `storage.threads` by default.

#### --persist and errors

- `--persist` goes on after a file with a broken or missing chunk or a wrong hash, counts it in `failed_files` and restores the other files; such a file stays in the directory as far as it is written.
  - With `--persist` the lists of the files of the revision are checked before the directory is changed, and a chunk of them that cannot be downloaded fails the command without a result.
- Without `--persist` the first broken chunk ends the restore with `storage operation failed` and the exit code `3`, without the counts of the files.
- Any other failure ends the restore with and without `--persist` as `storage operation failed` with `3`.
  - Such are a failure to create a file, a directory or a symbolic link, to open a file for writing or to write it, to remove or rename the old file, or to set the owner, the mode or the time.
  - A failure to open an existing file for reading, such as with `--hash`, is not such a failure: the restore goes on.
  - The entries that are restored before the failure stay, the one that fails may stay partly written, and none of the later ones is restored.
- A cancellation stops before the next file, not within one; the files that are already written stay.
- A repeated run into the same directory is refused without `--overwrite` once the directory has entries; a run that has written nothing, such as with patterns that match no file, leaves it empty.

#### Records of restore

- `level=INFO msg="restore completed"` and `level=ERROR msg="restore failed"` have the fields `revision`, `dir`, `files`, `bytes`, `failed_files` and `duration_ms`; `restore failed` also has `error`.
  - `files` and `bytes` count the regular files that the restore has written, not the skipped ones; `failed_files` counts the files that `--persist` went on after.
- The exit codes are `0` for `restore completed`, `2` for an invocation, `restore refused` and a missing revision, `3` for the storage, `4` for a signal, also one after the result, and `6` for files that are not restored.
- `--dry-run` writes the record `command` with the fields of the request and the absolute `dir`, prints the configuration, logs `dry run, nothing to do` and restores nothing.
- The progress bar follows `global.progress` and `--no-progress`, see [Output](#output).

### verify

```text
mega-doub verify [--revision N] [--bytes BUDGET] [--report PATH]
```

`mega-doub verify` checks that the storage restores. It restores a part of a revision, compares it with the metadata and checks the artifacts, see [Artifact checks](#artifact-checks).

- `--revision` is the revision to check, the latest one by default.
- The restore goes into `<global.restore_dir>/.verify-<random>`, created under the real path of `global.restore_dir`, where links and `..` are resolved.
  - The directory is removed after success, failure, cancellation and an error; after `SIGKILL` or the OOM killer it stays and has to be removed by hand.

#### Budget

- `--bytes` is the budget for the volume of the restored files: a size such as `256M`, a share of the volume of the revision such as `5%` or `-1` for the whole revision. The default is `check.test_restore_bytes`.
  - A share has at most two decimals, such as `0.25%`.
  - The share is rounded down. The volume of the revision is its size from the metadata, otherwise the sum of the sizes of its regular files.
  - The budget counts regular files only: links and directories cost nothing.
- `0` and a share above `100%` are errors: the flag gives `invalid invocation`, and the value of the configuration is a problem of the configuration found before the storage is opened; both are the exit code `2`.
- The budget is spent first on fresh artifacts, in the order target, source and kind: a fresh artifact is the latest one of a source and a kind, and it is taken whole while its regular files fit the remaining budget.
  - An artifact that does not fit is skipped with the record `artifact skipped` (`reason="exceeds the remaining budget"`) and a line in `warnings`.
  - The rest of the budget goes to random regular files outside the chosen artifacts: the files are shuffled and each one that fits is taken.
- The budget `-1` restores the whole revision without patterns, and no artifact is skipped by the budget; a budget that covers every regular file does the same.
  - With such a budget every entry of the revision is compared and every artifact is checked or reported.
  - The share `100%` covers every file only while the size from the metadata is not below the sum of their sizes. It is below when duplicacy could not read some files at the backup, and `-1` always takes everything.
- Any other budget gives duplicacy the patterns of the chosen entries. They go by directories, at most 1000 paths in a pattern, and a fresh artifact that is a link gets a pattern for the directories above it too.
  - A file name that is not valid UTF-8 is matched with the replacement character, so a pattern may match a path that differs only in such bytes.
  - An exclusion of a nested artifact whose pattern also matches a chosen entry is dropped: that artifact is restored beyond the budget and is not checked.
- duplicacy tries the patterns one by one for every entry, so they cost time, and the restore of a very large number of files is slow.
  - On a local storage with 100000 files of 100 bytes under `<target>/<source>/`, `--bytes 99%` took 145 s and 470 MB in 1000 directories and 219 s and 490 MB with each file in its own directory.
  - `--bytes -1` took 131 s and 185 s, and `--bytes 10%` took 20 s, in the first layout.

#### Checks and result

- Every chosen entry is compared with the revision: a regular file by existence, type and size, a link and a directory by existence and type. A mismatch is the record `artifact failed` with `path` and `kind`.
  - A directory of the restore that its owner cannot search, which a tree from an archive may hold, gets the mode `0700` before the comparison and is not a failure.
- Then the checks of the artifacts run over the artifacts whose files are all chosen.
- An artifact of an unknown format version is not a failure: it is the record `artifact skipped` with the `reason` and a line in `warnings`, under any budget, `-1` included.
- When nothing with content is chosen (only empty files, links or directories), nothing is restored and the covered artifacts are skipped with `reason="nothing restored"`.
  - The record `nothing verified` is logged and the exit code is `0`.
- The final record is `level=INFO msg="verify completed"` or `level=ERROR msg="verify failed"`.
  - The fields are `revision`, `revision_bytes`, `budget`, `budget_bytes`, `files`, `bytes`, `failed_files`, `restore_failed_files`, `artifacts`, `artifacts_failed`, `artifacts_skipped`, `warnings` and `duration_ms`.
  - `warnings` counts every record `artifact skipped`, the record `nothing verified` and a failed removal of the directory `.verify-*`.
- The exit codes:
  - `0` for no failures, also with skipped artifacts and `nothing verified`;
  - `6` for a mismatch of the comparison, a file that the restore did not restore or a failed check of an artifact;
  - `4` for a cancellation or `global.timeout`, also during the write of the report;
  - `2` for a revision that does not exist, `restore refused`, a bad budget of the configuration and a failed write of the report when the result is `0` otherwise;
  - `3` for an empty storage without `--revision`, a storage error and a failure to remove the directory `.verify-*` when the result is `0` otherwise.

#### Report

- `--report PATH` writes the result as JSON through a temporary file with the mode `0600` in the directory of the report; an existing file is replaced, and a relative path is relative to the current directory.
- The keys are `revision`, `revision_bytes`, `budget`, `budget_bytes`, `files`, `bytes`, `failed_files`, `restore_failed_files`, `artifacts`, `files_failed`, `warnings`, `duration_ms` and `result`.
  - An element of `artifacts` has `target`, `source`, `path`, `kind`, `size`, `result` and `error` or `reason`; an element of `files_failed` has `path` and `error`. An empty list is `[]`.
- The report is written after the final record with the exit codes `0`, `6` and `3` for a failed removal of the directory.
  - It is not written on a cancellation before the new file replaces the old one, also during its own write (the old file stays and no temporary file is left), and not on an error before the result.
  - A cancellation while the directory is synced after the replacement leaves the new report with the exit code `4`.
- `--dry-run` logs the request with the absolute path of the report, prints the configuration, logs `dry run, nothing to do` and restores nothing.

### Artifact checks

`verify` and the test restore of `backup` check each restored artifact by its kind. The kind comes from the type of the source in the configuration and the path `<target>/<source>/…` of the file, and the record of a failure has the field `kind`.

- A check that fails is the record `artifact failed` with the fields `path`, `kind` and `error`; an artifact of an unknown format version is `artifact skipped` with `path` and `reason`.
- `tree` is a `files` or `rclone` source, an unpacked `pg_dump` (`<db>.dir`) and an unpacked `pg_basebackup` (`base`, `basebackup`): the directory has at least one entry.
  - Partial files `*.part` right in it, such as those of rclone, do not count.
- `pg-plain` is `pg_dump` in the plain format (`<db>.sql`): the line `-- PostgreSQL database dump complete` with the lines `--` before and after it is in the last 4 KiB.
- `pg-cluster` is `pg_dumpall` (`cluster.sql`) and the globals of `pg_dump` (`_globals.sql`): the line `-- PostgreSQL database cluster dump complete` with the lines `--` before and after it is in the last 4 KiB.
  - The check of a SQL dump looks only at the end of the file and does not parse the data.
- `pg-custom` is `pg_dump` in the custom format (`<db>.dump`): the whole file is read and every entry of its table of contents with data has its data block.
  - The archive versions 1.14 to 1.16 (PostgreSQL 15 to 18) are read; a newer version is skipped.
- `tar` is `<db>.tar`, `base.tar` and the archives in `basebackup`: every entry is read and the archive ends with at least two zero blocks and only zeros after them.
- The kinds of MySQL and MariaDB are described in [MySQL and MariaDB artifacts](#mysql-and-mariadb-artifacts).
- `unknown` is any other file, also one of a source that is no longer in the configuration: it is not empty.

#### MySQL and MariaDB artifacts

`verify` and the test restore of `backup` check each restored artifact of `mysqldump`, `mariadb-dump`, `xtrabackup` and `mariadb-backup` by its kind, not only by its size.

- `mysql-plain` is `<database>.sql` and `mysql-globals` is `_globals.sql`: the line `-- Dump completed` is within the last 4 KiB, followed only by empty lines.
  - LF and CRLF line ends are accepted. Only the end of the file is checked: the data is not parsed and no version is checked.
- `mysql-xbstream` is `backup.xbstream` and `mysql-mbstream` is `backup.mbstream`: the whole stream is read and verified in the format that the file name tells.
  - It must hold the finished checkpoints and info files of one program.
  - These are `xtrabackup_checkpoints` and `xtrabackup_info` (`xtrabackup`, `mariadb-backup` 10.11) or `mariadb_backup_checkpoints` and `mariadb_backup_info` (`mariadb-backup` 11).
  - The content of the files is not inspected, so an incremental copy in a stream is not detected.
  - A stream cut between two files after the finished checkpoints and info files passes, although some versions write more files after them.
- `mysql-backup` is the directory `backup` of `unpack` and `target_dir`: the same pair of files must be in it, both regular, not empty and ending with a line break.
  - The checkpoints must start with `backup_type`, `from_lsn` and `to_lsn`.
  - The types `full-backuped`, `log-applied` and `full-prepared` pass, and `incremental` fails because it cannot be restored without its base. The data files are not read.
- `mysql-binlog` is `binlog_status.yaml` of `mysql-ftwrl` for the four source types above.
  - It is either `binlog: off` alone, or `binlog: on` with a non-empty `file`, a `position` above zero and optionally `gtid`, with a final line break.
  - With the `files` source the file is checked as a part of the tree.
- An unknown version is reported as not checked rather than failed, and it does not change the exit code.
  - Such is a file of a stream that starts with `XBSTCK` and two other digits, another `backup_type` or an unknown field of `binlog_status.yaml`.
- A regular file of these sources outside the artifacts above, such as `<database>.sql.part`, `backup.xbstream.part` or a file under `.backup.old`, has the kind `unknown`: only its size is checked, and an empty file fails.
  - A `*.part` file inside `backup` belongs to that directory and is not checked by itself.

`verify --bytes=-1` reads every block of a stream, so it finds damaged data there. A smaller budget, such as the default `256M`, may leave a stream unchecked. For a directory it checks only the files `*_checkpoints` and `*_info`: damaged data files of `unpack` and `target_dir` stay unnoticed. `--bytes` sets what is downloaded, with `-1` the whole revision.

#### MongoDB artifacts

The checks of a `mongodb` source read the stored copy without a server or a restore. A database directory is one artifact (`mongo-database`), and the root files `dump.archive`, `oplog.bson` and `prelude.json` are separate artifacts.

- Only regular files are read. Links, subdirectories, files other than `.bson` and `.json` and a mix of formats of collection data in one database directory are errors. An empty database directory is accepted.
- The checks are structural: the loss of complete trailing documents may go unnoticed, as may the loss of all files of a database, and the meaning of indexes and collection options is not checked.
- The driver does not guarantee that damaged array indexes or invalid UTF-8 in user values are found, and readable damage outside a CRC-64 of an archive stream may go unnoticed.
- File names are decoded once: `%2500` becomes the literal `%00`, not a NUL byte. NUL bytes and invalid UTF-8 in the checked database and collection names, archive declarations included, are errors.
- JSON lines, metadata objects and `prelude.json` are at most 128 MiB each.
- The checks write no log records; the error is part of `artifact failed`. It may name the file, the JSON line or the BSON document, but never the decoder text or the content.

##### Format recognition

A JSON export can hold collections named `prelude` or `x.metadata`, so a database directory is classified by its files and their endings.

- A directory with a `.bson` file is a BSON dump. In a dump a `prelude.json` or `*.metadata.json` file that is empty or ends with a line feed is an error.
- Without `.bson`, a nonempty `prelude.json` or `*.metadata.json` file with no final line feed identifies a BSON dump; otherwise the directory is a JSON export.
- The root `prelude.json` is checked separately, and a database directory with only a valid dump prelude is accepted.
- Without other evidence of a dump, an empty `prelude.json` or `*.metadata.json` file looks like an empty collection export, so a truncation to zero may go unnoticed.
- An export without a final line feed that matches a valid service object, such as a lone prelude or view, may be taken for a dump.

##### BSON directories and root files

- Each `*.bson` file needs a matching `*.metadata.json`; long names and the names of time series are resolved as `mongodump` writes them.
- The exact key `collectionName` must name the collection; a key with other capitalization does not count.
- A view has only a metadata file. Any other type of a collection, an unknown string type included, needs a data file; this does not mean that the type is understood.
- BSON documents are decoded to the end of the file. The limit is 16 MiB per document, also in an archive, and 16 MiB plus 16 KiB for `oplog.bson`.
- `oplog.bson` is a stream of BSON documents without metadata, and an empty file is valid.
- `prelude.json` is one JSON object. `ServerVersion` is a valid server version or `unknown`; `ToolVersion` is not compared and may be absent or empty.

##### Archive and JSON exports

- In `dump.archive` the prelude and the declarations of the namespaces are checked: the namespaces are valid and unique, and a database name has no dots. A declaration may omit the content of the metadata.
- Each stream is read to its end marker, and the CRC-64 of every stream is checked, empty streams included.
- The database and the collection in each block must match their declaration separately; a dot cannot move from a collection name into a database name.
- The archive field `version` is the format version, not `ServerVersion`. A missing, empty or unreadable version is an error, and so is a damaged `0.1` prelude.
  - A readable nonempty version other than `0.1` leaves the archive unchecked and not marked as damaged, wherever the field appears in the header, even if the rest of the prelude is unreadable.
  - A corrupted version string may have the same result, so this is not evidence of integrity.
  - When the prelude cannot be decoded, the header is read again separately, and an error of that read may be reported as an invalid prelude.
- In a JSON export each line is an Extended JSON document decoded in the mode `canonicalOnly=true` of the driver, and each line ends with a line feed; a missing final line feed is a truncation.
  - The mode does not check the spelling of numbers strictly: a plain number such as `1` may pass without a type wrapper.

### Checks of backup

After `backup` has created a revision, it runs the checks of the section `check` in the same session and under the same run lock. The order is the revision, `prune` when `prune.enabled` is set, then the levels by their numbers.

- There are no checks when no revision is created, when the run is interrupted after `backup` or `prune`, with `--dry-run` and with `check.enabled: false`; a level that is off writes nothing.
- A failed `prune` (the exit code `3`) does not cancel the checks, and a failed level does not stop the next ones; an interrupted run stops them with `4`.
- `global.timeout` covers the checks: its expiry is the record `timed out` and the exit code `4`.

#### Levels

- Level 1, `after_backup`: the chunks of the new revision exist, nothing is downloaded; it runs on every `backup`.
- Level 2, `all_revisions`: the chunks of all revisions of `storage.snapshot_id` exist; it runs once per `every`.
- Level 3, `test_restore`: a test restore of the latest revision with the checks of its artifacts, as `verify`, with the budget `test_restore_bytes`; it runs once per `test_restore_every`.
- Level 4, `chunks`: the check `--chunks` of all revisions of `storage.snapshot_id`; the revisions of other snapshot IDs of the storage are not checked. It runs once per `chunks_every`.
  - The pass is always incremental: duplicacy checks only the chunks that `verified_chunks` does not hold yet and adds them to it, and mega-doub never resets the cache.
- Level 5, `files`: the check `--files` of the new revision, which downloads and restores each file; it runs once per `files_every`.
- Levels 1, 2, 4 and 5 run with `check.threads` threads and `--persist`: the check goes on after a failed chunk or file and reports all the damage at the end.
- The field `check_level` of the records of a level is the name of its key: `after_backup`, `all_revisions`, `test_restore`, `chunks` or `files`.

#### State and period

- The state is in `<global.state_dir>/check.json` with the mode `0600`, written atomically after every successful level: the last success of each level and the revision that level 4 has covered.
  - Level 4 `chunks_revision` is the number of the revision that the last successful check of level 4 covered.
  - `last_success` is an RFC 3339 time, the start of the `backup` command, the same for all levels of one run. A failed level does not update its time.
- A missing file is an empty state. These are ignored as an empty state: a symbolic link, an unreadable file, a file that is not regular and another `version`.
  - So are extra fields, an unknown level, a level without `last_success`, `chunks` without `chunks_revision` and data after the state.
  - The ignored state is the record `level=WARN msg="check state ignored"` and an empty state.
  - A failed write is `level=ERROR msg="check state write failed"` and does not change the exit code.
- A level is due when the time since its `last_success` is at least its period minus 5%; a `last_success` later than the start of the command also makes it due.
- A level that is not due is the record `level=INFO msg="check skipped"` with `check_level`, `reason="the period has not passed"` and `last_success`.
  - The period is checked before the cost, so such a level needs no consent and writes no `ERROR`.

#### Expensive levels

These levels may download a lot of data, which is paid on a storage with paid traffic, so `backup` runs them only with `mega-doub backup --accept-large-expensive-downloads`:

- Level 5 always: `checking the files downloads the whole new revision`.
- Level 3 with the budget `-1`: `the test restore downloads the whole revision`.
- Level 4 when one of these holds:
  - the cache `verified_chunks` is empty: `no verified chunks`, or unreadable: `the verified chunks are unreadable: <error>`;
  - `check.json` has no successful check of level 4, or its `chunks_revision` is not below the new revision, as after the storage is initialized again: `no successful chunks check`;
  - more than `chunks_max_revisions` new revisions have appeared since: `more than <N> new revisions`.

Without the flag the level logs `level=ERROR msg="check skipped"` with the fields `check_level`, `reason` and `hint`, and the exit code is `6` regardless of `fail_run`.

- The backup itself is made, the successes of the earlier levels are recorded as usual, and the time and `chunks_revision` of the skipped level in `check.json` do not change.
- The `hint` is `run 'mega-doub backup --accept-large-expensive-downloads' to allow it`.
- The manual `check --chunks` and `check --files` need no flag.

#### Records of the checks of backup

- `level=INFO msg="check completed"` means that the level passed, and `check.json` is written right after it.
  - It has `check_level`, the counts of the check and `duration_ms`; `test_restore` has the fields of `verify completed`.
  - For `test_restore`, nothing verified is a success.
- `level=ERROR msg="check failed"` means damage, no revision (`no revision was checked`), files that are not restored or do not match, or a failed artifact.
  - It has the field `error`: the error of the check, `no revision was checked` or, for `test_restore`, the counts of failures.
- A level that fails without a result writes the usual `storage operation failed`, or `revision not found` when the revision is gone, with the field `check_level`.
- A failed level, `check failed` or an error of the operation, changes the exit code to `6` only with `fail_run: true`; with `fail_run: false` the code stays.
- A failure to remove the directory of the test restore is `level=ERROR msg="test restore cleanup failed"` with the exit code `3`, also after a failed restore.
- The exit code of `backup` is the highest-ranked outcome in the order `4`, `3`, `1`, `6`, `0`: a failed check never replaces `4`, `3` or `1`.
  - A remark without a failure, such as an artifact larger than the budget, is a warning of the report and does not change the code.

#### The section check

The section `check` has these keys, and `config show` prints all of them with the effective values.

- `enabled` – `false` turns off all the checks of `backup`. Default: `true`.
- `every` – the period of level 2 and the default of the `*_every` keys. Default: `168h`.
- `threads` – the number of threads of the checks, at least `1`. Default: `4`.
- `fail_run` – with `true` a failed level makes the exit code of `backup` at least `6`; with `false` it is an `error` record and the code stays. Default: `false`.
- `after_backup` – level 1. Default: `true`.
- `all_revisions` – level 2. Default: `true`.
- `test_restore` – level 3. Default: `false`.
- `test_restore_bytes` – the budget of level 3, in the syntax of `--bytes` of `verify`. Default: `256M`.
  - `config show` prints it in a canonical form: a size with the largest suffix that divides it exactly (`1024` as `1K`, `1536K` stays), a share without trailing zeros (`5.50%` as `5.5%`), and `'-1'`.
  - A size below `1K` or not divisible by `1024` is printed as quoted digits such as `'100'`, and other negative values do not load.
- `test_restore_every` – the period of level 3. Default: the value of `every`.
- `chunks` – level 4. Default: `false`.
- `chunks_every` – the period of level 4. Default: the value of `every`.
- `chunks_max_revisions` – the number of new revisions after which level 4 needs the consent flag, at least `1`. Default: `7`.
- `files` – level 5. Default: `false`.
- `files_every` – the period of level 5. Default: the value of `every`.

A missing key and `null` select the default. `chunks` and `files` are the levels of `backup`, not the defaults of the flags of the command `check`. The rules and the warnings are in [Configuration](#configuration).

### Restore of databases

`mega-doub restore` gives files. The databases are restored by the programs of their servers on the server of your choice, from the directory that `restore` has written.

- `pg_dump` `plain`, `<database>.sql`: `psql` into a new empty database, such as `psql --dbname <database> --set ON_ERROR_STOP=1 --file <database>.sql`.
- `pg_dump` `custom`, `<database>.dump`, and `tar`, `<database>.tar`: `pg_restore --dbname <database> <file>`.
- `pg_dump` with `unpack`, the directory `<database>.dir`: `pg_restore --jobs <N> --dbname <database> <database>.dir`.
- `_globals.sql` of `pg_dump` and `cluster.sql` of `pg_dumpall`: `psql --file <file>`, the roles before the databases.
- `pg_basebackup`: the data directory is `base` with the WAL in `base/pg_wal`, or `base.tar` with the WAL in it or, with `stream` and `run_on: local`, in `pg_wal.tar`; see [pg_basebackup](#pg_basebackup).
  - A copy with `wal_method: none` restores only with the WAL from a separate archive.
- `mongodb`: see [Restore of a MongoDB copy](#restore-of-a-mongodb-copy).
- `files` and `rclone`: the files are restored as they are.
- `mysqldump` and `mariadb-dump`, `<database>.sql`: a dump has no `CREATE DATABASE` and no `USE`, so create the database and load the file into it, as below.
  - Create the database with the character set and the collation of the source database, or it takes the defaults of the server.
  - The dump does not keep them, so write them down beforehand: `SHOW CREATE DATABASE <database>` on the source server shows them.
- `_globals.sql` of MySQL and MariaDB: load it after the databases, unlike PostgreSQL, whose roles go before the databases; see [MySQL accounts](#mysql-accounts).
- `xtrabackup` and `mariadb-backup`: unpack the stream and prepare the copy with the programs of the same series as the server that was copied, as below.
- The password of PostgreSQL goes into `PGPASSWORD` or a password file, never into the command line.

A dump of MySQL. The `CHARACTER SET` and `COLLATE` of this example are sample values: take those of the source database.

```sh
mysql --default-character-set=utf8mb4 -e \
  'CREATE DATABASE app CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci'
mysql --default-character-set=utf8mb4 --database=app < app.sql
mysql --default-character-set=utf8mb4 < _globals.sql
```

On MariaDB use the program `mariadb` with the same options: the images of MariaDB 11.4 and 11.8 have no `mysql`.

A physical copy of MySQL:

```sh
mkdir copy
xbstream -x -C copy < backup.xbstream
xtrabackup --prepare --target-dir=copy
```

- For MariaDB use `mbstream`, `backup.mbstream` and `mariadb-backup`.
- With `unpack: true`, and with `mode: target_dir` without `prepare: true`, the default, skip the first two commands and run `--prepare --target-dir=backup`.
- With `mode: target_dir` and `prepare: true` the directory `backup` is already prepared.
- Use the prepared directory of a full copy as the data directory of a stopped server. The server needs to own the files: change the owner if needed.
- A copy narrowed by `--databases`, `--tables` or similar in `args` must not replace the data directory.
  - Restore its tables one by one: run `--prepare` with `--export`, then `ALTER TABLE … IMPORT TABLESPACE`, see the documentation of the program.

## Output

`mega-doub config show` prints the configuration of the file that the commands use, except the overrides of `global.retry` from the environment, as one YAML document that starts with `---`: the defaults are filled in, the anchors and `<<` are resolved, the `templates` section is left out and a `local` target has no ssh fields.

The keys follow the order of the configuration above and the keys of `storage.keys` are sorted, durations are written as `12h0m0s` and sizes as `1536K` or `256M`; a size that looks like a number is quoted, such as `'0'` or `'100'`, and is read back with or without quotes.

With `--dry-run`, `init`, `backup`, `prune`, `list`, `check`, `repair`, `restore` and `verify` check the file the same way and resolve the secrets as described in [Secrets](#secrets). They log `level=INFO msg="secrets resolved"` and `level=INFO msg=command`, print the same output as `config show`, log `level=INFO msg="dry run, nothing to do"` and exit with `0`.

The record `command` has the fields `command`, `config`, `dry_run`, `log_level`, `log_format`, `no_progress` and the effective values of the flags of the command; `prune` also has `enabled`, and `backup` does not log `--accept-large-expensive-downloads`.

Without `--dry-run` the commands log the same records `secrets resolved` and `command`, and only `list` prints its table to stdout, see [Storage](#storage) and [Checks and restore](#checks-and-restore).

`mega-doub config validate` prints nothing to stdout and writes no `msg=command` record: it logs the warnings and the problems of the file, with `--resolve` the records of the secrets, and, for a valid file whose secrets resolve when `--resolve` is given, `level=INFO msg="configuration is valid"`. `mega-doub config show` does not resolve the secrets.

Every command writes a record only when its level is not below the log level: `warn` leaves out the `INFO` records, `error` leaves out the warnings too.

An invalid file and a secret that fails to resolve give no output. A failed write of the output and an output larger than the limit of 1 MiB (1048576 bytes) for a configuration file, which would not load again and is not printed, are logged as `level=ERROR msg="output write failed"` with the field `error` and give the exit code `2`.

The progress bar of `backup`, `restore` and `verify` goes to stderr next to the log records but not through the logger: its lines are not records and have no `level`, `msg` or JSON form.

On a terminal the bar is redrawn in place, without one, as under systemd or cron, it is printed as lines of text from time to time, so `progress: []` is recommended for a run without a terminal; the log records stay the same.

`init`, `prune`, `list`, `check`, `repair` and every dry run draw no bar. The field `no_progress` of the record `command` is `true` when `--no-progress` or `--no-progress=true` is given or `global.progress` is empty, whatever the value of the flag, and `false` only when `global.progress` is not empty and the flag is absent or `--no-progress=false`.

A run of `init`, `backup`, `prune` or `repair` without `--dry-run` takes the run lock of its instance: the file `lock` in `global.state_dir`. The other commands take no lock. The directory and its missing parents are created with the mode `0700`, an existing directory keeps its mode, and the file is created with the mode `0600`.

The lock is a `flock` on the file held until the run ends, so the system releases it when a run is killed too; the file keeps the process ID of the last holder and a newline and is never removed.

While one run holds the lock, another run of the same instance on the same host stops at once: it logs `level=ERROR msg="another run is in progress"` with the fields `lock`, the path of the file, and `pid`, the process ID read from the file, usually of the holder but right after the holder changes possibly of the previous run, or `0` when the file holds no valid number, and exits with `3`.

A symbolic link or anything but a regular file in place of the lock file and any other failure to take the lock, such as a missing permission or `global.state_dir` under a regular file, fail the run: it logs `level=ERROR msg="lock failed"` with the fields `lock` and `error` and exits with `3`.

The lock is released when the run ends; a failure to release it is logged as `level=WARN msg="lock release failed"` with the same fields and does not change the exit code. The lock does not cover other hosts that share the storage.

The output masks the secrets: a non-empty `plain:` reference and a value without a prefix become `plain:***`, while the `env:`, `file:` and `vault:` references are printed as they are. The output with `plain:***` is not meant to be run as it is: the value of such a secret becomes `***`. A password in the user information of `storage.url` or `vault.address`, an empty one included, is a problem of the validation, so a file with it is never printed. The user information ends before the first `/`, `?` or `#` after `://` and the password follows its first `:`, so these characters in a password must be percent-encoded, such as `%23` for `#`: otherwise the rest of the password is read as the host, the path, the query or the fragment and the password is not found. Secrets in the query or the fragment of a URL are not supported.

## Exit codes

- `0` – success:
  - help, version, a valid configuration for `config validate`, with `--resolve` only when all its secrets resolve, the output of `config show`, a dry run;
  - `init` that has initialized the storage or found it initialized, and a completed `prune`;
  - a completed `backup` with its prune if enabled, without failed sources and targets and without a freeze marker or a marker of a hook left;
  - a completed `list`, `check`, `repair`, `restore` or `verify`, also `verify` with `nothing verified`;
- `1` – a source or a target has failed or a freeze marker or a marker of a hook is left, while `backup` has created the revision and completed the prune if enabled;
  - see [Collection](#collection), [Freeze](#freeze) and [Markers](#markers);
  - `source failed`, `target failed`, `freezer recovery failed` and `marker recovery failed` tell the causes;
- `2` – invalid invocation or configuration, or a refused request:
  - no command, unknown command or flag, extra argument, invalid flag value or an incompatible combination of flags;
  - an unreadable or invalid configuration file, an environment variable of `global.retry` that does not parse, `prune` without `prune.keep` and a secret that fails to resolve;
  - a collection that the runner refuses to start, a failed write of the output or an output larger than 1048576 bytes;
  - `restore refused` and `revision not found` of the commands that read the storage;
- `3` – a failure of the storage or of the run lock of `init`, `backup`, `prune` and `repair`, also of the freeze markers and of the markers of the hooks of `backup`, and of the commands that read the storage:
  - a failed operation of the storage, such as the preparation of `global.copy_dir` or a copy directory without files, or a storage that is not initialized;
  - another run of the instance holding the run lock or a failure to take it;
  - a directory of the freeze markers or of the markers of the hooks that can not be read, see [Freeze](#freeze) and [Markers](#markers);
  - `rsync` of a killed run that still writes into the copy directory, or a failed check of it, see [Files source](#files-source);
  - a failed operation of the storage of `list`, `check`, `repair`, `restore` and `verify`, and `list` of a storage with no revisions;
- `4` – interrupted by a signal before or during the command, or stopped by `global.timeout` during `init`, `backup`, `prune`, `list`, `check`, `repair` or `verify`, the collection and the checks of `backup` included;
- `5` is reserved for the failures of the protection and is not returned yet;
- `6` – a failed check or restore, see [Checks and restore](#checks-and-restore):
  - damage that `check` has found or `repair` has left, files that `restore` has not restored and a failed `verify`;
  - a failed check of `backup`, always when the consent flag is missing for an expensive level, and with `check.fail_run` for the other failed levels.

When several codes apply to `backup`, the order is `4`, `3`, `1`, `6`, `0`: `4` wins over `3`, `3` wins over `1` and `1` wins over `6`.

<!-- cspell:ignore acd alvistack askpass awk azureblob azurefiles basebackup bashopts bwlimit cdpath chown chunker cmnd combinebackup datab dependabot doub dparam dumpall duplicacy egid euid evn fichier filefabric flock gcd gcs gdrive goarch gofmt gonoproxy gonosumdb googledrive goprivate goproxy goroutines gotestsum groupmap gssencmode hubic iclouddrive inplace internxt isready keepalive keygen ldflags linkbox lipa mapfile minio minios mktemp msgs2stderr namenode noexec nopasswd odb oracleobjectstorage passfile passwordless pgappname pgdata pgdatabase pgdg pgdmp pggssencmode pghost pghostaddr pgpass pgpassfile pgpassword pgport pgrep pgrequiressl pgservice pgsslmode pgsslrootcert pgsysconfdir pguser pipestatus protondrive publickey rclonelink receivewal rustfs sftpc shellopts shlvl smb sshd sslmode sslrootcert storj subcmds submitenv subtests sudoers tablespaces tblspc testdata testdox tpslimit ttyin ttyout unrestrict unzip usermap verifybackup visudo walsenders wasabi webdav -->
<!-- cspell:ignore fsynclock goccy jessevdk mongoexport mongoimport safecast subdocument userns -->
<!-- cspell:ignore aio apparmor autoset binlog docker fds gtid innodb mariabackup mariadbd mbstream backuped healthcheck infoschema mdev memfd mtime myisam tmpfs xbstck mylogin mysqld runargv sql xbstream xtrabackup -->
