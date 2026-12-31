// SPDX-License-Identifier: MIT

// Package dnp holds what the commands of dnp3ctl do with go-dnp3: connecting to an
// outstation, the requests of every client command, the conversion of what the outstation
// answers into the results of package types, and the classification of errors.
package dnp

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	dnp3 "github.com/otfabric/go-dnp3"
	"github.com/otfabric/go-dnp3/app"
	"github.com/otfabric/go-dnp3/client"
	"github.com/otfabric/go-dnp3/link"
	"github.com/otfabric/go-dnp3/secauth"
	serial "github.com/otfabric/go-serial"

	"github.com/otfabric/dnp3ctl/internal/config"
	"github.com/otfabric/dnp3ctl/internal/errs"
	"github.com/otfabric/dnp3ctl/internal/types"
)

// DefaultTimeout bounds connecting and each request when --timeout is 0.
const DefaultTimeout = 10 * time.Second

// Default link addresses: the ones go-dnp3 and most outstations ship with.
const (
	DefaultMaster     = 1
	DefaultOutstation = 10
)

// Timeout returns the request timeout of cfg.
func Timeout(ms uint32) time.Duration {
	if ms == 0 {
		return DefaultTimeout
	}
	return time.Duration(ms) * time.Millisecond
}

// ms converts a duration to milliseconds with fractions, the unit of every result.
func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// LinkSettings returns the link layer settings of cfg as go-dnp3 takes them.
func LinkSettings(cfg config.LinkConfig) (confirmed bool, timeout time.Duration, retries int, keepAlive time.Duration) {
	return cfg.LinkConfirmed, time.Duration(cfg.LinkTimeout) * time.Millisecond, int(cfg.LinkRetries), time.Duration(cfg.KeepAlive) * time.Second
}

func clientLink(cfg config.LinkConfig) client.Link {
	c, t, r, k := LinkSettings(cfg)
	return client.Link{Confirmed: c, Timeout: t, Retries: r, KeepAlive: k}
}

// MACAlgorithms maps the values of --sa-mac to the algorithms of IEEE 1815-2012 Table A-12.
var MACAlgorithms = map[string]app.MACAlgorithm{
	"hmac-sha256-16": app.MACHMACSHA256Trunc16,
	"hmac-sha256-8":  app.MACHMACSHA256Trunc8,
	"hmac-sha1-10":   app.MACHMACSHA1Trunc10,
	"hmac-sha1-8":    app.MACHMACSHA1Trunc8,
}

// challengeMACs maps the values of --sa-challenge-macs: the algorithms of --sa-mac and the
// obsolete HMAC-SHA-1 truncated to 4 octets, which an outstation's challenge may still
// name.
var challengeMACs = map[string]app.MACAlgorithm{
	"hmac-sha256-16": app.MACHMACSHA256Trunc16,
	"hmac-sha256-8":  app.MACHMACSHA256Trunc8,
	"hmac-sha1-10":   app.MACHMACSHA1Trunc10,
	"hmac-sha1-8":    app.MACHMACSHA1Trunc8,
	"hmac-sha1-4":    app.MACHMACSHA1Trunc4,
}

// ChallengeMACNames are the values of --sa-challenge-macs, for completion.
func ChallengeMACNames() []string {
	return []string{"hmac-sha256-16", "hmac-sha256-8", "hmac-sha1-10", "hmac-sha1-8", "hmac-sha1-4"}
}

// parseChallengeMACs parses --sa-challenge-macs; empty is nil, the library default.
func parseChallengeMACs(s string) ([]app.MACAlgorithm, error) {
	var out []app.MACAlgorithm
	for part := range strings.SplitSeq(s, ",") {
		name := strings.ToLower(strings.TrimSpace(part))
		if name == "" {
			continue
		}
		alg, ok := challengeMACs[name]
		if !ok {
			return nil, errs.InvalidInput(errs.CodeInvalidInput, fmt.Sprintf("invalid --sa-challenge-macs %q: use %s", part, strings.Join(ChallengeMACNames(), ", ")), nil)
		}
		out = append(out, alg)
	}
	return out, nil
}

// jitter converts a percentage of --retry-jitter or --reconnect-jitter to the fraction
// go-dnp3 takes.
func jitter(flag string, pct uint8) (float64, error) {
	if pct > 100 {
		return 0, errs.InvalidInput(errs.CodeInvalidInput, fmt.Sprintf("invalid %s %d: use a percentage, 0-100", flag, pct), nil)
	}
	return float64(pct) / 100, nil
}

// readKey returns the key of a file or an environment variable, as hex; name describes it
// in errors, and the two sources are named by fileFlag and envVar. An empty result means
// neither is set.
func readKey(file, env, name, fileFlag, envVar string) ([]byte, error) {
	raw := strings.TrimSpace(env)
	switch {
	case file != "" && raw != "":
		return nil, errs.InvalidInput(errs.CodeInvalidFlagCombination, fmt.Sprintf("%s and %s are mutually exclusive", fileFlag, envVar), nil)
	case file != "":
		checkSecretFile(file, name)
		data, err := os.ReadFile(filepath.Clean(file))
		if err != nil {
			return nil, errs.InvalidInput(errs.CodeInputFileOpenFailed, fmt.Sprintf("reading the %s: %v", name, err), err)
		}
		raw = strings.TrimSpace(string(data))
	case raw == "":
		return nil, nil
	}
	digits := strings.Join(strings.Fields(strings.TrimPrefix(strings.TrimPrefix(raw, "0x"), "0X")), "")
	key, err := hex.DecodeString(digits)
	if err != nil || len(key) == 0 {
		return nil, errs.InvalidInput(errs.CodeInvalidKey, fmt.Sprintf("the %s must be hex, for example 32 hex digits for a 16-octet key", name), keyDigitsError(digits, err))
	}
	return key, nil
}

// keyDigitsError says why the hex digits of a key do not decode, naming a position but no
// character: the characters are the key, and the cause of an error is printed with --debug.
func keyDigitsError(digits string, err error) error {
	if err == nil {
		return nil
	}
	for i := range len(digits) {
		if !strings.ContainsRune("0123456789abcdefABCDEF", rune(digits[i])) {
			return fmt.Errorf("character %d of the hex digits (white space and a 0x prefix not counted) is not a hex digit", i+1)
		}
	}
	return errors.New("an odd number of hex digits")
}

// SecureAuthUser returns the Secure Authentication user of cfg, or nil when secure
// authentication is not configured. The keys come from files or environment variables, as
// hex; they are never accepted on the command line.
func SecureAuthUser(cfg config.AuthConfig) (*secauth.User, error) {
	key, err := readKey(cfg.SAKeyFile, cfg.SAKey, "secure authentication key", "--sa-key-file", "DNP3CTL_SA_KEY")
	if err != nil {
		return nil, err
	}
	update, err := readKey(cfg.SAUpdateKeyFile, cfg.SAUpdateKey, "secure authentication update key", "--sa-update-key-file", "DNP3CTL_SA_UPDATE_KEY")
	if err != nil {
		return nil, err
	}
	switch {
	case key != nil && update != nil:
		return nil, errs.InvalidInput(errs.CodeInvalidFlagCombination, "give a pre-shared session key or an update key, not both", nil)
	case key == nil && update == nil:
		if cfg.SAMAC != "" {
			return nil, errs.InvalidInput(errs.CodeInvalidFlagCombination, "--sa-mac needs a key: set --sa-update-key-file or --sa-key-file (or their environment variables)", nil)
		}
		return nil, nil
	case key != nil && len(key) < 16:
		return nil, errs.InvalidInput(errs.CodeInvalidKey, fmt.Sprintf("the secure authentication key has %d octets: use at least 16", len(key)), nil)
	case update != nil && len(update) != 16 && len(update) != 32:
		return nil, errs.InvalidInput(errs.CodeInvalidKey, fmt.Sprintf("the secure authentication update key has %d octets: use 16 (AES-128) or 32 (AES-256)", len(update)), nil)
	}
	user := secauth.User{Number: cfg.SAUser, Key: key, UpdateKey: update}
	if user.Number == 0 {
		user.Number = 1
	}
	if name := strings.ToLower(strings.TrimSpace(cfg.SAMAC)); name != "" {
		alg, ok := MACAlgorithms[name]
		if !ok {
			return nil, errs.InvalidInput(errs.CodeInvalidInput, fmt.Sprintf("invalid --sa-mac %q: use hmac-sha256-16, hmac-sha256-8, hmac-sha1-10 or hmac-sha1-8", cfg.SAMAC), nil)
		}
		user.MAC = alg
	}
	if err := user.Validate(); err != nil {
		return nil, errs.InvalidInput(errs.CodeInvalidKey, fmt.Sprintf("secure authentication: %v", err), err)
	}
	return &user, nil
}

// ClientTLS builds the TLS configuration of a client connection. The outstation's
// certificate is always verified: against --tls-ca, or the system roots without it.
func ClientTLS(cfg config.TLSConfig) (*tls.Config, error) {
	out := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: cfg.ServerName}
	if cfg.CACert != "" {
		pool, err := CertPool(cfg.CACert)
		if err != nil {
			return nil, err
		}
		out.RootCAs = pool
	}
	if (cfg.Cert == "") != (cfg.Key == "") {
		return nil, fmt.Errorf("--tls-cert and --tls-key must be given together")
	}
	if cfg.Cert != "" {
		checkSecretFile(cfg.Key, "TLS private key")
		pair, err := tls.LoadX509KeyPair(cfg.Cert, cfg.Key)
		if err != nil {
			return nil, fmt.Errorf("loading the certificate and key: %w", err)
		}
		out.Certificates = []tls.Certificate{pair}
	}
	return out, nil
}

// ServerTLS builds the TLS configuration of a TLS server with the certificate and key of
// cert and key: the outstation of `server start`, or the master of --listen. With clientCA,
// the peer must present a certificate of one of its CAs.
func ServerTLS(cert, key, clientCA string) (*tls.Config, error) {
	checkSecretFile(key, "TLS private key")
	pair, err := tls.LoadX509KeyPair(cert, key)
	if err != nil {
		return nil, fmt.Errorf("loading the certificate and key: %w", err)
	}
	out := &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}}
	if clientCA != "" {
		pool, err := CertPool(clientCA)
		if err != nil {
			return nil, err
		}
		out.ClientCAs, out.ClientAuth = pool, tls.RequireAndVerifyClientCert
	}
	return out, nil
}

// ListenTLS builds the TLS configuration of --listen: the master is the TLS server of the
// connection the outstation makes, and --tls-ca verifies the outstation's certificate. It
// is required: a TLS server has no system roots to verify a client with, and without it
// any peer would be taken as the outstation.
func ListenTLS(cfg config.TLSConfig) (*tls.Config, error) {
	switch {
	case cfg.Cert == "" || cfg.Key == "":
		return nil, fmt.Errorf("TLS with --listen needs --tls-cert and --tls-key: the master is the TLS server of the connection")
	case cfg.CACert == "":
		return nil, fmt.Errorf("TLS with --listen needs --tls-ca: the outstation's certificate is always verified, against the CA certificates of --tls-ca")
	case cfg.ServerName != "":
		return nil, fmt.Errorf("--tls-server-name does not apply to --listen; --tls-ca makes the outstation present a certificate of that CA")
	}
	return ServerTLS(cfg.Cert, cfg.Key, cfg.CACert)
}

// CertPool reads PEM certificates from path.
func CertPool(path string) (*x509.CertPool, error) {
	pem, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return nil, fmt.Errorf("reading CA certificates: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("no certificates found in %s", path)
	}
	return pool, nil
}

// SerialSettings returns the serial port configuration of cfg for device.
func SerialSettings(device string, cfg config.SerialConfig) (serial.Config, error) {
	out := serial.Config{Address: device, BaudRate: serial.BaudRate(cfg.Baud), DataBits: serial.DataBits(cfg.DataBits), StopBits: serial.StopBits(cfg.StopBits)}
	switch strings.ToLower(strings.TrimSpace(cfg.Parity)) {
	case "", "none", "n":
		out.Parity = serial.ParityNone
	case "even", "e":
		out.Parity = serial.ParityEven
	case "odd", "o":
		out.Parity = serial.ParityOdd
	default:
		return out, fmt.Errorf("invalid --parity %q: use none, even or odd", cfg.Parity)
	}
	if err := out.Validate(); err != nil {
		return out, fmt.Errorf("serial line: %w", err)
	}
	return out, nil
}

// openSerial is how a serial port is opened; tests replace it.
var openSerial = func(c *serial.Config) (io.ReadWriteCloser, error) { return serial.Open(c) }

// serialAddr names a serial port in logs and the debug trace.
type serialAddr string

func (a serialAddr) Network() string { return "serial" }
func (a serialAddr) String() string  { return string(a) }

// SerialOpener returns a stream opener for the serial port of sc.
func SerialOpener(sc serial.Config) client.StreamOpener {
	return func(context.Context) (io.ReadWriteCloser, net.Addr, error) {
		p, err := openSerial(&sc)
		if err != nil {
			return nil, nil, err
		}
		return p, serialAddr(sc.Address), nil
	}
}

// OpenSerial opens the serial port of sc, for the server side.
func OpenSerial(sc serial.Config) (io.ReadWriteCloser, net.Addr, error) {
	return SerialOpener(sc)(context.Background())
}

// UDPOpener returns a stream opener for DNP3 over UDP to addr, sending from localPort (0
// for any free port). Every link frame travels in a datagram, as with client.UDP.
func UDPOpener(addr string, source netip.Addr, localPort uint16) client.StreamOpener {
	if !source.IsValid() && localPort == 0 {
		return client.UDP(addr)
	}
	local := &net.UDPAddr{Port: int(localPort)}
	if source.IsValid() {
		local.IP, local.Zone = source.AsSlice(), source.Zone()
	}
	return client.UDPWithDialer(&net.Dialer{LocalAddr: local}, addr)
}

// dialTimeout is go-dnp3's TCP dial timeout, kept when --source-address replaces its dialer.
const dialTimeout = 10 * time.Second

// SourceDialer is the TCP dialer of a source address: connections leave from source, on a
// port the operating system chooses.
func SourceDialer(source netip.Addr) *net.Dialer {
	return &net.Dialer{Timeout: dialTimeout, LocalAddr: &net.TCPAddr{IP: source.AsSlice(), Zone: source.Zone()}}
}

// MasterDialer is the TCP dialer of `server start --dial`: from source when it is valid,
// and, with prefixes, only to a master whose IP address lies in one of them (--master-ips),
// checked on the address the name resolved to before the connection is made.
func MasterDialer(source netip.Addr, prefixes []netip.Prefix) *net.Dialer {
	d := &net.Dialer{Timeout: dialTimeout}
	if source.IsValid() {
		d.LocalAddr = &net.TCPAddr{IP: source.AsSlice(), Zone: source.Zone()}
	}
	if len(prefixes) > 0 {
		d.Control = func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil {
				return fmt.Errorf("the master at %s: %w", address, err)
			}
			for _, p := range prefixes {
				if p.Contains(ap.Addr().Unmap()) {
					return nil
				}
			}
			return fmt.Errorf("the master at %s is not among --master-ips", address)
		}
	}
	return d
}

// ParseSourceAddress parses the IP address of flag; an empty s is the invalid netip.Addr,
// letting the operating system choose.
func ParseSourceAddress(flag, s string) (netip.Addr, error) {
	if s == "" {
		return netip.Addr{}, nil
	}
	a, err := netip.ParseAddr(strings.TrimSpace(s))
	if err != nil {
		return netip.Addr{}, errs.InvalidInput(errs.CodeInvalidInput, fmt.Sprintf("invalid %s %q: use an IP address, without a port", flag, s), err)
	}
	return a.Unmap(), nil
}

// acceptor is the listener of --listen: it waits for the outstation to connect, again
// after every lost connection when the client reconnects, and remembers the address the
// outstation connected from.
type acceptor struct {
	net.Listener
	scheme string
	accept client.StreamOpener
	mu     sync.Mutex
	remote config.Target
}

func newAcceptor(l net.Listener, scheme string) *acceptor {
	return &acceptor{Listener: l, scheme: scheme, accept: client.Accept(l)}
}

// open is the stream opener of the client.
func (a *acceptor) open(ctx context.Context) (io.ReadWriteCloser, net.Addr, error) {
	rw, remote, err := a.accept(ctx)
	if err != nil {
		return nil, nil, err
	}
	host, port, _ := net.SplitHostPort(remote.String())
	n, _ := strconv.ParseUint(port, 10, 16)
	a.mu.Lock()
	a.remote = config.Target{Scheme: a.scheme, Host: host, Port: uint16(n)}
	a.mu.Unlock()
	return rw, remote, nil
}

// peer returns the outstation that connected last.
func (a *acceptor) peer() config.Target {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.remote
}

// Session is a client of an outstation, prepared from the configuration of a command.
type Session struct {
	*client.Client
	// Target is the outstation; with --listen the address it connected from, once it has.
	Target     config.Target
	Outstation uint16
	Timeout    time.Duration
	acceptor   *acceptor // with --listen
}

// Close closes the client and, with --listen, the listener.
func (s *Session) Close() error {
	err := s.Client.Close()
	if s.acceptor != nil {
		_ = s.acceptor.Close()
	}
	return err
}

// Validate checks everything about cfg that can be checked without connecting.
func Validate(cfg *config.ConnConfig) error {
	_, _, _, err := options(cfg, nil)
	return err
}

// options returns the target of cfg and the client options that reach it; with --listen
// and TLS also the TLS configuration of the listener.
func options(cfg *config.ConnConfig, trace io.Writer) (config.Target, []client.Option, *tls.Config, error) {
	target, opts, err := targetOptions(cfg)
	if err != nil {
		return target, nil, nil, err
	}
	var listenTLS *tls.Config
	if target.Listen && target.TLS() {
		if listenTLS, err = ListenTLS(cfg.TLSConfig); err != nil {
			return target, nil, nil, errs.InvalidInput(errs.CodeInvalidFlagCombination, err.Error(), err)
		}
	}
	user, err := SecureAuthUser(cfg.AuthConfig)
	if err != nil {
		return target, nil, nil, err
	}
	switch {
	case cfg.SAKeyChange != 0 && (user == nil || user.UpdateKey == nil):
		return target, nil, nil, errs.InvalidInput(errs.CodeInvalidFlagCombination, "--sa-key-change-interval needs an update key: set --sa-update-key-file or DNP3CTL_SA_UPDATE_KEY", nil)
	case cfg.SAKeyChangeCount != 0 && (user == nil || user.UpdateKey == nil):
		return target, nil, nil, errs.InvalidInput(errs.CodeInvalidFlagCombination, "--sa-key-change-count needs an update key: set --sa-update-key-file or DNP3CTL_SA_UPDATE_KEY", nil)
	case cfg.SAAggressive && user == nil:
		return target, nil, nil, errs.InvalidInput(errs.CodeInvalidFlagCombination, "--sa-aggressive needs secure authentication: set --sa-update-key-file or --sa-key-file (or their environment variables)", nil)
	case strings.TrimSpace(cfg.SAChallengeMACs) != "" && user == nil:
		return target, nil, nil, errs.InvalidInput(errs.CodeInvalidFlagCombination, "--sa-challenge-macs needs secure authentication: set --sa-update-key-file or --sa-key-file (or their environment variables)", nil)
	}
	macs, err := parseChallengeMACs(cfg.SAChallengeMACs)
	if err != nil {
		return target, nil, nil, err
	}
	if len(macs) > 0 {
		opts = append(opts, client.WithChallengeMACs(macs...))
	}
	if cfg.SAKeyChangeCount != 0 {
		opts = append(opts, client.WithKeyChangeCount(cfg.SAKeyChangeCount))
	}
	if user != nil {
		opts = append(opts, client.WithSecureAuthentication(*user))
	}
	if cfg.SAKeyChange != 0 {
		opts = append(opts, client.WithKeyChangeInterval(time.Duration(cfg.SAKeyChange)*time.Second))
	}
	if cfg.SAAggressive {
		opts = append(opts, client.WithAggressiveMode())
	}
	if cfg.Debug && trace != nil {
		opts = append(opts, client.WithMetrics(&Tracer{W: trace}), client.WithLogger(DebugLogger(trace)))
	}
	return target, opts, listenTLS, nil
}

// targetOptions returns the target of cfg and the options of the link and the transport.
func targetOptions(cfg *config.ConnConfig) (config.Target, []client.Option, error) {
	target, err := cfg.ResolveTarget()
	if err != nil {
		return target, nil, errs.InvalidInput(errs.CodeInvalidURL, err.Error(), err)
	}
	if cfg.Master == cfg.Outstation {
		return target, nil, errs.InvalidInput(errs.CodeInvalidInput, fmt.Sprintf("--master and --outstation are both %d: the link addresses must differ", cfg.Master), nil)
	}
	for name, a := range map[string]uint16{"--master": cfg.Master, "--outstation": cfg.Outstation} {
		if link.Address(a) > link.MaxStationAddress && link.Address(a) != link.SelfAddress {
			return target, nil, errs.InvalidInput(errs.CodeInvalidInput, fmt.Sprintf("%s %d: use 0-65519, or 65532 (the self address) for the outstation", name, a), nil)
		}
	}
	if link.Address(cfg.Master) == link.SelfAddress {
		return target, nil, errs.InvalidInput(errs.CodeInvalidInput, "--master cannot be the self address 65532", nil)
	}
	opts := []client.Option{
		client.WithAddresses(link.Address(cfg.Master), link.Address(cfg.Outstation)),
		client.WithLink(clientLink(cfg.LinkConfig)),
	}
	if cfg.ResponseTimeout != 0 {
		opts = append(opts, client.WithResponseTimeout(time.Duration(cfg.ResponseTimeout)*time.Millisecond))
	}
	j, err := jitter("--retry-jitter", cfg.RetryJitter)
	if err != nil {
		return target, nil, err
	}
	switch {
	case cfg.Retries != 0:
		opts = append(opts, client.WithRetry(client.Retry{Attempts: int(cfg.Retries) + 1, Jitter: j}))
	case cfg.RetryJitter != 0:
		return target, nil, errs.InvalidInput(errs.CodeInvalidFlagCombination, "--retry-jitter needs --retries", nil)
	}
	if cfg.MaxFragment != 0 {
		opts = append(opts, client.WithMaxFragment(int(cfg.MaxFragment)))
	}
	if cfg.MaxRequestFragment != 0 {
		opts = append(opts, client.WithMaxRequestFragment(int(cfg.MaxRequestFragment)))
	}
	if cfg.NoSolicitedConfirm {
		opts = append(opts, client.WithSolicitedConfirm(false))
	}
	source, err := ParseSourceAddress("--source-address", cfg.SourceAddress)
	if err != nil {
		return target, nil, err
	}
	if source.IsValid() && (target.Listen || target.Scheme == config.SchemeSerial) {
		return target, nil, errs.InvalidInput(errs.CodeInvalidFlagCombination, fmt.Sprintf("--source-address needs a tcp://, tls:// or udp:// URL that dnp3ctl connects to; the target is %s", target), nil)
	}
	if source.IsValid() && target.Scheme != config.SchemeUDP {
		// The dialer also opens the client's connections of --dual-endpoint.
		opts = append(opts, client.WithDialer(SourceDialer(source)))
	}
	switch {
	case target.Listen:
		// The stream opener waits on the listener, which Open creates.
	case target.Scheme == config.SchemeTLS:
		tc, err := ClientTLS(cfg.TLSConfig)
		if err != nil {
			return target, nil, errs.WrapValidation(err)
		}
		opts = append(opts, client.WithTLS(tc))
	case target.Scheme == config.SchemeUDP:
		opts = append(opts, client.WithStream(UDPOpener(target.Addr(), source, cfg.UDPLocalPort)))
	case target.Scheme == config.SchemeSerial:
		sc, err := SerialSettings(target.Device, cfg.SerialConfig)
		if err != nil {
			return target, nil, errs.WrapValidation(err)
		}
		opts = append(opts, client.WithStream(SerialOpener(sc)))
	}
	if target.Scheme != config.SchemeUDP && cfg.UDPLocalPort != 0 {
		return target, nil, errs.InvalidInput(errs.CodeInvalidFlagCombination, fmt.Sprintf("--udp-local-port needs a udp:// URL; the target is %s", target), nil)
	}
	if target.Scheme != config.SchemeTLS && cfg.WantsTLS() {
		return target, nil, errs.InvalidInput(errs.CodeInvalidFlagCombination, fmt.Sprintf("TLS flags need a tls:// URL, --ip or --listen; the target is %s", target), nil)
	}
	return target, opts, nil
}

// oneShotOptions are the options of a command that sends its requests and ends: it does
// exactly what it is asked, nothing behind the operator's back. go-dnp3 runs an integrity
// poll at connect (IEEE 1815-2012 clause 5.1.1.2), answers NEED_TIME (4.5.5) and clears
// IIN1.7 and polls after a restart by default; a one-shot command turns all of it off.
// `client monitor`, a long-running master, keeps the library's procedures instead
// ([DialMonitor]).
func oneShotOptions() []client.Option {
	return []client.Option{
		client.WithStartup(client.Startup{}),
		client.WithTimeSync(client.TimeSyncNone),
		client.WithAutoIntegrity(false),
		client.WithAutoClearRestart(false),
	}
}

// Open prepares a client for a one-shot command to the outstation of cfg without
// connecting; with --listen it listens already. trace receives the frame trace of --debug.
// extra options are applied last.
func Open(cfg *config.ConnConfig, trace io.Writer, extra ...client.Option) (*Session, error) {
	return open(cfg, trace, true, extra...)
}

// open is [Open]; oneShot adds [oneShotOptions].
func open(cfg *config.ConnConfig, trace io.Writer, oneShot bool, extra ...client.Option) (*Session, error) {
	target, opts, listenTLS, err := options(cfg, trace)
	if err != nil {
		return nil, err
	}
	if oneShot {
		opts = append(opts, oneShotOptions()...)
	}
	s := &Session{Target: target, Outstation: cfg.Outstation, Timeout: Timeout(cfg.Timeout)}
	if target.Listen {
		l, err := net.Listen("tcp", target.Addr())
		if err != nil {
			return nil, errs.New(errs.KindTransport, errs.CodeListenFailed, fmt.Sprintf("cannot listen for the outstation: %v", err), err)
		}
		if listenTLS != nil {
			l = tls.NewListener(l, listenTLS)
		}
		s.acceptor = newAcceptor(l, target.Scheme)
		opts = append(opts, client.WithStream(s.acceptor.open))
	}
	c, err := client.New(target.Addr(), append(opts, extra...)...)
	if err != nil {
		if s.acceptor != nil {
			_ = s.acceptor.Close()
		}
		return nil, errs.WrapValidation(err)
	}
	s.Client = c
	return s, nil
}

// Dial is [Open] followed by connecting, bounded by the timeout of cfg.
func Dial(ctx context.Context, cfg *config.ConnConfig, trace io.Writer, extra ...client.Option) (*Session, error) {
	return dial(ctx, cfg, trace, true, extra...)
}

// DialMonitor is [Dial] for a long-running master (`client monitor`): without the options
// of a one-shot command, so that the library's startup sequence, automatic time
// synchronization and restart procedure apply unless extra changes them.
func DialMonitor(ctx context.Context, cfg *config.ConnConfig, trace io.Writer, extra ...client.Option) (*Session, error) {
	return dial(ctx, cfg, trace, false, extra...)
}

func dial(ctx context.Context, cfg *config.ConnConfig, trace io.Writer, oneShot bool, extra ...client.Option) (*Session, error) {
	s, err := open(cfg, trace, oneShot, extra...)
	if err != nil {
		return nil, err
	}
	cctx, cancel := context.WithTimeout(ctx, s.Timeout)
	defer cancel()
	if err := s.Connect(cctx); err != nil {
		_ = s.Close()
		if s.acceptor != nil && errors.Is(err, context.DeadlineExceeded) {
			return nil, errs.New(errs.KindTransport, errs.CodeTransportConnectFailed, fmt.Sprintf("connection error: the outstation did not connect to %s within %s", s.Target.Addr(), s.Timeout), err)
		}
		return nil, WrapError(err)
	}
	if s.acceptor != nil {
		s.Target = s.acceptor.peer()
	}
	return s, nil
}

// request runs fn on a connected session with the timeout of the command and returns the
// time it took.
func (s *Session) request(ctx context.Context, fn func(context.Context) error) (time.Duration, error) {
	rctx, cancel := context.WithTimeout(ctx, s.Timeout)
	defer cancel()
	begin := time.Now()
	err := fn(rctx)
	return time.Since(begin), err
}

// Tracer prints every link frame and application fragment sent and received, for
// --debug. It is a go-dnp3 Metrics.
type Tracer struct {
	dnp3.NopMetrics
	W  io.Writer
	mu sync.Mutex
}

// OnConnect implements dnp3.Metrics.
func (t *Tracer) OnConnect(remote net.Addr) { t.line("--", remote, "connected") }

// OnDisconnect implements dnp3.Metrics.
func (t *Tracer) OnDisconnect(remote net.Addr, err error) {
	if err != nil {
		t.line("--", remote, "disconnected: "+err.Error())
		return
	}
	t.line("--", remote, "disconnected")
}

// OnFrameSent implements dnp3.Metrics.
func (t *Tracer) OnFrameSent(remote net.Addr, f *link.Frame, _ int) {
	t.line("->", remote, "link "+f.String())
}

// OnFrameReceived implements dnp3.Metrics.
func (t *Tracer) OnFrameReceived(remote net.Addr, f *link.Frame, _ int) {
	t.line("<-", remote, "link "+f.String())
}

// OnFramingError implements dnp3.Metrics.
func (t *Tracer) OnFramingError(remote net.Addr, err error) {
	t.line("<-", remote, "framing error: "+err.Error())
}

// OnFragmentSent implements dnp3.Metrics.
func (t *Tracer) OnFragmentSent(remote net.Addr, f *app.Fragment, _ int) {
	t.line("->", remote, "app  "+f.String())
}

// OnFragmentReceived implements dnp3.Metrics.
func (t *Tracer) OnFragmentReceived(remote net.Addr, f *app.Fragment, _ int) {
	t.line("<-", remote, "app  "+f.String())
}

// OnDecodeError implements dnp3.Metrics.
func (t *Tracer) OnDecodeError(remote net.Addr, err error) {
	t.line("<-", remote, "undecodable: "+err.Error())
}

func (t *Tracer) line(dir string, remote net.Addr, text string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	addr := ""
	if remote != nil {
		addr = remote.String()
	}
	// An error in text may hold what the peer sent: escaped, on this line.
	_, _ = fmt.Fprintf(t.W, "debug: %s %s %s %s\n", time.Now().UTC().Format("15:04:05.000"), dir, addr, types.Printable(text))
}

// DebugLogger returns a logger that writes go-dnp3's own log entries to w, next to the
// frame trace of --debug, one line each: connections, reconnects, warnings, errors and
// authentication. The library's per-frame debug entries are left out, as the trace shows
// every frame and fragment already.
func DebugLogger(w io.Writer) dnp3.Logger {
	h := slog.NewTextHandler(&linePrefixer{w: w}, &slog.HandlerOptions{
		Level: slog.LevelInfo,
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			// The time of the record, not an entry's own field named time.
			if len(groups) == 0 && a.Key == slog.TimeKey && a.Value.Kind() == slog.KindTime {
				return slog.String(slog.TimeKey, a.Value.Time().UTC().Format("15:04:05.000"))
			}
			return a
		},
	})
	return dnp3.NewSlogLogger(h)
}

// linePrefixer marks the log lines of go-dnp3 in the --debug output.
type linePrefixer struct {
	mu sync.Mutex
	w  io.Writer
}

func (p *linePrefixer) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, err := io.WriteString(p.w, "debug: log "); err != nil {
		return 0, err
	}
	return p.w.Write(b)
}
