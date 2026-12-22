package mdns

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"time"

	"golang.org/x/net/ipv4"
)

const (
	mdnsPort    = 5353
	rescanEvery = 5 * time.Second
	maxPacket   = 9000
)

var group4 = net.IPv4(224, 0, 0, 251)

// iface is what the responder knows about one network interface.
type iface struct {
	Index    int
	Name     string
	Prefixes []netip.Prefix
}

func (f iface) contains(a netip.Addr) bool {
	a = a.Unmap()
	for _, p := range f.Prefixes {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// send is one packet the responder wants to put on the wire.
type send struct {
	Pkt   []byte
	To    netip.AddrPort // unicast target; invalid for multicast
	Iface int            // interface index for multicast; 0 for unicast
}

// Options for Start.
type Options struct {
	ID   string // relay_id
	Port int    // the relay's TLS port
	// Addrs returns the relay's current LAN addresses; it is called again every
	// few seconds, and a change is announced.
	Addrs  func() []net.IP
	Logger *slog.Logger
	// Interfaces and ListenAddr are for tests; leave nil/empty in production.
	Interfaces func() ([]net.Interface, error)
	ListenAddr string
}

// Responder answers mDNS questions about this relay.
type Responder struct {
	opt    Options
	log    *slog.Logger
	pc     *ipv4.PacketConn
	cancel context.CancelFunc
	done   chan struct{}

	mu     sync.Mutex
	ifaces []iface
	joined map[int]bool
	lastIP string

	sendMu  sync.Mutex
	limiter bucket // multicast replies, all together
	wg      sync.WaitGroup

	// Unicast replies are rationed too: a sender's address can be forged on the
	// LAN, and a small question gets a several times larger answer, so without a
	// limit this computer could be used to flood someone else. Each destination
	// gets a small bucket and all destinations share one.
	uniMu   sync.Mutex
	uniAll  bucket
	uniPeer map[netip.Addr]*bucket
}

// Start joins the mDNS group and begins answering. It returns an error when the
// port cannot be shared (the relay then works without the advertisement).
func Start(o Options) (*Responder, error) {
	if o.ID == "" || o.Port <= 0 || o.Port > 65535 || o.Addrs == nil {
		return nil, errors.New("mdns: ID, Port and Addrs are required")
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Interfaces == nil {
		o.Interfaces = net.Interfaces
	}
	if o.ListenAddr == "" {
		o.ListenAddr = fmt.Sprintf("0.0.0.0:%d", mdnsPort)
	}
	lc := net.ListenConfig{Control: ReuseControl}
	conn, err := lc.ListenPacket(context.Background(), "udp4", o.ListenAddr)
	if err != nil {
		return nil, fmt.Errorf("mdns: cannot listen on %s: %w", o.ListenAddr, err)
	}
	pc := ipv4.NewPacketConn(conn)
	_ = pc.SetMulticastTTL(255)
	_ = pc.SetMulticastLoopback(true)
	ctx, cancel := context.WithCancel(context.Background())
	r := &Responder{opt: o, log: o.Logger, pc: pc, cancel: cancel, done: make(chan struct{}), joined: map[int]bool{}}
	r.limiter = newBucket(40, 20)
	r.uniAll = newBucket(40, 20)
	r.rescan()
	if len(r.joinedIndexes()) == 0 {
		_ = pc.Close()
		cancel()
		return nil, errors.New("mdns: no network interface could join the multicast group")
	}
	r.wg.Add(2)
	go func() { defer r.wg.Done(); r.readLoop(ctx) }()
	go func() { defer r.wg.Done(); r.watchLoop(ctx) }()
	return r, nil
}

// Close says goodbye (TTL 0) and stops.
func (r *Responder) Close() {
	r.cancel()
	r.announce(true)
	_ = r.pc.Close()
	r.wg.Wait()
}

// ifaceInfo lists the interfaces that can carry mDNS, with their IPv4/IPv6 networks.
func (r *Responder) scanInterfaces() []iface {
	list, err := r.opt.Interfaces()
	if err != nil {
		return nil
	}
	var out []iface
	for _, ni := range list {
		if ni.Flags&net.FlagUp == 0 || ni.Flags&net.FlagMulticast == 0 || ni.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := ni.Addrs()
		if err != nil {
			continue
		}
		f := iface{Index: ni.Index, Name: ni.Name}
		has4 := false
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip, ok := netip.AddrFromSlice(ipn.IP)
			if !ok {
				continue
			}
			ones, _ := ipn.Mask.Size()
			ip = ip.Unmap()
			if ip.Is4() {
				has4 = true
			}
			if p, err := ip.Prefix(ones); err == nil {
				f.Prefixes = append(f.Prefixes, p)
			}
		}
		if has4 {
			out = append(out, f)
		}
	}
	return out
}

// rescan refreshes the interface list and joins the group on new ones.
func (r *Responder) rescan() {
	ifs := r.scanInterfaces()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ifaces = ifs
	seen := map[int]bool{}
	for _, f := range ifs {
		seen[f.Index] = true
		if r.joined[f.Index] {
			continue
		}
		ni, err := net.InterfaceByIndex(f.Index)
		if err != nil {
			continue
		}
		if err := r.pc.JoinGroup(ni, &net.UDPAddr{IP: group4}); err != nil {
			r.log.Debug("mdns: cannot join the group", "interface", f.Name, "err", err)
			continue
		}
		r.joined[f.Index] = true
	}
	for idx := range r.joined {
		if !seen[idx] {
			delete(r.joined, idx)
		}
	}
}

func (r *Responder) joinedIndexes() []int {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []int
	for idx := range r.joined {
		out = append(out, idx)
	}
	return out
}

// recordsFor returns the records for one interface: the relay's addresses that
// live on that interface's networks (or all of them when none does, for example
// an address held by another adapter).
func (r *Responder) recordsFor(f *iface) Records {
	rec := Records{ID: r.opt.ID, Port: uint16(r.opt.Port)}
	var matched, all []netip.Addr
	for _, ip := range r.opt.Addrs() {
		a, ok := netip.AddrFromSlice(ip)
		if !ok {
			continue
		}
		a = a.Unmap()
		all = append(all, a)
		if f != nil && f.contains(a) {
			matched = append(matched, a)
		}
	}
	use := matched
	if len(use) == 0 {
		use = all
	}
	for _, a := range use {
		switch {
		case a.Is4():
			rec.V4 = append(rec.V4, a)
		case a.Is6() && !a.IsLinkLocalUnicast():
			rec.V6 = append(rec.V6, a)
		}
	}
	return rec
}

func (r *Responder) ifaceFor(src netip.Addr) *iface {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.ifaces {
		if r.ifaces[i].contains(src) {
			f := r.ifaces[i]
			return &f
		}
	}
	return nil
}

// acceptable says whether a packet's sender is on a local network.
func acceptable(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() || netip.MustParsePrefix("100.64.0.0/10").Contains(a)
}

// plan decides what to send for one received packet.
func (r *Responder) plan(pkt []byte, from netip.AddrPort) []send {
	if !acceptable(from.Addr()) {
		return nil
	}
	legacy := from.Port() != mdnsPort
	f := r.ifaceFor(from.Addr())
	rec := r.recordsFor(f)
	if len(rec.V4) == 0 && len(rec.V6) == 0 {
		return nil // no address to give: say nothing
	}
	reply, unicast, ok := rec.Answer(pkt, legacy)
	if !ok {
		return nil
	}
	if legacy || unicast {
		return []send{{Pkt: reply, To: from}}
	}
	if f != nil {
		return []send{{Pkt: reply, Iface: f.Index}}
	}
	// The sender is on no network we know: answer it directly.
	return []send{{Pkt: reply, To: from}}
}

func (r *Responder) readLoop(ctx context.Context) {
	buf := make([]byte, maxPacket)
	for {
		n, _, src, err := r.pc.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(100 * time.Millisecond)
			continue
		}
		ua, ok := src.(*net.UDPAddr)
		if !ok {
			continue
		}
		from := ua.AddrPort()
		for _, s := range r.plan(buf[:n], from) {
			r.transmit(s)
		}
	}
}

// Unicast limits: per destination address, and the number of destinations
// remembered at once.
const (
	uniPeerBurst = 5
	uniPeerRate  = 2.0
	uniPeerMax   = 512
	uniPeerIdle  = 10 * time.Second
)

// allowSend says whether this reply may go out now (multicast and unicast
// replies are both rationed).
func (r *Responder) allowSend(s send, now time.Time) bool {
	if !s.To.IsValid() {
		return r.limiter.allow(now)
	}
	dst := s.To.Addr().Unmap()
	r.uniMu.Lock()
	if r.uniPeer == nil {
		r.uniPeer = map[netip.Addr]*bucket{}
	}
	b := r.uniPeer[dst]
	if b == nil {
		if len(r.uniPeer) >= uniPeerMax {
			for a, pb := range r.uniPeer { // forget the ones that have been quiet
				if now.Sub(pb.lastUsed()) > uniPeerIdle {
					delete(r.uniPeer, a)
				}
			}
			if len(r.uniPeer) >= uniPeerMax {
				r.uniMu.Unlock()
				return false
			}
		}
		nb := newBucket(uniPeerBurst, uniPeerRate)
		b = &nb
		r.uniPeer[dst] = b
	}
	r.uniMu.Unlock()
	return b.allow(now) && r.uniAll.allow(now)
}

func (r *Responder) transmit(s send) {
	if !r.allowSend(s, time.Now()) {
		return // replies are rationed
	}
	r.sendMu.Lock()
	defer r.sendMu.Unlock()
	if s.To.IsValid() {
		if _, err := r.pc.WriteTo(s.Pkt, nil, net.UDPAddrFromAddrPort(s.To)); err != nil {
			r.log.Debug("mdns: unicast send failed", "err", err)
		}
		return
	}
	ni, err := net.InterfaceByIndex(s.Iface)
	if err != nil {
		return
	}
	if err := r.pc.SetMulticastInterface(ni); err != nil {
		r.log.Debug("mdns: cannot select interface", "interface", ni.Name, "err", err)
		return
	}
	if _, err := r.pc.WriteTo(s.Pkt, nil, &net.UDPAddr{IP: group4, Port: mdnsPort}); err != nil {
		r.log.Debug("mdns: multicast send failed", "interface", ni.Name, "err", err)
	}
}

// announce sends the records (or their goodbye) out of every joined interface.
func (r *Responder) announce(goodbye bool) {
	r.mu.Lock()
	var list []iface
	for _, f := range r.ifaces {
		if r.joined[f.Index] {
			list = append(list, f)
		}
	}
	r.mu.Unlock()
	for i := range list {
		f := list[i]
		rec := r.recordsFor(&f)
		if len(rec.V4) == 0 && len(rec.V6) == 0 {
			continue
		}
		pkt, err := rec.Announcement(goodbye)
		if err != nil {
			continue
		}
		r.transmit(send{Pkt: pkt, Iface: f.Index})
	}
}

func (r *Responder) addrSignature() string {
	s := ""
	for _, ip := range r.opt.Addrs() {
		s += ip.String() + ","
	}
	return s
}

// watchLoop announces at start (twice, a second apart) and again whenever the
// addresses or interfaces change.
func (r *Responder) watchLoop(ctx context.Context) {
	r.lastIP = r.addrSignature()
	r.announce(false)
	select {
	case <-ctx.Done():
		return
	case <-time.After(time.Second):
	}
	r.announce(false)
	t := time.NewTicker(rescanEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			before := len(r.joinedIndexes())
			r.rescan()
			sig := r.addrSignature()
			if sig != r.lastIP || len(r.joinedIndexes()) != before {
				r.lastIP = sig
				r.announce(false)
			}
		}
	}
}

// bucket is a small token bucket: capacity tokens, refilled per second.
type bucket struct {
	mu     sync.Mutex
	cap    float64
	rate   float64
	tokens float64
	last   time.Time
}

func newBucket(capacity, perSecond float64) bucket {
	return bucket{cap: capacity, rate: perSecond, tokens: capacity}
}

func (b *bucket) lastUsed() time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.last
}

func (b *bucket) allow(now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.last.IsZero() {
		b.tokens += now.Sub(b.last).Seconds() * b.rate
		if b.tokens > b.cap {
			b.tokens = b.cap
		}
	}
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
