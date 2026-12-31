# Process exit codes

`dnp3ctl` uses stable exit codes for scripting. A fatal error is rendered once: as one `error:` line on stderr, or as a single JSON `error` object on stdout when `--format json` is active. A usage error (exit code 2: an unknown command or flag, a missing required flag, a value a flag cannot hold) follows `--format` as well: dnp3ctl reads `--format` from the command line, or `DNP3CTL_FORMAT` for a command that has `--format`, even when the rest of the invocation cannot be parsed, and writes `{"error": {"kind": "usage", "code": "invalid_input", "message": ...}}` on stdout. An environment variable that cannot be parsed stops dnp3ctl before it knows the command (exit code 3, `invalid_input`); from v0.19.0 that error, too, is the JSON `error` object on stdout when `--format json` (or `--format=json`) is on the command line. `server generate-config --format` is the format of the model it writes, not of a result: its errors are always the `error:` line.

| Code | Meaning |
|------|---------|
| 0 | Success (`ExitOK`) |
| 2 | Usage (`KindUsage`): unknown command or flag, a missing required flag, a value a flag cannot hold, a command that changes an outstation without `--yes`. A flag that was removed (`--tls-insecure`, since v0.13.0) is reported with what replaces it |
| 3 | Invalid input (`KindInvalidInput`): a flag value, combination of flags, environment variable, key file or outstation model that does not make sense, or an environment variable that was removed (`DNP3CTL_TLS_INSECURE`, since v0.13.0). Nothing was sent |
| 4 | Transport (`KindTransport`): the connection cannot be made (refused, unreachable, TLS failure, serial port that does not open, an outstation that does not connect to `--listen` within `--timeout`), is lost, or the server or `--listen` cannot listen |
| 5 | Timeout (`KindTimeout`): the outstation did not answer a request, a link frame or a confirmation in time |
| 6 | Refused or protocol error (`KindRefused`, `KindProtocol`): the outstation refused the request (IIN2 error bits, a control status other than `SUCCESS`, a refused file operation, a failed secure authentication), or violated the protocol |
| 7 | Partial success (`ExitPartial`): a **valid** result was written to stdout, and it holds failures: a poll or read the outstation answered with values while it also reported an error in its IIN, a direct operate of several controls of which some were refused and the others executed, or a failed measurement of `client ping` |
| 10 | Output / internal (`KindOutput`, `KindInternal`): the result could not be written, or something unexpected happened |
| 130 | Interrupted (`KindInterrupted`): Ctrl-C, SIGTERM or SIGHUP (not on Windows) before a one-shot command had its result |

**Kind vs code:** `kind` drives the exit code; `code` in the JSON error object is stable for machines. Do not parse the human `message`.

| `kind` | `code` values |
|--------|---------------|
| `usage` | `invalid_input`; `confirmation_required` for a command that changes an outstation given without `--yes` |
| `invalid_input` | `invalid_input`, `invalid_format`, `invalid_url`, `invalid_flag_combination`, `invalid_config`, `invalid_key`, `input_file_open_failed`, `output_file_create_failed` |
| `transport` | `transport_connect_failed`, `transport_tls_failed`, `connection_lost`, `listen_failed` |
| `timeout` | `request_timeout` |
| `refused` | `no_func_code_support` (IIN2.0), `object_unknown` (IIN2.1), `parameter_error` (IIN2.2), `already_executing` (IIN2.4), `command_refused` (a control echoed with another status than `SUCCESS`; the message names it), `file_refused`, `authentication_failed` |
| `protocol` | `protocol_violation`, `request_busy` |
| `output` | `json_encode_failed`, `table_render_failed`, `output_write_failed`, `output_file_write_failed`, `output_file_create_failed` |
| `internal` | `internal_unexpected` |
| `interrupted` | `context_canceled` |

**Partial exit:** only after a success payload was written. A failure to connect, to validate or to write is fatal and uses the codes above, never `7`. A poll or read that the outstation refuses without returning any value is fatal (`6`), not partial.

**Streaming commands:** `client monitor`, `client ping` and `server start` write one record at a time. Stopping them with Ctrl-C (SIGINT), SIGTERM or SIGHUP ends the stream normally and does not change the exit code. `client ping` keeps measuring after a failed measurement, which it reports as a record carrying an `error`, and exits `7` when at least one failed; a measurement that fails because the connection is gone ends it with the fatal code of that error. `client monitor` exits `0` when it ends by `--count`, `--duration` or a signal, and `4` when the connection is lost and `--no-reconnect` is set.

**Commands that change an outstation:** `client operate`, `client time-sync`, `client restart`, `client unsolicited`, `client assign-class`, `client freeze`, `client write-attribute`, `client write-deadband`, `client manage`, `client clear-restart`, `client file put` and `client file rm` need `--yes`, as does `client monitor` with a `--time-sync` other than `auto` (the default) and `none`: without it they exit `2` (`confirmation_required`) and send nothing. They validate everything before sending, before they look for `--yes`: an invalid invocation exits `3`, with or without `--yes`, and has sent nothing. A refusal by the outstation exits `6`, a missing answer `5`. Controls, freezes, restarts and file writes are never sent a second time, also not with `--retries`; after a timeout (`5`) a control may or may not have been executed.

**`--listen` over TLS:** without `--tls-ca` exits `3` (`invalid_flag_combination`) and does not listen: the outstation's certificate is always verified, and a TLS server has no system roots to verify it against.

**`--debug`:** adds the frame trace and, after a fatal error, the chain of causes (`cause: …` lines) on stderr. It does not change stdout or the exit code.

**Broadcasts:** `client operate --broadcast` and `client freeze --broadcast` exit `0` once the request is sent: nobody answers a broadcast, so neither a refusal nor a missing answer can be reported. Each outstation sets IIN1.0 BROADCAST in its next response; poll to see it. `--broadcast` with secure authentication configured exits `3`: it could not be authenticated. `--broadcast` and `--outstation` both on the command line exit `3` (`invalid_flag_combination`) and send nothing. An `--outstation` on the command line wins over `DNP3CTL_BROADCAST`: the request goes to that outstation, is answered, and exits as any request to one outstation does, with a notice on stderr that the variable was not used. To broadcast, give `--broadcast` (or `DNP3CTL_BROADCAST`) without `--outstation` on the command line.

**Organisation table:** these codes follow the OT Fabric CLI exit-code table. dnp3ctl does not use `1`, `8` and `9`: they keep their organisation meaning and are not reused for anything else.

**Format variable:** `DNP3CTL_FORMAT` is the name to use; `DNP3CTL_OUTPUT_FORMAT` stays accepted. When both are set, `DNP3CTL_FORMAT` wins.
