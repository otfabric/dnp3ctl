# Architecture

dnp3ctl is one binary on [go-dnp3](https://github.com/otfabric/go-dnp3): the client commands are go-dnp3's master (`client.Client`), `server start` is go-dnp3's outstation (`server.Server`) serving a model, and `discover` sends link-layer probes. dnp3ctl implements no part of the protocol itself; it turns flags into go-dnp3 calls and their results into text, tables, JSON and exit codes.

## Packages

| Package | What it holds |
|---|---|
| `main` | Calls `cmd.Execute` and exits with its code; the version is set at link time |
| `cmd` | The root command, `version` and `completion`; `Execute` (the process: signals) and `Run` (args, stdout and stderr in, exit code out: what the tests drive) |
| `cmd/client`, `cmd/server`, `cmd/discover` | One Cobra command per subcommand: its help, its configuration struct and which functions of `internal/dnp` or `internal/station` it runs |
| `internal/config` | The configuration structs. A field's `flag`, `env` and `desc` tags make its flag, its environment variable and its help: one source for all three, checked against the README by docsync |
| `internal/runner` | The flow every command shares: parse `--format`, validate, run, write the result or the fatal error, and the exit code |
| `internal/dnp` | What the commands do with go-dnp3: the connection (`Dial`, `Session`), the requests of every client command, discovery, and the classification of go-dnp3's errors into kinds and codes |
| `internal/station` | The simulated outstation: the model (YAML or JSON), its validation, the go-dnp3 server behind it, controls, simulated values, files and uploads, several outstations behind one port (`Fleet`), and the queue of its event log |
| `internal/types` | The results and events, as they are written in JSON (docs/json-output.md) |
| `internal/format` | Text, table and JSON output, single results and streams (JSON Lines) |
| `internal/errs` | Typed errors: a kind (which gives the exit code, docs/exitcodes.md) and a stable code |
| `internal/buildinfo`, `internal/cli` | The version line; small Cobra helpers (completion, required flags) |
| `internal/stationtest`, `internal/leakcheck` | Test infrastructure: the simulated outstation on a loopback port, and the goroutine and descriptor checks ([TESTING.md](TESTING.md)) |

## A command, from start to end

1. `cmd.Run` builds the command tree. Each command's configuration struct takes its defaults from the environment first (`config.MustLoadFromEnv`); a variable that cannot be parsed stops dnp3ctl here, with exit code 3, before any command runs. The flags are then bound to the same struct (`config.RegisterFlags`): a flag on the command line wins.
2. Cobra parses the command line. An unknown flag, a missing required flag or a value a flag cannot hold is a usage error (exit code 2), rendered in the `--format` the command line asked for.
3. The command's `RunE` calls `runner.RunFormattedChecked` (one result) or `runner.RunStream` (`monitor`, `ping`, `server start`): `--format` is parsed, then the command's `Check…` function validates everything that can be checked without the network: addresses, flag combinations, key and password files, input files. A command that fails here has sent nothing (exit code 3).
4. The command dials the outstation (`dnp.Dial`): `--url`, `--ip` or `--listen` give the transport (TCP, TLS, UDP, a serial line, or the dual end point), and the connection flags become go-dnp3 options. One-shot commands turn off go-dnp3's automatic procedures (integrity poll on connect, time synchronization, restart handling): they send their request and nothing else. Each request has `--timeout`, retries included; go-dnp3 repeats only requests that are safe to repeat (`--retries`), never a control, a freeze, a restart or a write.
5. The result (`internal/types`) is written to stdout by `internal/format`. A fatal error is written once: the `error:` line on stderr, or the JSON error object on stdout with `--format json`. Its kind gives the exit code; a result that holds failures exits 7.

With `--debug`, `dnp.Tracer` (a go-dnp3 `Metrics`) prints every link frame and application fragment by its header (function, control bits, sequence, number of object headers; not the objects), and `dnp.DebugLogger` go-dnp3's own log lines, to stderr.

## `server start`

`internal/station` reads the models (`--config`, or the built-in demo), validates them, and builds one go-dnp3 outstation per model (`Station`), behind one listener, serial line or UDP socket (`Fleet`, `Run`). The outstation answers from a database of go-dnp3 that the model fills; controls act on the points the model names as their targets, simulated points change on a ticker, files are served from the model or from disk (relative paths through an `os.Root` of the model's directory), and uploads are kept in memory, with `uploads.dir` also on disk, within `uploads.max_files` and `uploads.max_bytes`.

Events (connections, requests, controls, files) are logged from go-dnp3's goroutines, which must not wait for stdout: they go into a queue of 1024 events that one goroutine writes. An event that finds the queue full is dropped and counted, and the next one carries the count (a `log-dropped` event). When the server stops, it waits at most 2 s for the queue to be written and at most 5 s for the outstations to close.

## Goroutines

dnp3ctl starts goroutines only in `internal/station`: one per serving loop (`Serve`, `ServeUDP`, `ServeConn`, `DialAndServe`), one per simulated point, the writer of the event queue, and one that closes the fleet within its limit. Each ends when the server stops; the tests check that none is left ([TESTING.md](TESTING.md)). Everything else, the connections of the client commands included, runs on go-dnp3's goroutines, which end with `Client.Close` and `Server.Close`. `Execute` registers for SIGINT and SIGTERM: a one-shot command ends with exit code 130, a streaming command ends its stream normally.

## Where the truth lives

| Question | Source |
|---|---|
| Commands, flags, environment variables | README.md, checked against the configuration structs by docsync |
| Exit codes, error kinds and codes | docs/exitcodes.md, `internal/errs` |
| JSON output | docs/json-output.md, `internal/types` |
| The outstation model | docs/server-config.md, `internal/station/model.go` |
| Protocol behaviour | go-dnp3 |
