# Limitations

What dnp3ctl does not do, and what it has not been shown to do. The protocol is go-dnp3's: what go-dnp3 implements and has verified, clause by clause, is in its [LIMITATIONS.md](https://github.com/otfabric/go-dnp3/blob/main/LIMITATIONS.md) and [INTEROPERABILITY.md](https://github.com/otfabric/go-dnp3/blob/main/INTEROPERABILITY.md).

## Scope not implemented

- **Secure Authentication v5:** the update key change and user management (IEEE 1815-2012 clause 7) are not implemented, in the client commands or the simulated outstation ([SECURITY.md](SECURITY.md#secure-authentication-v5)). SAv5 authenticates requests and does not encrypt them.
- **Broadcasts cannot be authenticated:** `--broadcast` with Secure Authentication is refused (exit code 3), and the result of a broadcast is not reported, as nobody answers one ([README.md](README.md)).
- **The simulated outstation is a simulation.** It serves the model of `server start` and executes controls on its simulated points; it is no replacement for a device and has not been run through a certification procedure.

## Verification

- **Against other implementations:** `make interop` runs `client poll`, `client read`, `client operate`, `client time-sync` and `client ping`, over TCP, against the outstations of opendnp3 3.1.2, DSC go-dnp3 v0.11.0, cB-Sigma dnp3 v0.3.2 and dnp3py 0.6.0 in the images of [dnp3-interop](https://github.com/otfabric/dnp3-interop) v0.13.4 ([TESTING.md](TESTING.md#interoperability)).
- **Against the simulated outstation only:** every other command, and TLS, UDP, serial lines, the dual end point, Secure Authentication, file transfer and `server start`. Both ends are then go-dnp3, so a mistake in how go-dnp3 reads the protocol would be on both sides. go-dnp3's own interop suite covers more of these against other stacks, as master and as outstation.
- **Not verified against:** field devices, and commercial or certified stacks. No test needs hardware or a serial port.
- **Certification:** none. dnp3ctl has not been through a DNP Users Group conformance procedure; the dnp3c run of go-dnp3's outstation is not a certification.

## Resources

- `client file get` writes the file to a temporary file on disk as it arrives and renames it to the output once the transfer completed, so its memory does not grow with the file. The size the outstation announces in its answer to OPEN_FILE bounds the transfer (go-dnp3 refuses octets beyond it), but a size of 0 or 0xFFFFFFFF, which mean no size, does not: such a file takes disk space as long as the outstation sends it, within `--timeout`. With `--output -` the temporary file is in the temporary directory of the system (`TMPDIR`), which must be writable, and the content goes to stdout once the transfer completed. A SIGKILL, or a power loss, can leave a `.dnp3ctl-get-*.part` file behind; Ctrl-C, SIGTERM and SIGHUP remove it.
- `discover` refuses to probe more hosts than its safety cap without `--force-large-scan`.

## Timing

dnp3ctl gives no real-time guarantee. `--timeout` bounds the connection and each request, retries included, and `--response-timeout` each response fragment; a command on a loaded machine may take longer than an outstation's own timers allow. The tests do not depend on the speed of the machine (`make test-cpu1` runs them on one processor).

## Platforms

| Platform | Released | Tests run in CI |
|---|---|---|
| linux/amd64 | yes | yes, with the race detector |
| linux/arm64 | yes | yes, with the race detector |
| linux/arm/v7 | yes | no: built only; linux/386 runs the tests with a 32-bit `int` in its place |
| darwin/arm64 | yes | yes, with the race detector |
| darwin/amd64 | yes | no: built only |
| windows/amd64 | yes | yes, without the race detector |
| windows/arm64 | yes | no: built only |

On Windows a key or password file readable by others is not reported: the warning about loose permissions reads the permission bits of Unix.
