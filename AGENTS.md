# mega-doub

## Go

- Before any Go command, run `proxy="$(scripts/module-proxy.sh)" && export ${proxy}` in the root of the repository: the script writes `go.work` and prints `GOPROXY` and `GONOPROXY`.
- The script writes `go.work` and Go may write `go.work.sum`; git ignores both, so do not edit or commit them.
- Do not add `duplicacy.invalid/v3` to `golang/go.mod`: the fork comes only from `go.work`.
- In `golang/`, run only `go mod tidy -e`, because a plain `go mod tidy` fails on purpose.
- Add a new dependency with `go get module@version` in `golang/`, then run `go mod tidy -e`.
- The full check of the module is `scripts/tests/go-checks.sh`.

<!-- cspell:ignore doub duplicacy gonoproxy goproxy -->
