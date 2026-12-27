# Contributing

This project follows the [umpty handbook](https://github.com/umpty/handbook). Read `process.md` there before the first change.

```sh
make check
```

runs the lint, tests and audit of CI. `make fmt` formats. A change is ready when `make check` passes.

## Requirements

- [Go](https://go.dev/dl/); the toolchain is pinned in `.go-version` and `make` fetches it
- make and `jq`
- A C compiler, which the race detector needs on Linux and Windows
- `make setup` installs the remaining tools into `.tools`

## Longer tests

- `make extra` kills the server sixty times under load, measures the budgets of the [brief](docs/brief.md#budgets) and fuzzes what reads the bytes of strangers. With `FORMBOX_SMALL_DISK=<directory on a file system of 16 MB>` it also fills a disk.
- `make screens` opens every page in three browsers in a container, with and without scripts.
- `make spam` downloads public collections of messages, about 150 MB, and [measures the filter](docs/spam.md). `make learn` makes a new `internal/spam/words.bin` from them.
- `make mail` sends to Postfix and to Exim, each in a container, with wrong passwords, wrong certificates and without encryption.
- `scripts/strangers.sh <commit>` runs the attacks of `cmd/formbox/strangers_test.go` on any version, in a container.

The workflow `extra` runs the first four on every pull request that changes the program.

## Deviations

- `.github/dependabot.yml` is not managed, because it also moves the digest of the container image.
- The tests in `cmd/formbox` import no package of the program. Go would not count what the built program covers.
- `internal/spam/words.bin` is a binary file. `docs/spam.md` says what it was made from, and `make learn` makes it again, up to rounding on another processor.
