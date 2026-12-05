# mega-doub

## Go

- The code that needs duplicacy lives in `engine/`, the rest in `golang/`. `golang/` gets no imports of `duplicacy.invalid/v3` or of the packages that come only with it.
- Before Go commands run `proxy="$(scripts/module-proxy.sh)" && export ${proxy}` and then `scripts/engine-mod.sh`.
- `scripts/engine-mod.sh` creates `engine/go.mod` and `engine/go.sum`: they are not edited or committed, and a dependency of `engine/` goes into the template of the script.
- After a change of `golang/go.mod` or of the imports of `engine/`, `scripts/engine-mod.sh` runs again.
- MegaLinter runs on a copy without `engine/go.mod` and `engine/go.sum`.
- The full check of the code is `scripts/tests/go-checks.sh`.

<!-- cspell:ignore duplicacy -->
