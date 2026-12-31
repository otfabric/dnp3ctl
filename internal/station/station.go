// SPDX-License-Identifier: MIT

package station

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	dnp3 "github.com/otfabric/go-dnp3"
	"github.com/otfabric/go-dnp3/app"
	"github.com/otfabric/go-dnp3/link"
	"github.com/otfabric/go-dnp3/secauth"
	"github.com/otfabric/go-dnp3/server"

	"github.com/otfabric/dnp3ctl/internal/dnp"
	"github.com/otfabric/dnp3ctl/internal/types"
)

// Options configure a Station beyond its model.
type Options struct {
	// Link configures the data link layer.
	Link server.Link
	// Auth enables Secure Authentication v5 with this user.
	Auth *secauth.User
	// TLS makes Run serve TLS on its listener (Serve takes connections as they are), and is
	// the TLS client configuration of DialAndServe.
	TLS *tls.Config
	// MaxConnections bounds concurrent connections (0 = the library default, 16).
	MaxConnections int
	// MaxConnectionsPerSource and MaxAssociationsPerSource are the shares of one source
	// (server.WithMaxConnectionsPerSource, server.WithMaxAssociationsPerSource); 0 is the
	// library default, an eighth of the total, at least 1.
	MaxConnectionsPerSource, MaxAssociationsPerSource int
	// Log receives every event; nil discards them.
	Log func(types.ServerEvent)
	// Metrics, when set, also receives every callback (the --debug trace).
	Metrics dnp3.Metrics
	// Now is the clock of time stamps; nil is time.Now.
	Now func() time.Time
	// Tag names the outstation in its events: set when several outstations share the
	// connections.
	Tag bool
	// Logger receives go-dnp3's own log entries (the --debug log); nil is silent.
	Logger dnp3.Logger
	// AuthReplyTimeout, StatisticsClass and StatisticsThreshold tune Secure Authentication;
	// zero selects go-dnp3's defaults.
	AuthReplyTimeout    time.Duration
	StatisticsClass     uint8
	StatisticsThreshold uint32
	// Thresholds, NoAggressive, ExpectedKeyChangeInterval, ExpectedKeyChangeCount and
	// MaxKeyStatusRequests are the further Secure Authentication settings of
	// server.SecureAuth; zero selects go-dnp3's defaults.
	Thresholds                map[secauth.Statistic]uint16
	NoAggressive              bool
	ExpectedKeyChangeInterval time.Duration
	ExpectedKeyChangeCount    uint32
	MaxKeyStatusRequests      int
	// MasterIPs limits the masters to these IP prefixes (server.WithMasterIPs).
	MasterIPs []netip.Prefix
	// MaxControls bounds the controls of one request (0 = 16).
	MaxControls int
	// MaxTxFragment and MaxRxFragment are the largest response sent and request
	// reassembled (0 = 2048).
	MaxTxFragment, MaxRxFragment int
	// DeadbandIntegerOnly reports deadbands in g34v1 and g34v2 only.
	DeadbandIntegerOnly bool
	// FileTimeout closes a file no request names for this long (0 = 5 minutes), with a
	// HANDLE_EXPIRED event of FileTimeoutClass (0 = 1).
	FileTimeout      time.Duration
	FileTimeoutClass uint8
	// Redial is the backoff of DialAndServe between connection attempts.
	Redial server.Redial
	// DialSource, when valid, is the local address DialAndServe connects from.
	DialSource netip.Addr
}

// defaultFragment is go-dnp3's largest fragment when WithMaxFragment does not set it.
const defaultFragment = 2048

// Station is a simulated outstation serving a model.
type Station struct {
	model    *Model
	opts     Options
	srv      *server.Server
	controls map[pointKey]*control
	files    *fileServer

	udp   atomic.Pointer[peerConn] // the socket of ServeUDP, when serving UDP
	udpUp atomic.Bool              // connected is logged for the UDP channel
	stop  chan struct{}
	wg    sync.WaitGroup
	mu    sync.Mutex // serializes the events of the log

	restartMu sync.Mutex      // guards closed and pending, and orders wg.Add before Close's wg.Wait
	closed    bool            // Close has begun: no restart is scheduled any more
	pending   *pendingRestart // the restart a master asked for, until it is due
}

// pendingRestart is a cold or warm restart that is due at a time.
type pendingRestart struct {
	cold  bool
	due   time.Time
	timer *time.Timer
}

// control is a control of the model, resolved.
type control struct {
	spec   ControlSpec
	kind   string
	target *pointKey
	status *app.CommandStatus
}

// New builds the outstation of m and starts its simulations. Serve it with Serve,
// ServeUDP or ServeConn; Close stops it.
func New(m *Model, o Options) (*Station, error) {
	if o.Now == nil {
		o.Now = time.Now
	}
	st := &Station{model: m, opts: o, controls: map[pointKey]*control{}, stop: make(chan struct{})}
	files, err := newFileServer(m, st.event, o.Now)
	if err != nil {
		return nil, err
	}
	st.files = files
	opts, err := st.serverOptions()
	if err != nil {
		return nil, err
	}
	st.srv, err = server.New(opts...)
	if err != nil {
		return nil, err
	}
	if err := st.load(false); err != nil {
		_ = st.srv.Close()
		return nil, err
	}
	st.resolveControls()
	var iin app.IIN
	for _, name := range m.Outstation.Indications {
		iin |= indicationBits[strings.ToLower(strings.TrimSpace(name))]
	}
	if iin != 0 {
		st.srv.SetIndications(iin, true)
	}
	st.simulate()
	return st, nil
}

func (st *Station) serverOptions() ([]server.Option, error) {
	m, o := st.model, st.model.Outstation
	opts := []server.Option{
		server.WithAddress(link.Address(m.Address())),
		server.WithHandler(&handler{st: st}),
		server.WithLink(st.opts.Link),
		server.WithMetrics(&eventMetrics{st: st, trace: st.opts.Metrics}),
		server.WithFileServer(st.files),
		server.WithSelfAddress(o.SelfAddress),
	}
	if len(o.Masters) > 0 {
		addrs := make([]link.Address, 0, len(o.Masters))
		for _, a := range o.Masters {
			addrs = append(addrs, link.Address(a))
		}
		opts = append(opts, server.WithMasters(addrs...))
	}
	if u := o.Unsolicited; u.Enabled {
		classes := make([]server.Class, 0, len(u.Classes))
		for _, c := range u.Classes {
			classes = append(classes, server.Class(c&0x3)) // validated: 1-3
		}
		opts = append(opts, server.WithUnsolicited(server.Unsolicited{
			Enabled: true, Classes: classes, HoldTime: time.Duration(u.HoldTime), HoldCount: u.HoldCount,
			Retries: u.Retries, RetryDelay: time.Duration(u.RetryDelay),
		}))
	}
	if d := time.Duration(o.TimeSyncInterval); d != 0 {
		opts = append(opts, server.WithTimeSync(d))
	}
	if d := time.Duration(o.SelectTimeout); d != 0 {
		opts = append(opts, server.WithSelectTimeout(d))
	}
	if d := time.Duration(o.ConfirmTimeout); d != 0 {
		opts = append(opts, server.WithConfirmTimeout(d))
	}
	if o.EventLimit != 0 {
		limits := map[server.PointType]int{}
		for _, t := range pointTypes {
			limits[t] = o.EventLimit
		}
		opts = append(opts, server.WithEventLimits(limits))
	}
	if len(o.Attributes) > 0 {
		attrs := map[uint8]app.Attribute{}
		for k, v := range o.Attributes {
			variation, err := attributeVariation(k)
			if err != nil {
				return nil, err
			}
			attrs[variation] = app.StringAttribute(v)
		}
		opts = append(opts, server.WithAttributes(attrs))
	}
	for _, as := range o.AttributeSets {
		attrs, err := as.attributes()
		if err != nil {
			return nil, err
		}
		opts = append(opts, server.WithAttributeSet(as.Set, attrs, as.writable()...))
	}
	if st.opts.TLS != nil {
		opts = append(opts, server.WithTLS(st.opts.TLS))
	}
	if st.opts.MaxConnections != 0 {
		opts = append(opts, server.WithMaxConnections(st.opts.MaxConnections))
	}
	if st.opts.MaxConnectionsPerSource != 0 {
		opts = append(opts, server.WithMaxConnectionsPerSource(st.opts.MaxConnectionsPerSource))
	}
	if st.opts.MaxAssociationsPerSource != 0 {
		opts = append(opts, server.WithMaxAssociationsPerSource(st.opts.MaxAssociationsPerSource))
	}
	if st.opts.Auth != nil {
		opts = append(opts, server.WithSecureAuthentication(server.SecureAuth{
			User: *st.opts.Auth, ReplyTimeout: st.opts.AuthReplyTimeout,
			StatisticsClass: server.Class(st.opts.StatisticsClass), StatisticsThreshold: st.opts.StatisticsThreshold,
			Thresholds: st.opts.Thresholds, NoAggressiveMode: st.opts.NoAggressive,
			ExpectedKeyChangeInterval: st.opts.ExpectedKeyChangeInterval, ExpectedKeyChangeCount: st.opts.ExpectedKeyChangeCount,
			MaxKeyStatusRequests: st.opts.MaxKeyStatusRequests,
		}))
	}
	if len(st.opts.MasterIPs) > 0 {
		opts = append(opts, server.WithMasterIPs(st.opts.MasterIPs...))
	}
	if st.opts.MaxControls != 0 {
		opts = append(opts, server.WithMaxControls(st.opts.MaxControls))
	}
	if st.opts.MaxTxFragment != 0 || st.opts.MaxRxFragment != 0 {
		tx, rx := st.opts.MaxTxFragment, st.opts.MaxRxFragment
		if tx == 0 {
			tx = defaultFragment
		}
		if rx == 0 {
			rx = defaultFragment
		}
		opts = append(opts, server.WithMaxFragment(tx, rx))
	}
	if st.opts.DeadbandIntegerOnly {
		opts = append(opts, server.WithDeadbandIntegerOnly(true))
	}
	if st.opts.FileTimeout != 0 || st.opts.FileTimeoutClass != 0 {
		d := st.opts.FileTimeout
		if d == 0 {
			d = server.DefaultFileTimeout
		}
		class := server.Class(st.opts.FileTimeoutClass & 0x3) // validated: 0-3
		if class == 0 {
			class = 1
		}
		opts = append(opts, server.WithFileTimeout(d, class))
	}
	if st.opts.Logger != nil {
		opts = append(opts, server.WithLogger(st.opts.Logger))
	}
	if st.opts.DialSource.IsValid() || len(st.opts.MasterIPs) > 0 {
		// go-dnp3 applies WithMasterIPs to the masters that connect; the master of --dial
		// is checked by the dialer.
		opts = append(opts, server.WithDialer(dnp.MasterDialer(st.opts.DialSource, st.opts.MasterIPs)))
	}
	return opts, nil
}

// load puts every point of the model into the database with its initial value; reset only
// sets the values back, without events.
func (st *Station) load(reset bool) error {
	db := st.srv.Database()
	for _, p := range st.model.Points {
		t := pointTypes[strings.ToLower(strings.TrimSpace(p.Type))]
		v, err := initialValue(t, p)
		if err != nil {
			return err
		}
		if reset {
			_ = db.Update(t, p.Index, v, server.EventSuppress)
			continue
		}
		cfg := server.PointConfig{Class: server.Class(p.Class), StaticVariation: p.StaticVariation, EventVariation: p.EventVariation,
			Deadband: p.Deadband, ExcludeFromClass0: p.ExcludeFromClass0,
			CommandEventClass: server.Class(p.CommandEventClass), CommandEventVariation: p.CommandEventVariation}
		if err := db.Add(t, p.Index, cfg, v); err != nil {
			return fmt.Errorf("%s %d: %w", typeName(t), p.Index, err)
		}
	}
	return nil
}

func (st *Station) resolveControls() {
	db := st.srv.Database()
	for _, c := range st.model.Controls {
		kind := strings.ToLower(strings.TrimSpace(c.Type))
		ctl := &control{spec: c, kind: kind}
		targets := controlTargets[kind]
		switch {
		case c.Target != nil:
			ctl.target = &pointKey{pointTypes[strings.ToLower(strings.TrimSpace(c.Target.Type))], c.Target.Index}
		default:
			if _, ok := db.Get(targets[0], c.Index); ok {
				ctl.target = &pointKey{targets[0], c.Index}
			}
		}
		if c.Status != "" {
			s := commandStatuses[strings.ToUpper(strings.TrimSpace(c.Status))]
			ctl.status = &s
		}
		st.controls[pointKey{targets[0], c.Index}] = ctl
	}
}

// hasAttribute reports whether the model gives the attribute v of set 0.
func (st *Station) hasAttribute(v uint8) bool {
	for k := range st.model.Outstation.Attributes {
		if variation, err := attributeVariation(k); err == nil && variation == v {
			return true
		}
	}
	return false
}

// Server returns the go-dnp3 outstation.
func (st *Station) Server() *server.Server { return st.srv }

// Model returns the model the station serves.
func (st *Station) Model() *Model { return st.model }

// Serve accepts connections on l until Close.
func (st *Station) Serve(l net.Listener) error { return st.srv.Serve(l) }

// ServeUDP serves DNP3 over UDP on pc until Close. The outstation answers the endpoint
// the last datagram came from, which the event log names as the remote.
func (st *Station) ServeUDP(pc net.PacketConn) error {
	return st.srv.ServeUDP(st.watchUDP(pc, nil))
}

// ServeUDPTo is ServeUDP with the master's address known from the start, so that
// unsolicited responses reach it before it has sent anything.
func (st *Station) ServeUDPTo(pc net.PacketConn, peer net.Addr) error {
	return st.srv.ServeUDPTo(st.watchUDP(pc, peer), peer)
}

// ServeUDPFixed serves DNP3 over UDP on pc with every response sent to peer, a fixed port
// of the master (IEEE 1815-2012 Table 13-1, case 1), until Close.
func (st *Station) ServeUDPFixed(pc net.PacketConn, peer net.Addr) error {
	return st.srv.ServeUDPFixed(st.watchUDP(pc, peer), peer)
}

// watchUDP wraps the socket so that the event log can name the master, peer when known.
func (st *Station) watchUDP(pc net.PacketConn, peer net.Addr) *peerConn {
	pp := &peerConn{PacketConn: pc}
	if peer != nil {
		pp.setPeer(peer.String())
	}
	st.udp.Store(pp)
	return pp
}

// peerConn records where the last datagram came from: go-dnp3 names a UDP channel by
// the local address of its socket, the master is the peer. Over UDP nothing connects:
// go-dnp3 opens the channel when it starts serving, and the event log says connected
// only once a master is known, when the first datagram arrives (or at once with
// --udp-peer).
type peerConn struct {
	net.PacketConn
	mu      sync.Mutex
	peer    string              // where the last datagram came from; "" before the first
	waiting []func(peer string) // what waits for the first datagram
}

func (c *peerConn) ReadFrom(b []byte) (int, net.Addr, error) {
	n, addr, err := c.PacketConn.ReadFrom(b)
	if addr != nil {
		c.setPeer(addr.String())
	}
	return n, addr, err
}

// setPeer records the master and runs what waited for the first one.
func (c *peerConn) setPeer(peer string) {
	c.mu.Lock()
	var waiting []func(string)
	if c.peer == "" {
		waiting, c.waiting = c.waiting, nil
	}
	c.peer = peer
	c.mu.Unlock()
	for _, f := range waiting {
		f(peer)
	}
}

// Peer returns the master the outstation answers: where the last datagram came from, or
// "" before the first.
func (c *peerConn) Peer() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.peer
}

// whenPeer calls f with the master: now when it is known, or else when the first
// datagram arrives.
func (c *peerConn) whenPeer(f func(peer string)) {
	c.mu.Lock()
	peer := c.peer
	if peer == "" {
		c.waiting = append(c.waiting, f)
	}
	c.mu.Unlock()
	if peer != "" {
		f(peer)
	}
}

// udpChannel returns the UDP socket when a is the channel go-dnp3 names after it.
func (st *Station) udpChannel(a net.Addr) *peerConn {
	if pp := st.udp.Load(); pp != nil && a != nil && a.String() == pp.LocalAddr().String() {
		return pp
	}
	return nil
}

// remoteText names the remote end of a channel in the event log: for UDP the master the
// outstation answers, for a stream its address.
func (st *Station) remoteText(a net.Addr) string {
	if a == nil {
		return ""
	}
	if pp := st.udpChannel(a); pp != nil {
		return pp.Peer()
	}
	return a.String()
}

// DialAndServe connects to the master at addr, with TLS when the options have it, serves
// the connection and connects again whenever it ends (the dual end point), until Close.
func (st *Station) DialAndServe(ctx context.Context, addr string) error {
	return st.srv.DialAndServe(ctx, addr, st.opts.Redial)
}

// ServeConn serves one stream, a serial port for example, until it ends or Close.
func (st *Station) ServeConn(rw io.ReadWriteCloser, remote net.Addr) error {
	return st.srv.ServeConn(rw, remote)
}

// Close stops the simulations, a pending restart and the outstation. A restart that is
// being carried out ends first; none starts after Close begins.
func (st *Station) Close() error {
	st.restartMu.Lock()
	if !st.closed {
		st.closed = true
		close(st.stop)
		if p := st.pending; p != nil && p.timer.Stop() {
			st.pending = nil
			st.wg.Done() // the timer's function will not run
		}
	}
	st.restartMu.Unlock()
	st.wg.Wait()
	return st.srv.Close()
}

func (st *Station) event(e types.ServerEvent) { st.emit(e, true) }

// emit logs an event, naming the outstation when it is about this one and the station
// shares its connections with others (Options.Tag).
func (st *Station) emit(e types.ServerEvent, own bool) {
	if st.opts.Log == nil {
		return
	}
	if own && st.opts.Tag {
		addr := st.model.Address()
		e.Outstation = &addr
	}
	if v, nonFinite := types.Finite(e.Value); nonFinite != "" {
		e.Value, e.NonFinite = v, nonFinite
	}
	e.Timestamp = timestamp(st.opts.Now())
	st.mu.Lock()
	defer st.mu.Unlock()
	st.opts.Log(e)
}

// timestamp is the time stamp of an event.
func timestamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z07:00") }

// handler executes controls and the optional functions of the outstation.
type handler struct {
	st *Station
}

// check returns the status a control gets before it is executed.
func (h *handler) check(c server.Command) (*control, app.CommandStatus) {
	kind := "analog"
	if c.GV.Group() == 12 {
		kind = "crob"
	}
	ctl, ok := h.st.controls[pointKey{controlTargets[kind][0], c.Index}]
	if !ok {
		return nil, app.StatusNotSupported
	}
	if ctl.status != nil {
		return ctl, *ctl.status
	}
	switch v := c.Value.(type) {
	case app.CROB:
		if c.GV != app.G12V1 {
			return ctl, app.StatusNotSupported // pattern control blocks are not simulated
		}
	case app.AnalogOutput:
		// A value is in range when it compares within both bounds, which NaN never does.
		if (ctl.spec.Min != nil && !(v.Value >= *ctl.spec.Min)) || (ctl.spec.Max != nil && !(v.Value <= *ctl.spec.Max)) {
			return ctl, app.StatusOutOfRange
		}
	}
	return ctl, app.StatusSuccess
}

func controlValue(v app.Value) any {
	switch c := v.(type) {
	case app.CROB:
		return dnp.CROBText(c)
	case app.AnalogOutput:
		return c.Value
	}
	return nil
}

// Select implements server.Handler.
func (h *handler) Select(_ context.Context, c server.Command) app.CommandStatus {
	_, status := h.check(c)
	h.st.event(types.ServerEvent{Event: "control", Function: "SELECT", Object: c.GV.String(), Index: new(c.Index), Value: controlValue(c.Value),
		Status: status.String(), Detail: fmt.Sprintf("master %d", c.Master)})
	return status
}

// Operate implements server.Handler.
func (h *handler) Operate(_ context.Context, c server.Command, op server.OperateType) app.CommandStatus {
	ctl, status := h.check(c)
	if status == app.StatusSuccess && op != server.SelectBeforeOperate && ctl.spec.SelectRequired {
		status = app.StatusNoSelect
	}
	detail := fmt.Sprintf("%s, master %d", op, c.Master)
	if status == app.StatusSuccess && ctl.target != nil {
		if applied := h.apply(ctl, c); applied != "" {
			detail += ", " + applied
		}
	}
	h.st.event(types.ServerEvent{Event: "control", Function: "OPERATE", Object: c.GV.String(), Index: new(c.Index), Value: controlValue(c.Value),
		Status: status.String(), Detail: detail})
	return status
}

// apply sets the target of a control and returns what changed.
func (h *handler) apply(ctl *control, c server.Command) string {
	db := h.st.srv.Database()
	t := ctl.target
	switch v := c.Value.(type) {
	case app.CROB:
		var on bool
		switch {
		case v.TripClose == app.TCCClose:
			on = true
		case v.TripClose == app.TCCTrip:
			on = false
		case v.Op == app.OpLatchOn || v.Op == app.OpPulseOn:
			on = true
		case v.Op == app.OpLatchOff || v.Op == app.OpPulseOff:
			on = false
		default:
			return ""
		}
		cur, _ := db.Get(t.t, t.index)
		b, _ := cur.(app.Binary)
		b.Value, b.Time = on, 0
		_ = db.Update(t.t, t.index, b, server.EventOnChange)
		return fmt.Sprintf("%s %d = %t", typeName(t.t), t.index, on)
	case app.AnalogOutput:
		cur, _ := db.Get(t.t, t.index)
		a, _ := cur.(app.Analog)
		a.Value, a.Time = v.Value, 0
		_ = db.Update(t.t, t.index, a, server.EventOnChange)
		return fmt.Sprintf("%s %d = %g", typeName(t.t), t.index, v.Value)
	}
	return ""
}

// Restart implements server.RestartHandler. There is at most one pending restart: a
// request while one is pending is answered with the time left, and a cold request makes a
// pending warm restart cold.
func (h *handler) Restart(_ context.Context, cold bool) (time.Duration, error) {
	return h.st.scheduleRestart(cold)
}

func (st *Station) scheduleRestart(cold bool) (time.Duration, error) {
	kind := restartKind(cold)
	delay := time.Duration(st.model.Outstation.RestartDelay)
	if delay == 0 {
		st.event(types.ServerEvent{Event: "restart", Detail: kind + " restart refused: the model has no restart_delay"})
		return 0, errors.New("restarts are not enabled")
	}
	st.restartMu.Lock()
	if st.closed {
		st.restartMu.Unlock()
		st.event(types.ServerEvent{Event: "restart", Detail: kind + " restart refused: the outstation is stopping"})
		return 0, errors.New("the outstation is stopping")
	}
	if p := st.pending; p != nil {
		upgraded := cold && !p.cold
		p.cold = p.cold || cold
		left := max(time.Until(p.due), 0)
		due := restartKind(p.cold)
		st.restartMu.Unlock()
		detail := fmt.Sprintf("%s restart requested: the pending %s restart is due in %s", kind, due, left)
		if upgraded {
			detail = fmt.Sprintf("cold restart requested: the pending restart is now cold, due in %s", left)
		}
		st.event(types.ServerEvent{Event: "restart", Detail: detail})
		return left, nil
	}
	p := &pendingRestart{cold: cold, due: time.Now().Add(delay)}
	st.wg.Add(1)
	p.timer = time.AfterFunc(delay, func() { st.restartDue(p) })
	st.pending = p
	st.restartMu.Unlock()
	st.event(types.ServerEvent{Event: "restart", Detail: fmt.Sprintf("%s restart in %s", kind, delay)})
	return delay, nil
}

// restartDue carries out the pending restart p, unless Close came first.
func (st *Station) restartDue(p *pendingRestart) {
	defer st.wg.Done()
	st.restartMu.Lock()
	if st.closed || st.pending != p {
		st.restartMu.Unlock()
		return
	}
	st.pending = nil
	cold := p.cold
	st.restartMu.Unlock()
	if cold {
		_ = st.load(true)
	}
	st.srv.Restart()
	st.event(types.ServerEvent{Event: "restart", Detail: restartKind(cold) + " restart done"})
}

func restartKind(cold bool) string {
	if cold {
		return "cold"
	}
	return "warm"
}

// SetTime implements server.TimeHandler.
func (h *handler) SetTime(_ context.Context, t time.Time) {
	h.st.event(types.ServerEvent{Event: "time-sync", Detail: t.UTC().Format("2006-01-02T15:04:05.000Z07:00")})
}

// userAttributes are the attributes of set 0 that IEEE 1815-2012 leaves to the user to
// assign: the ones a master may write, when the model has them.
var userAttributes = map[uint8]bool{
	app.AttrOwnerName: true, app.AttrUserLocation: true, app.AttrUserID: true, app.AttrUserDeviceName: true,
}

// WriteAttribute implements server.WriteHandler. Of set 0 the user-assigned attributes the
// model gives can be written; others are refused (PARAMETER_ERROR).
func (h *handler) WriteAttribute(_ context.Context, variation uint8, a app.Attribute) error {
	e := types.ServerEvent{Event: "write", Object: "g0v" + fmt.Sprint(variation), Value: a.Text(), Detail: dnp.AttributeName(variation)}
	if !userAttributes[variation] || !h.st.hasAttribute(variation) {
		e.Detail += ": refused, not a writable attribute"
		h.st.event(e)
		return fmt.Errorf("attribute %d is not writable", variation)
	}
	h.st.event(e)
	return nil
}

// WriteAttributeSet implements server.AttributeSetWriteHandler.
func (h *handler) WriteAttributeSet(_ context.Context, set uint16, variation uint8, a app.Attribute) error {
	h.st.event(types.ServerEvent{Event: "write", Object: "g0v" + fmt.Sprint(variation), Value: dnp.AttributeValue(a, set), Detail: fmt.Sprintf("attribute set %d", set)})
	return nil
}

// Application implements server.ApplicationHandler: the management functions are accepted
// and logged, except those the model refuses.
func (h *handler) Application(_ context.Context, fc app.FunctionCode, _ []app.Header) app.IIN {
	e := types.ServerEvent{Event: "manage", Function: fc.String()}
	for _, name := range h.st.model.Outstation.RefusedFunctions {
		if refused, err := dnp.ManagementFunction(name); err == nil && refused == fc {
			e.Detail = "refused"
			h.st.event(e)
			return app.IINNoFuncCodeSupport
		}
	}
	h.st.event(e)
	return 0
}

// errReadOnly refuses a WRITE of an octet string the model marks read_only.
var errReadOnly = errors.New("the octet string is read-only")

// WriteOctetString implements server.WriteHandler. go-dnp3 (v1.16.0 and later) asks
// before it stores the octet string: one refused here keeps its value and makes no event,
// and the WRITE is answered with IIN2.2.
func (h *handler) WriteOctetString(_ context.Context, i uint32, data []byte) error {
	e := types.ServerEvent{Event: "write", Object: "g110", Index: new(i), Value: string(data)}
	if h.st.readOnly(i) {
		e.Detail = "refused: read-only"
		h.st.event(e)
		return errReadOnly
	}
	h.st.event(e)
	return nil
}

// readOnly reports whether the model marks octet string i read_only.
func (st *Station) readOnly(i uint32) bool {
	for _, p := range st.model.Points {
		if p.ReadOnly && p.Index == i && pointTypes[strings.ToLower(strings.TrimSpace(p.Type))] == server.OctetString {
			return true
		}
	}
	return false
}

// simulate starts a goroutine per simulated point.
func (st *Station) simulate() {
	for _, p := range st.model.Points {
		if p.Simulate == nil {
			continue
		}
		t := pointTypes[strings.ToLower(strings.TrimSpace(p.Type))]
		st.wg.Add(1)
		go st.run(t, p)
	}
}

func (st *Station) run(t server.PointType, p PointSpec) {
	defer st.wg.Done()
	s := p.Simulate
	tick := time.NewTicker(time.Duration(s.Interval))
	defer tick.Stop()
	db := st.srv.Database()
	step := s.Step
	if step == 0 {
		step = 1
	}
	for n := 1; ; n++ {
		select {
		case <-st.stop:
			return
		case <-tick.C:
		}
		cur, ok := db.Get(t, p.Index)
		if !ok {
			continue
		}
		var next app.Value
		switch v := cur.(type) {
		case app.Binary:
			v.Value, v.Time = !v.Value, 0
			next = v
		case app.DoubleBitBinary:
			v.Value, v.Time = app.DoubleBitOn, 0
			if cur.(app.DoubleBitBinary).Value == app.DoubleBitOn {
				v.Value = app.DoubleBitOff
			}
			next = v
		case app.Counter:
			v.Value, v.Time = counterValue(s, v.Value, n, step), 0
			next = v
		case app.Analog:
			v.Value, v.Time = simValue(s, v.Value, n, step), 0
			next = v
		}
		if next != nil {
			_ = db.Update(t, p.Index, next, server.EventOnChange)
		}
	}
}

// counterValue returns the next value of a simulated counter: count adds step and wraps
// past 4 294 967 295 to 0; ramp, sine and random follow simValue, rounded to a whole
// number the counter can hold.
func counterValue(s *SimSpec, cur uint32, n int, step float64) uint32 {
	if !strings.EqualFold(s.Mode, "ramp") && !strings.EqualFold(s.Mode, "sine") && !strings.EqualFold(s.Mode, "random") {
		return uint32((int64(cur) + int64(step)) & math.MaxUint32)
	}
	v := math.Round(simValue(s, float64(cur), n, step))
	switch {
	case v <= 0:
		return 0
	case v >= math.MaxUint32:
		return math.MaxUint32
	}
	return uint32(v)
}

// randomFraction returns a uniformly distributed number in [0, 1) from crypto/rand: the 53
// bits a float64 holds exactly. crypto/rand.Read does not fail (it ends the program if the
// system's random source ever does).
func randomFraction() float64 {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return float64(binary.BigEndian.Uint64(b[:])>>11) / (1 << 53)
}

// simValue returns the next value of a numeric simulation.
func simValue(s *SimSpec, cur float64, n int, step float64) float64 {
	switch strings.ToLower(s.Mode) {
	case "ramp":
		next := cur + step
		if next > s.Max || next < s.Min {
			next = s.Min
		}
		return next
	case "sine":
		period := s.Step
		if period == 0 {
			period = 60
		}
		mid, amp := (s.Max+s.Min)/2, (s.Max-s.Min)/2
		return mid + amp*math.Sin(2*math.Pi*float64(n)/period)
	case "random":
		return s.Min + randomFraction()*(s.Max-s.Min)
	default: // count
		return cur + step
	}
}

// eventMetrics turns the callbacks of the outstation into events of the log, and hands them
// on to the --debug trace.
type eventMetrics struct {
	st    *Station
	trace dnp3.Metrics
}

func (m *eventMetrics) OnConnect(remote net.Addr) {
	if pp := m.st.udpChannel(remote); pp != nil {
		// Over UDP the channel opens before any master has sent anything: connected is
		// logged when the first datagram names one.
		pp.whenPeer(func(peer string) {
			m.st.udpUp.Store(true)
			m.st.event(types.ServerEvent{Event: "connected", Remote: peer})
		})
	} else {
		m.st.event(types.ServerEvent{Event: "connected", Remote: m.st.remoteText(remote)})
	}
	if m.trace != nil {
		m.trace.OnConnect(remote)
	}
}

func (m *eventMetrics) OnDisconnect(remote net.Addr, err error) {
	e := types.ServerEvent{Event: "disconnected", Remote: m.st.remoteText(remote)}
	if err != nil {
		e.Detail = err.Error()
	}
	// A UDP channel no master ever sent to was never logged as connected, nor is it as
	// disconnected.
	if m.st.udpChannel(remote) == nil || m.st.udpUp.Swap(false) {
		m.st.event(e)
	}
	if m.trace != nil {
		m.trace.OnDisconnect(remote, err)
	}
}

func (m *eventMetrics) OnFrameSent(remote net.Addr, f *link.Frame, size int) {
	if m.trace != nil {
		m.trace.OnFrameSent(remote, f, size)
	}
}

func (m *eventMetrics) OnFrameReceived(remote net.Addr, f *link.Frame, size int) {
	if m.trace != nil {
		m.trace.OnFrameReceived(remote, f, size)
	}
}

func (m *eventMetrics) OnFramingError(remote net.Addr, err error) {
	if m.trace != nil {
		m.trace.OnFramingError(remote, err)
	}
}

func (m *eventMetrics) OnFragmentSent(remote net.Addr, f *app.Fragment, size int) {
	if m.trace != nil {
		m.trace.OnFragmentSent(remote, f, size)
	}
}

func (m *eventMetrics) OnFragmentReceived(remote net.Addr, f *app.Fragment, size int) {
	if m.trace != nil {
		m.trace.OnFragmentReceived(remote, f, size)
	}
}

func (m *eventMetrics) OnDecodeError(remote net.Addr, err error) {
	m.st.event(types.ServerEvent{Event: "error", Remote: m.st.remoteText(remote), Detail: "undecodable request: " + err.Error()})
	if m.trace != nil {
		m.trace.OnDecodeError(remote, err)
	}
}

// OnHandled implements dnp3.ServerMetrics.
func (m *eventMetrics) OnHandled(remote net.Addr, fc app.FunctionCode, d time.Duration) {
	m.st.event(types.ServerEvent{Event: "request", Remote: m.st.remoteText(remote), Function: fc.String(), Detail: fmt.Sprintf("%.1f ms", float64(d)/float64(time.Millisecond))})
}

// OnEventsDiscarded implements dnp3.ServerMetrics.
func (m *eventMetrics) OnEventsDiscarded(class int, n int) {
	m.st.event(types.ServerEvent{Event: "events-discarded", Detail: fmt.Sprintf("%d events of class %d: the buffer is full", n, class)})
}

// OnUnsolicited implements dnp3.ServerMetrics.
func (m *eventMetrics) OnUnsolicited(remote net.Addr, events int, err error) {
	e := types.ServerEvent{Event: "unsolicited", Remote: m.st.remoteText(remote), Detail: fmt.Sprintf("%d events confirmed", events)}
	if events == 0 {
		e.Detail = "null response confirmed"
	}
	if err != nil {
		e.Detail = fmt.Sprintf("%d events not confirmed: %v", events, err)
	}
	m.st.event(e)
}
