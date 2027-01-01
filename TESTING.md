# Testing

| Command | What it does |
|---|---|
| `make check` | Formatting, staticcheck, golangci-lint, `go vet`, the 32-bit typecheck, govulncheck, the tests with the race detector, the coverage gates and docsync: what the pull request gate runs on linux/amd64 |
| `make test` | The tests with the race detector |
| `make test-386` | The tests as linux/386, where `int` has 32 bits (linux/arm/v7 is a release target); needs a linux/amd64 host, and has no race detector |
| `make test-cpu1` | The tests and the e2e suite of the binary on one processor (`GOMAXPROCS=1`, `-cpu 1`) |
| `make e2e` | Builds `bin/dnp3ctl` and runs it as a process (`e2e`, build tag `e2e`) |
| `make interop` | The commands against the reference outstations of [dnp3-interop](https://github.com/otfabric/dnp3-interop); needs Docker |
| `make fuzz` | Every fuzz target for 10 s (`FUZZTIME`); the targets are found, not listed |
| `make coverage coverage-pkg-check` | The coverage gates: 85 % of the statements of the module, and 85 % in each package |
| `make cross` | Typechecks the module, tests included, for linux/arm/v7 and linux/386 |

No test needs hardware or a serial port, and none was run against a field device.

## Prerequisites

Go 1.26 or later, a C compiler for the race detector, [staticcheck](https://staticcheck.dev), [golangci-lint](https://golangci-lint.run/) and [govulncheck](https://pkg.go.dev/golang.org/x/vuln/cmd/govulncheck) for `make check`. `make interop` needs Docker and pulls the images; it sets `DNP3CTL_REQUIRE_INTEROP=1`, so that a missing Docker fails the run. Without the variable, `go test -tags interop ./interop` skips.

## What each kind of test shows

| Kind | Where | The other side | What it shows |
|---|---|---|---|
| Unit tests | `internal/config`, `internal/dnp`, `internal/errs`, `internal/format`, `internal/runner`, `internal/types`, `internal/buildinfo`, `internal/cli` | none | That flags, environment variables, objects, ranges, times, keys and models are parsed as documented, that results are printed in each format, and that an error gets its kind, code and exit code |
| Command tests | `cmd` | the simulated outstation of `internal/station`, through `internal/stationtest` | That a whole command does what README.md, docs/json-output.md and docs/exitcodes.md say: output, JSON, exit code, and what the outstation has afterwards. **Not independent**: both ends are go-dnp3, so a mistake in how go-dnp3 reads the protocol is on both sides |
| End-to-end tests of the binary | `e2e` (build tag `e2e`) | `dnp3ctl server start` of the same binary | `main`, the exit codes of the process and the signal handling of `server start` |
| Interoperability tests | `interop` (build tag `interop`) | outstations of other implementations, in containers | That dnp3ctl and another implementation understand each other, for the commands in [Interoperability](#interoperability) |
| Fuzz targets | `internal/config`, `internal/dnp`, `internal/station` | none | That the parsers of flags, objects, ranges, values and models do not panic on any input |

The command tests run the real command tree through `cmd.Run` in the process, against an outstation on a free loopback port. They also cover:

- **Every client command rejects bad input before it sends anything.** `TestEveryClientCommandRejectsBadInput` takes the commands from the command tree, so a new one must be added to its table, and checks the exit code and the JSON error kind of an unknown flag, a missing required flag, a value a flag cannot hold, a flag combination that makes no sense, an unknown `--format` and an environment variable that cannot be parsed; the outstation must log no connection from any of them.
- **The examples of the README run.** `TestReadmeExamplesRun` runs every `dnp3ctl` line of the README's shell blocks against the simulated outstation (bounded with `--duration` or `--count`, on free ports, in a directory with the files they name). None may end as a usage error (2) or invalid input (3), and an example sent to the outstation must reach it.
- **Secrets are not printed.** `TestSecretsAreNeverPrinted` runs sessions with an update key and a file password, from a file and from the environment, accepted and refused, with `--debug` and in every format, and looks for the secret in the output as text and as hex. `TestKeyThatIsNotHexIsNotPrinted` does the same for a key that cannot be parsed.
- **Faults.** `cmd/chaos_test.go` puts a proxy between the command and the outstation that cuts, delays or silences the connection mid-request; `cmd/retries_test.go` shows that a control is sent once, also with `--retries`.
- **No goroutine and no descriptor stays behind.** `internal/leakcheck` tells goroutines apart by their IDs (not by their number) and, on Linux and macOS, counts open file descriptors (not the directory of `/dev/fd` it reads them from); a failure names each descriptor not open before, with its kind and, for a socket, its addresses. Every test with an outstation of `stationtest.Start` is checked when it ends, the outstation's own goroutines and those of the commands it ran included, and the tests of `cmd`, `internal/dnp`, `internal/station` and `internal/stationtest` fail as a whole when one is left at the end of the package. The receiver of `os/signal`, which runs as long as the process once `signal.Notify` started it, is started before the count. A fuzzing run is not checked: the engine keeps workers of its own.
- **A wait is for a condition**, not for a time: a test that needs another goroutine or process to have done something asks until it has (`eventually`, 30 s for a step that has to succeed), or waits for an event of the outstation (`stationtest.Station.Sync`). `make test-cpu1` shows that the tests do not need more than one processor.

## Platforms

The release ships linux/amd64, linux/arm64, linux/arm/v7, darwin/amd64, darwin/arm64, windows/amd64 and windows/arm64. CI runs the tests on:

| Platform | Job | Race detector |
|---|---|---|
| linux/amd64 | `ci` (go-ci), Go 1.26 and 1.27 | yes |
| linux/arm64 | `platforms` (`ubuntu-24.04-arm`) | yes |
| linux/386 | `bits32` (`make test-386`): 32-bit `int`, as on linux/arm/v7 | no |
| darwin/arm64 | `platforms` (`macos-latest`) | yes |
| windows/amd64 | `platforms` (`windows-latest`) | no |
| linux/amd64, one processor | `slow` (`make test-cpu1`), with the e2e suite | yes |

linux/arm/v7, darwin/amd64 and windows/arm64 are built by the release workflow, and their tests do not run: linux/386 stands in for the 32-bit `int` of linux/arm/v7. The tests of serial lines use an in-memory stream on every platform, never a port of the system.

## Interoperability

These are the only tests against implementations the project did not write. `make interop` runs `interop/interop_test.go` against the outstations of [dnp3-interop](https://github.com/otfabric/dnp3-interop) v0.13.4, pinned by digest: opendnp3 3.1.2, DSC go-dnp3 v0.11.0 and cB-Sigma dnp3 v0.3.2 with the baseline fixture, and dnp3py 0.6.0 with its own fixture, which leaves out what its outstation does not serve. `DNP3CTL_INTEROP_<NAME>_IMAGE` names another image. CI runs the suite on every pull request, on amd64 and arm64.

Against each, over TCP: `client poll` returns the binary inputs and counters of the fixture, `client read --object g30` its analog inputs, `client operate` of a binary output (direct) succeeds and `client read --object g10` reads the output back, `client time-sync` and `client ping` succeed, and an operate of an index the outstation does not have exits 6. Every other command, TLS, UDP, serial lines, Secure Authentication, file transfer and `server start` are tested against the simulated outstation only. What go-dnp3 itself is tested against, as master and as outstation, is in its [INTEROPERABILITY.md](https://github.com/otfabric/go-dnp3/blob/main/INTEROPERABILITY.md).
