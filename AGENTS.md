# mega-doub

## Go

- The code that needs duplicacy or rclone lives in `engine/`, the rest in `golang/`. `golang/` gets no imports of `duplicacy.invalid/v3`, of `github.com/rclone/rclone` or of the packages that come only with them.
- Before Go commands run `proxy="$(scripts/module-proxy.sh)" && export ${proxy}` and then `scripts/engine-mod.sh`.
- `scripts/module-proxy.sh` serves `duplicacy.invalid/v3` and `rclone.invalid`, the replacement of `github.com/rclone/rclone`, from file proxies: `GOPRIVATE` and `GONOPROXY` are never set for them, they turn the file proxies off.
- `scripts/engine-mod.sh` creates `engine/go.mod` and `engine/go.sum`: they are not edited or committed, and a dependency of `engine/` goes into the template of the script.
- After a change of `golang/go.mod` or of the imports of `engine/`, `scripts/engine-mod.sh` runs again.
- MegaLinter runs on a copy without `engine/go.mod` and `engine/go.sum`.
- The full check of the code is `scripts/tests/go-checks.sh`.
- Go code takes the product name, its derived values and the env variable prefix only from `golang/internal/project`; its test rejects string literals with the name elsewhere, except `_test.go` and `engine/integration`.

<!-- cspell:ignore duplicacy gonoproxy goprivate -->
