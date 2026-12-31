# Security Policy

## Reporting a Vulnerability

If you discover a security vulnerability in `dnp3ctl`, please report it responsibly.

**Do not open a public GitHub issue for security vulnerabilities.**

Instead, please email **security@otfabric.io**, or open a private advisory on GitHub (the [Security](https://github.com/otfabric/dnp3ctl/security) tab → **Advisories** → **Report a vulnerability**), with:

- A description of the vulnerability
- Steps to reproduce the issue
- The affected version(s) (`dnp3ctl version` output)
- Any potential impact you've identified

We will acknowledge your report within 48 hours and aim to provide a fix or mitigation within 7 days for critical issues.

## Supported Versions

| Version | Supported |
|---------|-----------|
| Latest release | Yes |
| 0.6.6 and later | Yes |
| 0.6.0 – 0.6.5 | Upgrade: a malformed READ of g70v5 crashes their `server start` (a bug of the go-dnp3 v1.3.2 they use) |
| < 0.6 | Best effort |

## Security Considerations

### DNP3 Has No Built-In Security

Plain DNP3 carries no encryption, and without Secure Authentication no authentication: anyone who can reach an outstation can poll and operate it, and anyone on the path can read or alter the traffic. `dnp3ctl` does not change that.

- **Use it only on outstations and networks you own or are authorized to test**
- **Keep SCADA traffic on isolated, trusted networks**; never expose port 20000 to the Internet
- Use TLS and Secure Authentication where the outstation supports them (below), or a VPN or secured gateway in front of it

### TLS

`dnp3ctl` supports DNP3 over TLS (IEEE 1815-2012 Annex B, IEC 62351-3): `tls://` URLs with `--tls-ca`, and `--tls-cert` / `--tls-key` for mutual authentication; the server takes `--tls-cert`, `--tls-key` and `--tls-client-ca`. TLS 1.2 is the minimum.

- The outstation's certificate is always verified, against `--tls-ca` or the system roots; nothing turns that off. With `--listen` dnp3ctl is the TLS server, which has no system roots to verify its client with: there `--tls-ca` is required, and without it the command exits 3 and does not listen. For a self-signed outstation, pass its certificate (or the CA that signed it) with `--tls-ca`. `--tls-insecure` and `DNP3CTL_TLS_INSECURE` were removed in v0.13.0: either one is now an error that names `--tls-ca`
- Private keys are read from the files you name and are never written or printed. Keep them readable by you alone

### Secure Authentication v5

`dnp3ctl` implements Secure Authentication version 5 (IEEE 1815-2012 clause 7) through go-dnp3: the outstation challenges critical requests and the master answers with an HMAC over them. The session keys come from one of two places:

- **An update key** (recommended): the master negotiates fresh session keys with the session key change procedure, wrapped with the update key (AES-128 or AES-256 key wrap), on every connection and every `--sa-key-change-interval` seconds (default 15 minutes). The update key has 16 or 32 octets
- **A pre-shared session key**: used directly for every challenge, for outstations without key change. It has at least 16 octets

Keys are handled as follows:

- They are read from files (`--sa-update-key-file`, `--sa-key-file`) or environment variables (`DNP3CTL_SA_UPDATE_KEY`, `DNP3CTL_SA_KEY`), as hex, and **never** accepted as a flag: a flag would end up in the shell history and the process list. Keep key files readable by you alone (`chmod 600`), and prefer the files to the environment on shared hosts. On Unix, dnp3ctl warns on stderr when a key file, the file of `--file-password-file` or the TLS private key of `--tls-key` can be accessed by its group or by others, and uses it all the same. Give one kind of key, not both
- The MAC defaults to HMAC-SHA-256 truncated to 16 octets; the HMAC-SHA-1 variants exist for older outstations
- **Aggressive mode** (`--sa-aggressive`, `DNP3CTL_SA_AGGRESSIVE`; clause 7.5.2.2.4): once the outstation has challenged one request, the master sends further critical requests with their MAC over that last challenge, without waiting for a new one. It saves a round trip per control and needs a key like any secure authentication; the outstation checks the MAC and the challenge sequence number. Within one command it applies from the second critical request on: in `client operate --mode sbo` the OPERATE after the challenged SELECT
- **Security statistics** (clause 7.6): an outstation with secure authentication counts, per master, its authentication failures, session key changes, critical messages and the other statistics of the standard. `client read --object g121v1` shows them by name; the simulated outstation keeps them and reports g122 events in class 1 every 10 increments (by default; `--sa-statistics-class`, `--sa-statistics-threshold`). A rising `authentication failures` or `unexpected messages` count is worth a look
- Interoperability: go-dnp3's interop suite verifies the challenge, the session key change and the security statistics against DSC Systems' go-dnp3 ([github.com/dscsystems/go-dnp3](https://github.com/dscsystems/go-dnp3)) in both directions; opendnp3 3.x has no SAv5. Aggressive mode is verified between go-dnp3's own master and outstation only, and dnp3ctl against its simulated outstation, as no reference stack implements it
- The update key change and user management are not implemented. SAv5 authenticates requests; it does not encrypt them: combine it with TLS where confidentiality matters
- The simulated outstation verifies with the same key (`server start --sa-update-key-file` or `--sa-key-file`); it drops the session keys when a connection ends, and challenges the default critical function codes of go-dnp3 (controls, writes, restarts, freezes, assign class, opening and deleting files, among others)

### The outstation connects (dual end point)

With `client … --listen` dnp3ctl waits for an outstation to connect to it (IEEE 1815-2012 annex A.3), and with `server start --dial` the simulated outstation connects to its master. A listening master takes the **first connection** that arrives on its port as the outstation, and a dialing outstation serves whoever answers at the address:

- Listen on the interface the outstation comes from (`--listen 10.0.0.1`), not on every interface, and only for as long as the command runs (it closes the port when it ends)
- Use TLS where the network is not trusted: `--listen` with `--tls-cert`, `--tls-key` and `--tls-ca` (required over TLS), so that the outstation must present a certificate of that CA; `server start --dial tls://…` verifies the master's certificate against `--tls-ca` (the system roots by default) and presents `--tls-cert` when given
- Link addresses still apply: a connection from a station with another link address gets no answer, and Secure Authentication works as on a connection the master makes

### File Transfer Credentials

`--file-user` sends credentials with AUTHENTICATE_FILE. The password comes from `--file-password-file` or `DNP3CTL_FILE_PASSWORD`, never from a flag. DNP3 sends it in clear: use it over TLS or on a trusted network only.

### Commands That Change an Outstation

Each of them, and `client monitor` with a `--time-sync` other than `auto` (the default) and `none`, needs **`--yes`** on its command line: without it the command exits 2 (`confirmation_required`) and sends nothing. The flag has no environment variable, so that a variable left in the shell cannot confirm a change.

- **`client operate`** operates outputs and changes set-points. On real equipment this opens and closes breakers, starts pumps and changes what a plant does. Know what an index controls before sending to it. Everything is validated before anything is sent, and a control is sent exactly once, also with `--retries`
- **`client time-sync`** changes the outstation's clock, and with it the time stamps of its events
- **`client restart`** restarts the outstation or its DNP3 application; `--type` has no default
- **`client freeze`** overwrites frozen values, and with `--clear` resets counters. Energy counters that are reset are gone. With `--at` and `--interval` the outstation keeps freezing on its own, at every interval
- **`--broadcast`** (`client operate`, `client freeze`) reaches **every** outstation on the channel at once, also ones you did not mean, and nobody answers: there is no status to tell whether, or where, it was executed. Use it only on a channel whose outstations you know. It cannot be combined with Secure Authentication: outstations running SAv5 discard a critical broadcast that has no aggressive mode MAC over an earlier challenge of the connection, which a dnp3ctl command, opening a new connection, cannot have; dnp3ctl refuses the combination. An `--outstation` on the command line wins over `DNP3CTL_BROADCAST`, so that a variable left in the shell does not turn a control meant for one outstation into a broadcast; `--broadcast` with `--outstation` on the command line is refused, and stderr names each control parameter (`--broadcast`, `--op`, `--mode`, `--value`) taken from the environment
- **`client write-attribute`** changes the outstation's device attributes, which other systems may use to identify it
- **`client manage`** sends the management functions: stopping the applications stops what the outstation does, initializing data sets its values back
- **`client write-deadband`** changes how far a value must move before the outstation reports an event, for every master
- **`client clear-restart`** clears the restart indication other masters may be waiting to see
- **`client assign-class`** changes which events the outstation reports, to every master
- **`client unsolicited`** changes what the outstation reports by itself to this master
- **`client file put`** and **`client file rm`** change the outstation's files, which may be a configuration or firmware

### Commands That Are Read-Only but Not Invisible

- **Polls and reads of events take events away.** An outstation discards events once a master has read and confirmed them. `client poll` (integrity and event), reads of event objects and `client monitor` with the link address of the regular master take those events away from it. Use a link address of your own when the outstation keeps a buffer per master
- **`client monitor`** enables unsolicited responses for its association. As a long-running master it also, by default, writes the outstation's clock when the outstation asks for the time (NEED_TIME, `--time-sync auto`), and clears the restart indication (DEVICE_RESTART, IIN1.7) when the outstation reports a restart. `--time-sync none` leaves the clock and NEED_TIME alone, and `--time-sync clear-need-time` clears the indication without setting the time; no flag stops the monitor from clearing DEVICE_RESTART. `client poll` and `client read` do neither
- **A connection with the link address of a connected master replaces that master's connection**: most outstations, and the simulated one, take it for the master reconnecting. Use a link address of your own (`--master`) next to a master that is in service
- **`discover`** connects to every address of a subnet. It sends one link layer REQUEST_LINK_STATUS per link address and no application layer request, but the connection may be logged, or counted against an outstation's connection limit. Scan production networks only with the agreement of whoever runs them

### Running a Server

- `server start` listens on **all network interfaces** and accepts **any client** by default. Use `--listen` to bind to one address, `--allow` to restrict the clients, `--master-ips` to restrict the masters over TCP, TLS and UDP alike (a list given empty, or with an empty entry, is refused rather than read as any address), `masters` in the model to restrict the link addresses answered, or a host firewall
- The simulated outstation executes every control it is sent on its simulated points, and takes and deletes files when the model accepts uploads. With `uploads.dir` written files are stored below that directory under their (cleaned) name; a name cannot escape the directory. The directory may not hold the model file or a file of the model given by `path`
- A model may reference files on disk (`files[].path`): the server serves whatever those paths name to any client it accepts. A relative `path` is read through an `os.Root` of the model file's directory and cannot leave it, through `..` or a symbolic link; an absolute `path` is read as written. Uploads to `uploads.dir` are written and removed through an `os.Root` of that directory in the same way
- What a model makes the server hold is bounded: a model file holds at most 16 MiB, a `files[].path` must name a regular file, and a file of the model, by `path`, `content` or `size`, holds at most 4 294 967 295 octets; each is checked from its size before anything is read or made. The files masters write are held in memory (also with `uploads.dir`), up to `uploads.max_files` files (default 64) of `uploads.max_bytes` octets together (default 64 MiB), the transfers in progress included
- Restart requests (`restart_delay`) keep at most one restart pending: further requests are answered with the time left and add none, and none is carried out once the server stops
- The event log of `server start` in text and table format escapes control characters in what a master sends (attributes, octet strings, file names); the JSON log has them as JSON escapes

### Output

- Command output, event logs and fetched files contain process values, addresses and network details, which may be sensitive operational data. Be careful when storing or sharing them
- Strings an outstation sends (device attributes, file names, octet strings) are written to text and table output with their control characters escaped (`\x1b`, `\r`, `\n`), so that they cannot move the cursor or start a line of their own; JSON output has them as JSON escapes. Text an outstation sends that reaches stderr (the text of a file status or of an authentication error, in an error message, a `client monitor` state line, a `cause:` line or the `--debug` trace) has its control characters and line breaks escaped, and stays on the line of the message. A value that is NaN or infinite is `null` with `non_finite` in JSON ([json-output.md](docs/json-output.md))
- A key that is not hex is refused with the position of the first character that is not a hex digit, never with the character itself, also with `--debug`
- `--debug` prints every frame sent and received to stderr, including the authentication objects of Secure Authentication (challenges and MACs, not the key)

### Privileges

`dnp3ctl` needs no elevated privileges. `server start` on port 20000 works as a normal user; a serial port needs membership of the group that owns it (for example `dialout` on Linux), not root.

### Static Analysis

CI runs staticcheck, go vet, govulncheck and CodeQL. Gosec and Opengrep do not run in public CI (otfabric/engineering ADR-0011, rule GO-014): a maintainer scans dnp3ctl on their own machine with `cd ../engineering && make sast REPO=dnp3ctl` in a checkout of [otfabric/engineering](https://github.com/otfabric/engineering) beside this one before each release. Gosec findings are fixed in the code: there is no `nolint` or `#nosec` comment and no lint exclusion. A finding that is accepted instead is recorded in a private triage repository, never in this one; dnp3ctl has none. File names the operator gives are cleaned (`filepath.Clean`) and files below a directory are opened through `os.Root`; the `random` simulation mode draws from `crypto/rand`; TLS always verifies the peer.

### Verifying Downloads

Release archives are published with SHA-256 checksums. Verify them as shown in the [installation instructions](README.md#installation) before installing.
