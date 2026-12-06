# mega-doub

Backup utility written in Go.

## Build

Building and testing need the module `duplicacy.invalid/v3` from a file-based Go module proxy in a release archive, so `GOPROXY` and `GONOSUMDB` must be set for it; `duplicacy.invalid` must not be in `GOPRIVATE` or `GONOPROXY`, as Go would then fetch it directly and fail. The script `scripts/module-proxy.sh` prints both variables as `NAME=value` lines.

`scripts/module-proxy.sh` downloads and unpacks the archive into `${RUNNER_TEMP:-/tmp}/mega-doub-modules` once, a later run reuses it, and a proxy that lost the archive of the module is downloaded again. The script needs `curl`, `tar` with `xz` support and GNU `mktemp`, `mv` and `flock`.

`scripts/module-proxy.sh` refuses a `RUNNER_TEMP` that is not an absolute path of ASCII letters, digits, `/`, `.`, `_` and `-`; `RUNNER_TEMP` also moves the directory elsewhere, such as on a host where another user owns `/tmp/mega-doub-modules`.

The Go code lives in two modules. `golang/` holds the packages without duplicacy and keeps its `go.mod` and `go.sum` in git. `engine/` holds the code that needs duplicacy: `cmd/mega-doub`, `internal/command`, `pkg/dup` and the integration tests, which use the packages of `golang/` through a `replace` line.

`engine/go.mod` and `engine/go.sum` are not in git, so the scanners of the repository check only the dependencies of `golang/`. `scripts/engine-mod.sh` generates both files with `go mod tidy` from a template in the script, which requires `duplicacy.invalid/v3` and the module of `golang/`. After it the usual `go` commands work in `engine/`:

- `scripts/engine-mod.sh` runs again after a change of `golang/go.mod` or of the imports of `engine/`;
- a dependency of `engine/` is a `require` line with an exact version in the template of `scripts/engine-mod.sh`, while `go get` in `engine/` changes only the generated file;
- `scripts/engine-mod.sh` checks the integrity of `duplicacy.invalid/v3` with the two lines of `go.sum` it keeps, and a new version of the module changes them together with `scripts/module-proxy.sh`;
- before MegaLinter runs on a working copy, `engine/go.mod` and `engine/go.sum` are removed, otherwise its scanners find the dependencies of duplicacy.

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

[scripts/tests/go-checks.sh](scripts/tests/go-checks.sh) refuses `golang/go.mod` and `golang/go.sum` with `duplicacy.invalid`, runs `scripts/engine-mod.sh` and then `go mod verify`, `gofmt -l`, `go build`, `go vet` without and with the build tag `integration` and `go test -race` in `golang/` and in `engine/`. Last it runs [scripts/tests/engine-mod-test.sh](scripts/tests/engine-mod-test.sh), the tests of the generator.

`scripts/build.sh` runs `scripts/engine-mod.sh`, builds the binaries of all supported platforms in `engine/` with `CGO_ENABLED=0` into `mega-doub-build/<os>-<arch>/mega-doub` and packs them into `mega-doub-out/`, and [scripts/tests/go-smoke.sh](scripts/tests/go-smoke.sh) `<binary>` checks the exit codes of a built binary.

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

### Releases

A pushed tag `v*` builds the release of the tag with the archives of all platforms and publishes it with the generated release notes; a tag skips the Go checks, the smoke checks and the integration tests. A pull request from this repository builds the one shared draft release `v999` instead: the archives of every build are added to it and replace the ones with the same name, the older ones stay, so the draft is cleaned up by deleting it by hand. `v999` must stay a draft: the pull requests do not touch a published release, but they do update a published prerelease `v999` and replace its archives. For pull requests from forks and from Dependabot the workflow `.github/workflows/build.yaml` does not run its job `build`: the checks, the build, the smoke checks, the integration tests and the publication. An archive `mega-doub-<version>-<os>-<arch>.tar.xz` holds the only file `mega-doub`, and its version has `.` and `/` replaced with `_`: the tag, such as `mega-doub-v0_0_1-linux-amd64.tar.xz`, or outside a tag `git describe` with `.dev.<run number>.<run attempt>` of GitHub Actions, such as `mega-doub-v0_0_1-3-g1a2b3c4_dev_42_1-linux-amd64.tar.xz`, where each number is `0` outside GitHub Actions. `mega-doub version` prints the same version with `.` and `/` kept.

Once a week `.github/workflows/build.yaml` also runs by `schedule` on the default branch with all the steps except the publication: it builds and tests, but leaves the draft `v999` as the pull requests made it.

- to release a version, tag `master` and push the tag:

  ```bash
  git checkout master && git pull; TAG4REL='v0.0.2'
  git tag -fm $(git branch --sho) ${TAG4REL} && git push --force origin ${TAG4REL}
  ```

## Tests

`scripts/tests/integration.sh local` runs `scripts/engine-mod.sh` and the integration tests in `engine/integration`, the Go tests with the build tag `integration`, the same way in the workflow `.github/workflows/build.yaml` and by hand. The workflow runs it with `all`, which is `local`, `rustfs`, `gdrive` and `files`, and so does a run without an argument.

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

For `rustfs` and `all` the script starts rustfs in the background with one data directory in its temporary directory, on a random free port of `127.0.0.1`, with fake keys new at every run and the console off.

The script waits up to 60 s for `/health/ready` of rustfs, without a proxy. On a normal end, an error, `HUP`, `INT`, `TERM` and `q` at a pause it stops rustfs and removes its data directory; after `SIGKILL` rustfs and the directory `mega-doub-it.*` in `${RUNNER_TEMP:-/tmp}` stay. The end of the log of rustfs is printed when rustfs does not start or stops during the tests.

Both kinds of prune are checked: a prune of mega-doub that finds nothing to delete among fresh revisions, and an exclusive prune of one revision by the patched CLI, after which the other revisions restore, `duplicacy check -a` of both CLIs passes and mega-doub still backs up and prunes.

The test `TestFiles`, run by `files` on Linux only, collects a tree of about 14 MB with the `files` sources of a `local` target and of an `ssh` target, backs it up into a storage in a local directory and restores the revisions with the patched CLI only. It checks the order of the hooks, the renewal, the fail-closed ends of the freeze window, the recovery of the markers after `SIGKILL` and an extra entry of the copy directory.

The `ssh` target reaches an `sshd` of the current user that the test starts with new keys in its temporary directory on a free port of `127.0.0.1`. The test stops it at its end, and the exit of the test binary, also after `-timeout`, kills it. The program is `MEGA_DOUB_IT_SSHD`, `/usr/sbin/sshd` by default. Without it, `rsync`, `ssh` or `ssh-keygen` the test is skipped, with `GITHUB_ACTIONS=true` it fails. It has no demo output or stops.

The binary comes from `MEGA_DOUB_BIN`, an absolute path, or the test builds it. The script takes `GOPROXY` and `GONOSUMDB` from `scripts/module-proxy.sh`, the CLIs and rustfs from `scripts/tests/integration-tools.sh`, which downloads them once into `${RUNNER_TEMP:-/tmp}/mega-doub-it-tools` and checks their SHA256 at every run.

The output goes through gotestsum in the format `testdox`, or `github-actions` when `GITHUB_ACTIONS=true`, followed by a summary of the files, the bytes, the new chunks and the times of the backups and the restores. `MEGA_DOUB_IT_DEMO=1` also prints the output of mega-doub with its progress bars as lines of text to the terminal `/dev/tty`; without a terminal the tests run as usual.

`MEGA_DOUB_IT_PAUSE=1` adds five stops to the demo mode: after `init`, the backups of r1 and r3, the exclusive prune and the restore of r4 by upstream. A stop prints the commands since the last stop with masked values, the paths and what was done. `next` and `Enter` go on, `q` and `Enter` stop, an empty `Enter` is ignored.

With the pauses the script sets `-timeout=0` for the whole run, `TestFiles` of `all` included, and keeps `-timeout=30m` with `files`. The pauses are off with a warning without `/dev/tty` or with `GITHUB_ACTIONS=true`.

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
```

## Usage

```text
mega-doub [global flags] <command> [flags]
```

Commands:

- `init` – initialize the storage, see [Storage](#storage);
- `backup` – collect the data of the targets into `global.copy_dir`, back it up to the storage and prune the storage when `prune.enabled` is set, see [Collection](#collection) and [Storage](#storage);
- `prune` – prune old revisions in the storage by `prune.keep`, see [Storage](#storage);
- `check [--files] [--chunks]` – check the storage integrity, optionally every file or every chunk;
- `verify [--revision N] [--bytes SIZE]` – verify a revision by a test restore: revision `0` is the latest one, `SIZE` is a number with an optional `K`, `M`, `G` or `T` suffix;
- `list [--revision N]` – list revisions in the storage, revision `0` lists all of them;
- `config validate [--resolve]` – validate the configuration file, with `--resolve` also resolve the secrets, see [Secrets](#secrets);
- `config show` – print the effective configuration of the file, without the overrides of `global.retry` from the environment, with the secrets masked, see [Output](#output);
- `version` – print `mega-doub <version> (<commit>)`, same as `--version` given without a command;
- `help [command]` – print help, same as `--help` and `-h`.

Global flags are accepted before and after the command name:

- `--config`, `-c` – configuration file, `/usr/local/etc/mega-doub/main.yaml` by default;
- `--log-level` – `debug`, `info`, `warn` or `error`, `info` by default;
- `--log-format` – `text` or `json`, `text` by default;
- `--no-progress` – draw no progress bar, whatever `global.progress` holds;
- `--dry-run` – plan the run without changes; for now `init`, `backup`, `prune`, `check`, `verify` and `list` only resolve the secrets, log their invocation and print the configuration, see [Output](#output).

## Configuration

The configuration is one YAML document, `/usr/local/etc/mega-doub/main.yaml` by default or the file given with `--config`. The commented example [golang/testdata/example.yaml](golang/testdata/example.yaml) shows the layout, and [golang/testdata/example-vault.yaml](golang/testdata/example-vault.yaml) takes the secrets from Vault with `vault:` references.

- The file is at most 1048576 bytes; an empty file, a file of comments only and a `null` document are errors.
- Loading is strict: an unknown key at any level and a repeated key in one mapping are errors, also for keys that come from an alias or `<<`.
- Anchors, aliases and the merge key `<<` are allowed anywhere; nesting deeper than 64 levels and excessive alias expansion are errors. The `templates` section holds anchors: a template is checked only where it is used, an unused one is not checked.
- `<<` takes one alias or a list such as `<<: [*a, *b]`; two `<<` keys in one mapping are an error. A local key overrides the same key from `<<`, an earlier template of the list overrides a later one. A repeated template name in `templates` is not detected.
- A missing key and an explicit `null` select the default; an explicit `0`, `false` or `''` is kept. `global.copy_dir` and `global.state_dir` default to `/var/lib/mega-doub/copy/<instance>` and `/var/lib/mega-doub/state/<instance>`.
- Durations need a unit, such as `30s` or `12h`; only `0` is allowed without one. Sizes take an optional `K`, `M`, `G` or `T` suffix, a plain number is bytes.
- Booleans are `true`, `false`, `yes`, `no`, `on` and `off` in lower case, capitalized or in upper case, and `y`, `Y`, `n`, `N`; `1`, `0` and a quoted `'true'` are errors.
- `global.log_level` and `global.log_format` take the values of `--log-level` and `--log-format`; a flag given explicitly wins over the file.
- `global.progress` is the list of the elements of the progress bar of `backup`, in any order: `bytes` – the bytes done and the total, `elapsed` – the time since the start, `rate` – the speed, `bar` – the bar itself, `percent` – the share done and `eta` – the time left. The bar shows the elements in this order whatever the order of the list, the default is all six, and `prune` draws no bar. An empty list `[]` and `--no-progress` turn the bar off, and `--no-progress=false` does not turn on the bar of an empty list. A string, such as the former `auto`, `always` or `never`, is an error of loading that asks for a list, and an unknown or a repeated element is a problem of the validation at the element, such as `global.progress[1]`.
- `global.retry` defaults to the values of go-lib-ci: `max_retries_time: 111s`, `backoff_initial: 1s`, `backoff_step: 1s`, `backoff_step_attempts: 3` and `backoff_cap: 7s`; explicit values are kept as written. As in go-lib-ci, `max_retries_time: 0` selects the default, a negative value disables the retries and a positive one limits the total wait between the attempts of one request, the time of the attempts is not counted; a `backoff_*` value of `0` or below selects its default. The schedule applies to every request to Vault, see [Secrets](#secrets).
- The environment variables `MAX_RETRIES_TIME`, `BACKOFF_INITIAL`, `BACKOFF_STEP`, `BACKOFF_STEP_ATTEMPTS` and `BACKOFF_CAP` override `global.retry.max_retries_time`, `backoff_initial`, `backoff_step`, `backoff_step_attempts` and `backoff_cap`: the environment wins over the file, which wins over the default, and an empty variable counts as unset. They are read with every file that is read, `config show` included, and take a Go duration, such as `30s` or `-1s`, or an integer for `BACKOFF_STEP_ATTEMPTS`. The same rules apply: `MAX_RETRIES_TIME=0s` selects the default of go-lib-ci (111 seconds), a negative value disables the retries and a `BACKOFF_*` value of `0` or below selects its default.
- `global.timeout`, `12h` by default, limits a run of `init`, `backup` and `prune` from the end of the validation of the file: the resolution of the secrets and the work of the command count. When it runs out, the run stops as on a signal, logs `level=ERROR msg="timed out"` with the field `timeout`, the effective value such as `12h0m0s`, instead of `interrupted` and exits with `4`; a signal is logged as `interrupted` as before, and a signal that comes after the expiry adds that record. A signal or the timeout stops the wait between the attempts of a request to the storage at once and a backup or a prune at the next check of duplicacy, which may take a while; a request that comes while a backup uploads its revision at the end or while a prune changes the storage in its final step does not stop them: they complete, and the run still exits with `4`. The limit and a signal stop the work cooperatively, so a write of the output that nobody reads delays the exit until the write ends.

Every problem of the file is logged at once as a separate record `level=ERROR msg="invalid configuration"` with the fields `file` (absolute path), `line`, `column`, `path` and `error`, ordered by position with the problems without a position last in the order they are found, and the exit code is `2`. An environment variable of `global.retry` that does not parse is such a problem too: its `file` is `<env NAME>`, such as `file="<env MAX_RETRIES_TIME>"`, its `path` is the key it overrides, such as `global.retry.max_retries_time`, it has no position, and the file is not validated then. After the file loads, every variable of `global.retry` taken from the environment is logged before the records of the validation as `level=DEBUG msg="retry option from environment"` with the fields `variable` and `value`, the value as written. The path names the key where it is used, with list indexes, such as `targets[1].sources[0].port`, `prune.keep[2]` or `storage.keys.b2_id`; a key with characters other than ASCII letters, digits, `_` and `-` is quoted in brackets as a Go string, such as `storage.keys["a.b"]` or `storage.keys[""]` for an empty one. The position is where the key or the value is written: a key or a value that comes from a template through `<<` and a value given by an alias are reported at their line in the template or at the anchor, once for every place that uses them, or once without a path when the path is not known, while an alias written as a key is reported where it is written. A field without a value is left out: a problem without a known position has no `line` and `column`, a problem whose path is not certain, such as a value of an alias used by fields of different types, has no `path`. `mega-doub config validate` checks the file and, when it has no problems and with `--resolve` all its secrets resolve, logs `level=INFO msg="configuration is valid"` with the absolute path in the field `config`; the `command` record of the other commands carries the same path.

A file that loads is validated next, a file that fails to load is not. The problems of the validation are logged all at once in the same way and give the exit code `2`; a problem of a field is reported at its value, an explicit `null` included, or at the key of the nearest present ancestor when the field is missing; a problem of `global.retry` that a value from the environment causes has the `file` `<env NAME>` of the variable and no position. Warnings are logged before the problems as `level=WARN msg="configuration warning"` with the same fields and `warning` instead of `error`, they do not change the exit code. The rules:

- `global.instance` matches `^[A-Za-z0-9_-]+$`, `global.parallel_targets` and `global.parallel_sources` are at least `1`, every element of `global.progress` is one of `bytes`, `elapsed`, `rate`, `bar`, `percent` and `eta` and is not repeated, `global.timeout` is above zero; an empty string is checked like any other value.
- `global.copy_dir` and `global.state_dir` are absolute paths that are neither equal nor inside each other. They are compared as written after cleaning, without resolving links and with letter case: `/a/copy` and `/a/copy2` pass, while `copy_dir: /` holds any `state_dir`. A local storage, the path of a valid `storage.url` that is an absolute path or follows `flat://` or `samba://`, is compared the same way with each of the two directories that is an absolute path: it is neither equal to it, nor inside it, nor holds it, since a backup would put the storage or the state of the run into the archive. Every such directory gives its own problem at `storage.url`, the copy directory first: `must differ from global.copy_dir`, `must not be inside global.copy_dir` or `must not hold global.copy_dir`, and the same with `global.state_dir`; a storage URL of another form is not compared.
- `global.retry`, with the overrides from the environment applied: the effective `backoff_cap`, after the defaults replace the values of `0` and below, is not less than the effective `backoff_initial`, and `(backoff_cap / backoff_step + 1) * backoff_step_attempts` of the effective values with integer division fits a signed 64-bit integer; there are no other limits.
- An empty string in a required field is reported as `required` only, without the checks of its format; an empty string in an optional field, such as `vault.address` or `vault.ca_file`, means it is not set.
- `vault.address` and `vault.token` are required when a secret reference starts with `vault:`, except `vault.token` itself and the fields that a local target does not allow; a malformed `vault:` reference counts too. `vault.address`, when set, is an `http` or `https` URL with a host, an optional port from `1` to `65535`, an optional path `/` and without user information, query and fragment; only the first broken rule is reported, without the address. An `http` address gives the warning `vault token is sent in clear text`. `vault.token` is not a `vault:` reference, `vault.timeout` is above zero and `vault.ca_file`, when set, is an absolute path.
- `storage.name` is not empty and not `ssh` in any letter case. `storage.url` has a form that duplicacy creates a storage from: an absolute path, such as `/srv/backup`, or `flat://` or `samba://` followed by an absolute path, such as `flat:///srv/backup`, for a local storage that is not the root directory; or a URL `<type>://[<user>@]<host>[/<path>]` of the type `sftp`, `sftpc`, `s3`, `s3c`, `minio`, `minios`, `wasabi`, `dropbox`, `b2`, `b2-custom`, `azure`, `acd`, `gcs`, `gcd`, `one`, `odb`, `hubic`, `swift`, `webdav`, `webdav-http`, `fabric`, `storj` or `smb` in lower case, such as `b2://bucket/prefix` or `sftp://user@host/path`. `sftp` and `sftpc` need a path, `azure` a container, such as `azure://account/container`, `webdav`, `webdav-http` and `smb` a user, `smb` a share followed by `/`, such as `smb://user@host/share/` or `smb://user@host/share/path`, and `b2-custom` a bucket after the download host, such as `b2-custom://host/bucket`; the values of the host and the port are not checked, an empty host is a form error, and a path of `sftp` and `sftpc` is not made of slashes only. The user information has no password, an empty one included, and a colon in the user, such as the Swift name `tenant:user`, counts as a password and is rejected: the password of a user is a key of `storage.keys`, such as `ssh_password`. Only the first broken rule is reported, the URL is never logged. `storage.snapshot_id` matches `^[A-Za-z0-9_-]+$`, `storage.password` is required, `storage.threads` is at least `1`, and every key of `storage.keys` and its value are not empty.
- With a valid `storage.url`, `storage.keys` has only the keys of its type, named without the prefix of `storage.name`, and all the required ones: `b2` and `b2-custom` require `b2_id` and `b2_key`; `s3`, `s3c`, `minio` and `minios` – `s3_id` and `s3_secret`; `wasabi` – `wasabi_key` and `wasabi_secret`; `azure` – `azure_key`; `gcs` – `gcs_token`; `gcd` – `gcd_token`; `dropbox` – `dropbox_token`; `acd` – `acd_token`; `hubic` – `hubic_token`; `swift` – `swift_key`; `webdav` and `webdav-http` – `webdav_password`; `fabric` – `fabric_token`; `storj` – `storj_key` and `storj_passphrase`; `smb` – `smb_password`; `one` – `one_token` with the optional `one_client_id` and `one_client_secret`, `odb` – `odb_token` with the optional `odb_client_id` and `odb_client_secret`. `sftp` and `sftpc` take the optional `ssh_password`, `ssh_key_file` and `ssh_passphrase`, a local storage takes no keys. A missing required key is reported at its path, such as `storage.keys.b2_id`, at the key `keys` or `storage`, and a key of another type or `password`, which is `storage.password`, at the key itself. `ssh_key_file`, `gcs_token`, `gcd_token`, `acd_token`, `hubic_token`, `one_token` and `odb_token` hold paths of files: an `env:`, `vault:` or `plain:` reference gives the path, while a `file:` reference gives the content of its file. The values of the keys and the storage itself are not checked, nor is the length of `storage.password`: duplicacy requires a storage password of at least 8 bytes when it creates the storage.
- Every element of `prune.keep` is `n:m` without spaces: keep one snapshot every `n` days for the snapshots older than `m` days, `n` of `0` removes them. Both numbers fit an integer, `m` is at least `1` and strictly decreases along the list, while `n` is not ordered; an element gets at most one problem. The format is always checked, a non-empty `prune.keep` is required when `prune.enabled` is set; `prune.threads` is at least `1`. The command `prune` requires a non-empty `prune.keep` also when `prune.enabled` is not set: without it `prune`, `--dry-run` included, logs `level=ERROR msg="invalid configuration"` with the fields `file`, `line` and `column` of the value or of the nearest present key, `path=prune.keep` and `error="required by the command prune"` before the secrets are resolved and exits with `2`. `prune.exclusive: true` gives the warning `exclusive prune removes the chunks at once, it is safe only when nothing else uses the storage`: an exclusive prune deletes the unreferenced chunks at once instead of keeping them as fossils, so it must run only while no backup of another instance or computer writes to the storage.
- `check.every` is not negative and is above zero when `check.enabled` is set; `check.test_restore_bytes` is not negative, `0` is allowed.
- An empty or missing `targets` gives the warning `no targets configured`. Every target has a `name` that matches `^[A-Za-z0-9_][A-Za-z0-9_.-]*$`, so `.`, `..` and a name starting with `.` or `-` fail, unique among the targets, and a `transport` of `local` or `ssh`. A target without sources gives the warning `target "<name>" has no sources`.
- An `ssh` target requires `host`, `user` and `known_hosts`, an absolute path; `port` is from `1` to `65535`, `connect_timeout` is above zero and `auth` is a non-empty list of `agent`, `key` and `password` without repeats. `key` is required when `auth` has `key` and `password` when it has `password`; a `key` or a `password` without its method is allowed, a non-empty `key_passphrase` requires `key` in `auth`.
- A `local` target has none of `host`, `user`, `port`, `auth`, `key`, `key_passphrase`, `password`, `known_hosts` and `connect_timeout`, also through `<<`; every such field is reported at its key, an explicit `null` is allowed and `''` is not.
- Every source has an `id` that matches the pattern of `name` and is unique inside its target; the problems of the source type are reported too; the only source type is [`files`](#files-source). A repeated `name` or `id` is reported at the key of every repeat after the first, an empty one only as `required`.
- The `hooks` of targets and sources follow the rules of [Hooks](#hooks).
- Every secret reference has the syntax of its prefix below, except the fields that a local target does not allow, a `vault:` reference in `vault.token` and the keys of `storage.keys` rejected as keys of another type or `password`; a broken reference is reported without its value.

### Secrets

A secret field – `vault.token`, `storage.password`, the values of `storage.keys`, `targets[].key`, `targets[].key_passphrase`, `targets[].password` and the secret fields of the sources – holds a reference:

- `plain:<value>` – the value itself;
- `env:<NAME>` – the environment variable `NAME`;
- `file:<absolute path>` – the content of the file without the surrounding whitespace;
- `vault:<mount>/<path>/<key>` – the key of a secret of the Vault KV version 2 engine at `vault.address`;
- a string without a prefix is taken as `plain:` with the warning `value without prefix is treated as plain`, so a typo in a prefix, such as `evn:X`, gives a plain value with this warning.

The commands `init`, `backup`, `prune`, `check`, `verify` and `list`, also with `--dry-run`, resolve every reference after the validation and before anything else; `config validate --resolve` does the same after the validation, while `config validate` without the flag and `config show` do not resolve. The reference in `vault.token` is not resolved with them: the Vault client resolves it at the first `vault:` reference, so without `vault:` references `vault.token` is not read and Vault gets no request. The references are resolved one by one in a fixed order of the fields of the configuration, which does not depend on the order of the sections in the file, a value is read once per run and is never written to the log or the output, while a failure is not remembered, so a later request of the same reference reads its source again; the Vault client below has two exceptions:

- `plain:` and a string without a prefix give the value as it is;
- `env:` gives the value of the variable as it is, the surrounding whitespace included; a variable that is not set or is empty is an error;
- `file:` gives the content of a regular file or of a link to one, such as a file in `/run/secrets`, without a leading UTF-8 byte order mark and the surrounding whitespace, a trailing CR included; a directory, a device, a named pipe, a socket, a file larger than 65536 bytes and a file that is empty after the trimming are errors;
- `vault:` reads the key from the Vault KV version 2 engine at `vault.address` with the token of `vault.token`: an `env:`, `file:` or `plain:` reference or a string without a prefix. An empty token and a token with a byte other than the printable ASCII characters from `0x21` to `0x7e` are errors that name neither the token nor its byte; as `env:` keeps the value as it is, a trailing newline or a space in the variable is an error too, while `file:` trims the surrounding whitespace. One client serves the run and makes its requests one at a time; `vault.timeout`, `30s` by default, limits one attempt of a request as a whole: the connection, TLS, the response headers and the body. A missing secret, a missing key, an empty or non-string value, a response body larger than 1 MiB (1048576 bytes), a failed connection and a response other than `2xx`, such as `vault returned 403`, are errors; redirects are not followed, so a `3xx` response is the error `vault returned <code>` too. The errors name the path of the secret but never the URL, the token or the body of the response; the error of a failed connection may name the host and the port. A failed connection, a timeout of an attempt and a `429` or `5xx` response are retried on the schedule of `global.retry`: its `max_retries_time` limits the wait between the attempts of one request, the time of the attempts is not counted, and the header `Retry-After` is ignored. The other errors are not retried: `403`, `404`, a `3xx` response and any other response outside `2xx` except `429` and `5xx`, a failed verification of the certificate, an `https://` address on a port that serves plain HTTP and a response body larger than 1 MiB, the error `vault response is too large`. Every failed attempt that is retried, the last one included, is logged as `level=WARN msg="vault request failed"` with the fields `operation`, such as `vault read depot/mega-doub/prod` for `vault:depot/mega-doub/prod/<key>`, `attempt`, the number of the attempt from 1, and `error`, which names neither the URL nor the token. A request that runs out of the retries on a failed connection, a timeout, `429` or `5xx`, also when the retries are disabled, is remembered for the run: Vault counts as unavailable, and the other `vault:` references get the same error at once without a request, so the budget is spent once per run. A cancellation of the run during a request or the wait between the attempts stops it with the exit code `4` and is not remembered. The proxy and the trusted certificates come from the environment: `HTTP_PROXY` for an `http://` address, `HTTPS_PROXY`, `NO_PROXY` and their lower-case forms, `SSL_CERT_FILE` and `SSL_CERT_DIR`; requests to loopback addresses bypass the proxy. For an `https` address the client uses TLS 1.2 at least and never turns the verification of TLS off, and `vault.ca_file` adds the certificates of its file to these trusted certificates; with an `http` address the client neither reads nor uses `vault.ca_file` at run time. `config validate` without `--resolve` checks only that the path of `vault.ca_file` is absolute, whatever the scheme of the address. For an `https` address the file is read when the client is created at the first `vault:` reference, after the token has resolved, so with an unresolved token the file is not read and its errors show only after the token is fixed, and it is parsed with Go `encoding/pem` and `crypto/x509`: it is a regular file of at most 1 MiB (1048576 bytes) with a leading UTF-8 byte order mark dropped, every PEM block that `encoding/pem` decodes is a `CERTIFICATE` without headers that parses, at least one block is there and only whitespace follows the last decoded block. Anything else is an error: a missing file, a file that is not regular or is larger than 1 MiB, a file without certificates, another type of a block, a block with headers, a certificate that does not parse and other data after the last block. The error of a block names its number, counted from 1 over the blocks that `encoding/pem` decoded only; for a block of another type it quotes the first 64 characters of the type with the escapes of Go `%q`, so an ASCII control byte takes four characters and another escaped character up to ten, and for a certificate that does not parse it adds the error of `crypto/x509`, which may quote a field of the certificate, such as a name or a URI. Apart from the type and the error of `crypto/x509`, no error quotes the content of the file, the base64 body of a block included. `encoding/pem` skips without an error everything it does not decode as a block, and the certificates of such a block are not added to the trusted ones: text before and between the blocks, a block with broken base64, a block with other text on its `-----BEGIN` or `-----END` line, as when two files are joined and the first does not end with a newline, a `-----BEGIN` line with a tab instead of the space, and lines separated by a byte other than `\n`, such as `\r` alone; a leading byte order mark is dropped only at the start of the file. An error comes only when no decoded block follows the skipped content: `no certificates found` or `trailing data after block N`. A certificate that did not get into the pool shows up as a TLS verification error when connecting to Vault only if the Vault server requires that certificate. The client is created once per run, and a failure to create it – the token does not resolve, `vault.ca_file` is broken or the system certificates fail to load – is remembered for the run: the other `vault:` references get the same error without a new attempt, an exception from the rule that a failure is not remembered, like the unavailable Vault above.

Every reference that fails is logged at once as a separate record `level=ERROR msg="secret resolution failed"` with the fields `path`, `kind` (`plain`, `env`, `file` or `vault`), `file` (absolute path), `line` and `column` of the value and `error`, which names the variable or the path but never the value, ordered by position, and the exit code is `2` with nothing in stdout. A failure of the token of Vault is logged once as a record with `path=vault.token`, the `kind` of the reference of the token, the position of its value and the full error, and every `vault:` reference that it fails gets a record with the short error `vault token is unresolved`; a failure of `vault.ca_file` or of the system certificates is logged with its full error at every `vault:` reference. When every reference resolves, `level=INFO msg="secrets resolved"` is logged with the number of the references in the field `count`. A boolean flag with a value is written as `--resolve=false` or `--dry-run=false`: `--resolve false` gives an extra argument and the exit code `2`.

## Collection

`mega-doub backup` collects the data of `targets` into `global.copy_dir` before the backup, see [Storage](#storage). The data of a source goes to `<copy_dir>/<target>/<source>`, the `name` of the target and the `id` of the source. The targets run in parallel up to `global.parallel_targets`, the sources of a target up to `global.parallel_sources`.

- Without targets nothing is collected and the run writes no records of the collection: it goes on with the steps of `backup`, see [Storage](#storage).
- A failed source or target does not stop the run: its data stays in the copy directory, but step 4 of `backup` removes the `.part` files, see [Storage](#storage). A skipped source is not a failure.
- After a failed source or target, or with a marker of a hook left, the run exits with `1` when the backup and, with `prune.enabled`, the prune succeed, see [Exit codes](#exit-codes).
- An entry of `global.copy_dir` or of the directory of a target without a target or a source in the configuration stays in the copy directory, except `.part` files that step 4 of `backup` removes, see [Storage](#storage).

A signal or `global.timeout` during the collection stops it, and the run removes no `.part` files, does not back up and exits with `4`.

- A program on the host of mega-doub gets `SIGTERM` to its process group and `SIGKILL` 10 seconds later.
- When mega-doub itself gets `SIGKILL`, its programs on this host get no signal, since each runs in its own process group, and run to their end.
- Under systemd the default `KillMode=control-group` stops them together with the unit; after a run from cron the next run may meet the old `rsync` still writing into the copy directory.
- Under `sudo` only the command that `sudo` starts gets the signals: its descendants that run as root, and the command itself when it ignores `SIGTERM`, may outlive the stop.
- On an `ssh` target only the remote program of the session gets the signals, its children are not tracked.

The collection logs these records, the values of the secrets of the storage in the fields `error`, `reason` and `text` replaced with `***`:

- `level=INFO msg="collection started"` with `run_id`, the identifier of the run, and `targets`;
- `level=INFO msg="source completed"` with `target`, `source`, `duration_ms`, `bytes`, `files` and `warnings`, then `level=WARN msg="source warning"` with `target`, `source` and `text` for every warning;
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
- The transport connection has `parallel_sources + 1` service and `max(1, 10 - service)` data sessions. From 9 parallel sources the sum exceeds 10, the default `MaxSessions` of `sshd`, which must be raised.
- The transport logs `level=INFO msg="ssh connected"` with `host`, `port` and `user`, and `msg="ssh keepalive failed"` at `DEBUG` with `host`, `port` and `error`; a lost connection shows in the errors of the commands.
- A method of `auth` that is not ready is skipped with `msg="ssh auth method skipped"` and the fields `method` and `reason`: at `DEBUG` for an agent without a socket, at `WARN` for a broken key or password.

## Files source

The source type `files` is the only one: it copies the paths of its target into `<copy_dir>/<target>/<source>` with the `rsync` of the system. It needs `rsync` on the host of mega-doub and on the target, and the OpenSSH client `ssh` on the host of mega-doub for an `ssh` target.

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
- `key` is written to a file with the mode `0600` in a directory `files-*` with the mode `0700` in `global.state_dir`, passed as `IdentityFile` and removed after `rsync`; after a crash of mega-doub the directory stays there.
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

## Hooks

A target and a source of any type take the key `hooks`: the optional programs `pre`, `renew` and `post`, which freeze the data around the collection, and `max_freeze`. The sources of a target run inside the hooks of the target.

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
- `renew` without `post` and `max_freeze` without `pre` give warnings.
- A problem names its path, such as `targets[0].sources[1].hooks.renew.every`.

`config show` prints `hooks` only where they are given, with the defaults of the fields of every hook filled in, except `every`. It prints `command` and `env` as they are written, so a secret must not be an argument of `command`.

### Phases

`backup` runs `pre` of a target before its sources and `pre` of a source before its work. The sources of a target run in parallel up to `global.parallel_sources`, so the work of one source may start before `pre` of another. With `pre`, `post` runs at the end of the freeze window, see below, which may come before the end of the work; without `pre`, `post` runs after the work. The backup of the copy directory follows the collection.

- A target or a source without `pre`, `renew` and `post` runs without hooks and markers.
- A failed `pre` runs `post` if it is set, fails its target or source; the exit code is `1` when the revision is created, see [Exit codes](#exit-codes).
- A failed `pre` of a target fails its sources that have not run, and a stop by the hooks of a target fails its running sources.

The freeze window lasts from the end of `pre` to the start of `post`; without `pre` there is no window and `post` runs after the work.

- A source with `pre` that reports its read data starts the end of its window: a running `renew` ends first, then the window ends and `post` begins, if it is set.
- That source releases its target after `post`, or at the end of the window without `post`.
- A source without `pre` that reports its read data releases its target at once; its `post`, if set, runs after the work.
- A source that ends its work without a report runs `post`, if set, and then releases its target; without hooks it releases it at once.
- When each source has released a target with `pre`, the end of its window starts the same way: a running `renew` ends first, then the window ends and `post` begins, if it is set.
- A long read does not keep the target frozen only for a source that reports; any other source holds it to the end of its work.

`renew` runs on the grid of its interval from the end of `pre`, a tick during a running `renew` is skipped, and an attempt starts only when its `timeout` fits into the rest of the interval. `post` waits for a running `renew` to end.

A failed `renew` and a window longer than `max_freeze` end the window fail-closed: the work is canceled, `post` runs at once and the target or the source fails.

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

A lock bound to a database session can not be a shell hook, it ends with the client that the hook starts. `FLUSH TABLES WITH READ LOCK` ends when the client exits, and `pg_backup_start()` and `pg_backup_stop()` of PostgreSQL 15 run in one connection: the freeze providers of the next stages serve such locks.

### Records of the hooks

The field `source` is left out for a target.

- `level=INFO msg="hook output"` with `target`, `source`, `phase`, `stream` and `line` for every line of the output that is not a command;
- `level=WARN msg="hook warning"` with `target`, `source`, `phase` and `text`;
- `level=WARN msg="hook failed"` with `target`, `source`, `phase`, `attempt` and `error` before a retry, `level=ERROR` after the last attempt, none for a `post` after a stop of `backup`;
- `level=INFO msg="freeze window"` with `target`, `source` and `freeze_ms`;
- `level=ERROR msg="freeze window exceeded"` with `target`, `source`, `freeze_ms` and `max_freeze`;
- `level=ERROR msg="lease renewal failed"` with `target`, `source` and `error`;
- `level=WARN msg="marker recovered"` with `target`, `source` and `marker`, the path of the marker;
- `level=ERROR msg="marker recovery failed"` with `target`, `source`, `marker` and `error`, or with `error` only for a directory of the markers that can not be read.

## Storage

`mega-doub init` initializes the storage of `storage.url` as `duplicacy init` does without flags: a storage without a config gets a config encrypted with `storage.password` with the default chunk sizes of duplicacy and the subdirectories `chunks` and `snapshots`, and the run logs `level=INFO msg="storage initialized"`; a storage that has a config is only opened with the password and stays as it is, and the run logs `level=INFO msg="storage already initialized"`, so a repeated `init` changes nothing. Both records have the fields `instance` and `storage`, the URL of the storage without the password of its user information, and the exit code is `0`. duplicacy requires a storage password of at least 8 bytes when it creates the config. Without `--dry-run`, `init` logs `level=INFO msg="secrets resolved"` and `level=INFO msg=command` as the stubs do, prints nothing to stdout, takes the run lock, see [Output](#output), and opens the storage with `storage.threads` threads; it does not create or change `global.copy_dir`, while `global.state_dir` gets the file `lock` and the subdirectory `duplicacy` with the settings of duplicacy. With `--dry-run` it behaves as the stubs with `--dry-run` and touches neither the lock, nor `global.state_dir`, nor the storage.

Every attempt of `init`, `backup` and `prune` to open the storage that fails with a transient error, such as a refused connection, is logged as `level=WARN msg="storage request failed"` with the fields `operation`, `storage init <storage.name>` for all three commands, `attempt` and `error` and is retried on the schedule of `global.retry`. A failure of the opening – a wrong password, a config that cannot be read, a permanent error of the storage or the retries running out – is logged as `level=ERROR msg="storage operation failed"` with the fields `operation`, `init` for `init` and `open` for `backup` and `prune`, `id`, the log ID of duplicacy when the error comes from duplicacy, and `error`, the full error with its cause and the values of the secrets replaced with `***`, and the exit code is `3`. A signal or `global.timeout` during the opening stops the wait between the attempts at once, but an attempt that is already running is not interrupted: the run waits for it to return and holds the run lock meanwhile, then exits with `4` and the record `interrupted` or `timed out` instead of `storage operation failed`, so a storage that has accepted the connection and does not answer may delay the exit.

The limits of `duplicacy init` stay: the first initialization of a shared storage must be made once and from one host, and a backend that answers an error with a missing config gets its config overwritten, which makes the old content unreadable: S3 and S3C on the statuses 403 and 404, Azure on an error with 404 in its text, and Storj on any error. A run whose attempt writes the config and then fails with a transient error before the write is confirmed, such as a lost response of the upload or a dropped connection while a subdirectory is created, finds the config at its next attempt, creates the missing subdirectories and logs `storage already initialized`. A run that stops after the config is written and before the subdirectories are created – by a signal, `global.timeout`, the retries running out or a permanent error – leaves the config without them, and a later `init` finds the config and does not create them, as `duplicacy init` does not: they have to be created by hand.

`mega-doub backup` and `mega-doub prune` need an initialized storage: run `init` once, then `backup`. Without `--dry-run` each of them:

- logs `level=INFO msg="secrets resolved"` and `level=INFO msg=command` and prints nothing to stdout;
- takes the run lock, see [Output](#output), and opens the storage without initializing it, with the larger of `storage.threads` and, when the run prunes, `prune.threads` threads;
- puts the file `lock` and the subdirectory `duplicacy` into `global.state_dir`, as `init` does, and `backup` also the markers of the hooks, see [Markers](#markers);
- needs `global.state_dir` and `global.copy_dir` that do not overlap a local storage, see [Configuration](#configuration).

A storage without a config stays without one: the run logs `level=ERROR msg="storage is not initialized"` with the fields `instance`, `storage`, the URL as in the records of `init`, and `hint`, `run 'mega-doub init' first`, and exits with `3`; duplicacy may still create the empty directory of a local storage.

With `--dry-run` both behave as the stubs with `--dry-run` and touch neither the lock, nor `global.state_dir`, nor `global.copy_dir`, nor the storage.

`backup` works under the run lock in this order:

1. The post hooks of the markers that earlier runs have left are run, see [Markers](#markers), then a missing `global.copy_dir` and its missing parents are created with the mode `0700`; an existing directory keeps its mode.
2. With targets the storage is opened and the session of mega-doub is closed at once, but a backend connection, such as SFTP, may stay open to the end of the run; a failed opening stops the run before the collection.
3. With targets their data is collected, see [Collection](#collection).
4. The `.part` files are removed from the copy directory, also those that the sources of this run have left.
5. The storage is opened, with targets for the second time, the copy directory is backed up and, with `prune.enabled`, the storage is pruned.

The creation and the removal are the preparation of `global.copy_dir`. The removal takes every entry of the directory and its subdirectories whose name ends with `.part` in this letter case, an incomplete file of a source, unless it is a directory; the other entries stay.

The links inside the directory are not followed: a link with such a name is removed itself and its target stays, and a directory with such a name stays, while `global.copy_dir` itself may be a link to a directory, which duplicacy follows too.

The preparation removes files only in the directory that `global.copy_dir` is or links to, never through a link inside it, so a link right in that directory with an absolute target outside it, which duplicacy follows, keeps the `.part` files of its target, and they go into the revision.

When anything is removed, the run logs `level=INFO msg="partial files removed"` with the field `count`, also before a failure or a stop of the preparation.

Then it backs up the copy directory with `storage.threads` threads and the tag `storage.tag` as a new revision of `storage.snapshot_id` and logs `level=INFO msg="backup completed"` with the fields `instance`, `storage`, `snapshot_id`, `revision`, `files`, `bytes`, `new_chunks`, `new_bytes`, `uploaded_bytes`, `skipped` and `duration`, such as `1.5s`; a copy directory without files is a failure.

With `prune.enabled` the backup is followed by a prune.

`prune` prunes the revisions of `storage.snapshot_id` by `prune.keep` with `prune.threads` threads and `prune.exclusive` and logs `level=INFO msg="prune completed"` with the fields `instance`, `storage`, `snapshot_id`, `nothing_to_delete`, `deleted`, `fossilized`, `resurrected` and `failed`, the chunks that the prune has changed, and `duration`.

A failure of the preparation or of the backup is logged as `level=ERROR msg="storage operation failed"` with `operation=backup`, a failure of the prune with `operation=prune`, and the exit code is `3`; a failure of the backup or of the prune has the fields `id` and `error` as above, while a failure of the preparation has no field `id` and its `error` is the text of the file system error with the prefix `prepare copy directory:` and a space, in which the values of secrets are not replaced; when the backup succeeds and its prune fails, the record `backup completed` stays. A signal or `global.timeout` stops the preparation before its next entry and a backup or a prune at the next check of duplicacy with the exit code `4` and without `storage operation failed`; a backup or a prune that completes after them logs its record and exits with `4`, and a backup then does not start its prune.

## Output

`mega-doub config show` prints the configuration of the file that the commands use, except the overrides of `global.retry` from the environment, as one YAML document that starts with `---`: the defaults are filled in, the anchors and `<<` are resolved, the `templates` section is left out and a `local` target has no ssh fields. The keys follow the order of the configuration above and the keys of `storage.keys` are sorted, durations are written as `12h0m0s` and sizes as `1536K` or `256M`; a size that looks like a number is quoted, such as `'0'` or `'100'`, and is read back with or without quotes. The commands `check`, `verify` and `list` are stubs for now, and so are `init`, `backup` and `prune` with `--dry-run`: each checks the file the same way, resolves the secrets as described in [Secrets](#secrets), logs `level=INFO msg="secrets resolved"` and then `level=INFO msg=command` with the fields `command`, `config`, `dry_run`, `log_level`, `log_format`, `no_progress`, the effective values of the flags of the command and `enabled` for `prune` and `check`, and prints the same output. With `--dry-run` it then logs `level=INFO msg="dry run, nothing to do"` and exits with `0`, otherwise it logs `level=ERROR msg="command is not implemented yet"` and exits with `3`. `init`, `backup` and `prune` without `--dry-run` log the same records `secrets resolved` and `command` but print nothing, see [Storage](#storage). `mega-doub config validate` prints nothing to stdout and writes no `msg=command` record: it logs the warnings and the problems of the file, with `--resolve` the records of the secrets, and, for a valid file whose secrets resolve when `--resolve` is given, `level=INFO msg="configuration is valid"`. `mega-doub config show` does not resolve the secrets. Every command writes a record only when its level is not below the log level: `warn` leaves out the `INFO` records, `error` leaves out the warnings too. An invalid file and a secret that fails to resolve give no output, a failed write of the output and an output larger than the limit of 1 MiB (1048576 bytes) for a configuration file, which would not load again and is not printed, are logged as `level=ERROR msg="output write failed"` with the field `error` and give the exit code `2`.

The progress bar of `backup` goes to stderr next to the log records but not through the logger: its lines are not records and have no `level`, `msg` or JSON form. On a terminal the bar is redrawn in place, without one, as under systemd or cron, it is printed as lines of text from time to time, so `progress: []` is recommended for a run without a terminal; the log records stay the same. `init`, `prune`, the stubs and every dry run draw no bar; the field `no_progress` of the record `command` is `true` when `--no-progress` or `--no-progress=true` is given or `global.progress` is empty, whatever the value of the flag, and `false` only when `global.progress` is not empty and the flag is absent or `--no-progress=false`.

A run of `init`, `backup` or `prune` without `--dry-run` takes the run lock of its instance: the file `lock` in `global.state_dir`. The directory and its missing parents are created with the mode `0700`, an existing directory keeps its mode, and the file is created with the mode `0600`. The lock is a `flock` on the file held until the run ends, so the system releases it when a run is killed too; the file keeps the process ID of the last holder and a newline and is never removed. While one run holds the lock, another run of the same instance on the same host stops at once: it logs `level=ERROR msg="another run is in progress"` with the fields `lock`, the path of the file, and `pid`, the process ID read from the file, usually of the holder but right after the holder changes possibly of the previous run, or `0` when the file holds no valid number, and exits with `3`. A symbolic link or anything but a regular file in place of the lock file and any other failure to take the lock, such as a missing permission or `global.state_dir` under a regular file, fail the run: it logs `level=ERROR msg="lock failed"` with the fields `lock` and `error` and exits with `3`. The lock is released when the run ends; a failure to release it is logged as `level=WARN msg="lock release failed"` with the same fields and does not change the exit code. The lock does not cover other hosts that share the storage.

The output masks the secrets: a non-empty `plain:` reference and a value without a prefix become `plain:***`, while the `env:`, `file:` and `vault:` references are printed as they are. The output with `plain:***` is not meant to be run as it is: the value of such a secret becomes `***`. A password in the user information of `storage.url` or `vault.address`, an empty one included, is a problem of the validation, so a file with it is never printed. The user information ends before the first `/`, `?` or `#` after `://` and the password follows its first `:`, so these characters in a password must be percent-encoded, such as `%23` for `#`: otherwise the rest of the password is read as the host, the path, the query or the fragment and the password is not found. Secrets in the query or the fragment of a URL are not supported.

## Exit codes

- `0` – success:
  - help, version, a valid configuration for `config validate`, with `--resolve` only when all its secrets resolve, the output of `config show`, a dry run;
  - `init` that has initialized the storage or found it initialized, and a completed `prune`;
  - a completed `backup` with its prune if enabled, without failed sources and targets and without a marker of a hook left;
- `1` – a source or a target has failed or a marker of a hook is left, while `backup` has created the revision and completed the prune if enabled; see [Collection](#collection) and [Markers](#markers);
  - `source failed`, `target failed` and `marker recovery failed` tell the causes;
- `2` – invalid invocation or configuration: no command, unknown command or flag, extra argument, invalid flag value, unreadable or invalid configuration file, an environment variable of `global.retry` that does not parse, `prune` without `prune.keep`, a secret that fails to resolve, a collection that the runner refuses to start, a failed write of the output or an output larger than 1048576 bytes;
- `3` – a failure of the storage or of the run lock of `init`, `backup` and `prune`, also of the markers of the hooks of `backup`:
  - a failed operation of the storage, such as the preparation of `global.copy_dir` or a copy directory without files, or a storage that is not initialized;
  - another run of the instance holding the run lock or a failure to take it;
  - a directory of the markers of the hooks that can not be read, see [Markers](#markers);
  - also `check`, `verify` and `list`, which are not implemented yet;
- `4` – interrupted by a signal before or during the command, or stopped by `global.timeout` during `init`, `backup` or `prune`, the collection included;
- `5` and `6` are reserved for the failures of the protection and of the verification and are not returned yet.

When several codes apply, `4` wins over `3`, and `3` wins over `1`.

<!-- cspell:ignore acd askpass chown dependabot doub dparam duplicacy egid euid evn flock gcd gcs gdrive gofmt gonoproxy gonosumdb googledrive goprivate goproxy gotestsum groupmap hubic inplace keepalive keygen ldflags mapfile minio minios mktemp msgs2stderr odb pghost pgrep publickey rustfs sftpc smb sshd storj sudoers testdata testdox unzip usermap wasabi webdav -->
