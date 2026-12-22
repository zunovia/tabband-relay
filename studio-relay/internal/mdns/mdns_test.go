package mdns

import (
	"encoding/json"
	"net"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

func TestRelayIDVectors(t *testing.T) {
	data, err := os.ReadFile("../../../testvectors/relay_id.json")
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Cases []struct {
			Name    string `json:"name"`
			Pin     string `json:"pin"`
			RelayID string `json:"relay_id"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Cases) < 3 {
		t.Fatalf("only %d cases", len(v.Cases))
	}
	seen := map[string]bool{}
	for _, c := range v.Cases {
		got := RelayID(c.Pin)
		if got != c.RelayID {
			t.Errorf("%s: RelayID = %q, want %q", c.Name, got, c.RelayID)
		}
		if len(got) != IDLength || strings.ContainsAny(got, "=+/") {
			t.Errorf("%s: bad id %q", c.Name, got)
		}
		seen[got] = true
	}
	if len(seen) != len(v.Cases) {
		t.Error("two different pins gave the same id")
	}
	// The pin itself must not appear in the id (it is only derived from it).
	if strings.Contains(RelayID("abc"), "abc") {
		t.Error("id contains the pin")
	}
}

func rec() Records {
	return Records{
		ID: "e0qlJcoC7seZPfim", Port: 23800,
		V4: []netip.Addr{netip.MustParseAddr("192.168.1.20")},
		V6: []netip.Addr{netip.MustParseAddr("fd00::20")},
	}
}

func ask(t *testing.T, r Records, name string, typ dnsmessage.Type, unicastBit, legacy bool) (Found, bool, bool, []byte) {
	t.Helper()
	q, err := Query(name, typ, unicastBit)
	if err != nil {
		t.Fatal(err)
	}
	reply, uni, ok := r.Answer(q, legacy)
	if !ok {
		return Found{}, uni, false, nil
	}
	f, err := Parse(reply)
	if err != nil {
		t.Fatalf("reply does not parse: %v", err)
	}
	return f, uni, true, reply
}

func TestPTRAnswerCarriesEverything(t *testing.T) {
	r := rec()
	f, _, ok, _ := ask(t, r, ServiceType, dnsmessage.TypePTR, false, false)
	if !ok {
		t.Fatal("no answer to PTR")
	}
	if f.ID != r.ID || f.Port != 23800 {
		t.Errorf("got id=%q port=%d", f.ID, f.Port)
	}
	if len(f.IPs) != 2 {
		t.Errorf("ips = %v, want the v4 and the v6 address", f.IPs)
	}
	want := map[string]bool{"id=" + r.ID: true, "v=1": true}
	if len(f.TXT) != 2 || !want[f.TXT[0]] || !want[f.TXT[1]] {
		t.Errorf("TXT = %v, want exactly id and v", f.TXT)
	}
}

func TestOtherQuestions(t *testing.T) {
	r := rec()
	if f, _, ok, _ := ask(t, r, r.Instance(), dnsmessage.TypeSRV, false, false); !ok || f.Port != 23800 || len(f.IPs) == 0 {
		t.Errorf("SRV: ok=%v %+v", ok, f)
	}
	if f, _, ok, _ := ask(t, r, r.Instance(), dnsmessage.TypeTXT, false, false); !ok || f.ID != r.ID {
		t.Errorf("TXT: ok=%v %+v", ok, f)
	}
	if f, _, ok, _ := ask(t, r, r.Host(), dnsmessage.TypeA, false, false); !ok || len(f.IPs) != 1 || f.IPs[0].String() != "192.168.1.20" {
		t.Errorf("A: ok=%v %+v", ok, f)
	}
	if f, _, ok, _ := ask(t, r, r.Host(), dnsmessage.TypeAAAA, false, false); !ok || len(f.IPs) != 1 || f.IPs[0].String() != "fd00::20" {
		t.Errorf("AAAA: ok=%v %+v", ok, f)
	}
	// case-insensitive names
	if _, _, ok, _ := ask(t, r, strings.ToUpper(ServiceType), dnsmessage.TypePTR, false, false); !ok {
		t.Error("an upper-case name must still match")
	}
	// the meta query lists the service type
	_, _, ok, reply := ask(t, r, metaQuery, dnsmessage.TypePTR, false, false)
	if !ok || !strings.Contains(string(reply), "_studiorelay") {
		t.Error("meta query not answered with the service type")
	}
}

func TestIgnoredQuestions(t *testing.T) {
	r := rec()
	cases := []struct {
		name string
		typ  dnsmessage.Type
	}{
		{"_other._tcp.local.", dnsmessage.TypePTR},
		{"example.local.", dnsmessage.TypeA},
		{r.Instance(), dnsmessage.TypeA},  // wrong type for that name
		{ServiceType, dnsmessage.TypeTXT}, // wrong type for that name
		{r.Host(), dnsmessage.TypeTXT},    // not asked for by this relay
		{ServiceType, dnsmessage.TypeALL}, // ANY is not answered
		{r.Host(), dnsmessage.TypeMX},
		{ServiceType, dnsmessage.TypeAXFR},
	}
	for _, c := range cases {
		if _, _, ok, _ := ask(t, r, c.name, c.typ, false, false); ok {
			t.Errorf("%s %v was answered", c.name, c.typ)
		}
	}
	// no IPv6 address: an AAAA question gets no answer
	r6 := r
	r6.V6 = nil
	if _, _, ok, _ := ask(t, r6, r.Host(), dnsmessage.TypeAAAA, false, false); ok {
		t.Error("AAAA answered without an IPv6 address")
	}
}

func TestMalformedAndResponses(t *testing.T) {
	r := rec()
	for _, in := range [][]byte{nil, {1, 2, 3}, make([]byte, 11), []byte(strings.Repeat("\xff", 200))} {
		if _, _, ok := r.Answer(in, false); ok {
			t.Errorf("answered %x", in)
		}
	}
	// a response packet must not be answered (mDNS loops its own packets back)
	ann, err := r.Announcement(false)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok := r.Answer(ann, false); ok {
		t.Error("answered an announcement")
	}
	// opcode != 0
	q, _ := Query(ServiceType, dnsmessage.TypePTR, false)
	q[2] |= 1 << 3
	if _, _, ok := r.Answer(q, false); ok {
		t.Error("answered a non-standard opcode")
	}
}

func TestUnicastAndLegacy(t *testing.T) {
	r := rec()
	_, uni, ok, _ := ask(t, r, ServiceType, dnsmessage.TypePTR, true, false)
	if !ok || !uni {
		t.Errorf("QU bit: ok=%v unicast=%v", ok, uni)
	}
	_, uni, ok, _ = ask(t, r, ServiceType, dnsmessage.TypePTR, false, false)
	if !ok || uni {
		t.Errorf("no QU bit: ok=%v unicast=%v", ok, uni)
	}
	// legacy: echo the ID and the question, TTL <= 10
	q, _ := Query(ServiceType, dnsmessage.TypePTR, false)
	q[0], q[1] = 0xAB, 0xCD
	reply, _, ok := r.Answer(q, true)
	if !ok {
		t.Fatal("no legacy answer")
	}
	var p dnsmessage.Parser
	h, err := p.Start(reply)
	if err != nil || h.ID != 0xABCD || !h.Response || !h.Authoritative {
		t.Fatalf("header %+v err %v", h, err)
	}
	qs, _ := p.AllQuestions()
	if len(qs) != 1 || !strings.EqualFold(qs[0].Name.String(), ServiceType) {
		t.Errorf("questions not echoed: %v", qs)
	}
	hs := answerHeaders(t, &p)
	if len(hs) == 0 {
		t.Error("no answers")
	}
	for _, a := range hs {
		if a.TTL > legacyTTL {
			t.Errorf("legacy TTL %d", a.TTL)
		}
	}
	// mDNS reply: ID 0, no question
	reply, _, _ = r.Answer(q, false)
	var p2 dnsmessage.Parser
	h2, _ := p2.Start(reply)
	qs2, _ := p2.AllQuestions()
	if h2.ID != 0 || len(qs2) != 0 {
		t.Errorf("mDNS reply should have id 0 and no question: %+v %v", h2, qs2)
	}
}

// answerHeaders lists the headers of the answer section (the parser must be
// positioned after the questions).
func answerHeaders(t *testing.T, p *dnsmessage.Parser) []dnsmessage.ResourceHeader {
	t.Helper()
	var out []dnsmessage.ResourceHeader
	for {
		h, err := p.AnswerHeader()
		if err == dnsmessage.ErrSectionDone {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, h)
		if err := p.SkipAnswer(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAnnouncementAndGoodbye(t *testing.T) {
	r := rec()
	for _, goodbye := range []bool{false, true} {
		pkt, err := r.Announcement(goodbye)
		if err != nil {
			t.Fatal(err)
		}
		var p dnsmessage.Parser
		if _, err := p.Start(pkt); err != nil {
			t.Fatal(err)
		}
		if err := p.SkipAllQuestions(); err != nil {
			t.Fatal(err)
		}
		hs := answerHeaders(t, &p)
		if len(hs) < 5 {
			t.Fatalf("answers %d", len(hs))
		}
		for _, a := range hs {
			if (a.TTL == 0) != goodbye {
				t.Errorf("goodbye=%v but TTL=%d (%v)", goodbye, a.TTL, a.Type)
			}
		}
	}
}

// Nothing secret is in any record: only the id, v=1, the port, the host name
// and addresses. The pairing code, token and PC name never reach this package,
// but the records must also not contain the pin it was derived from.
func TestNoSecretsInRecords(t *testing.T) {
	pin := "vzojwOwS6eeGoeQ0LPeQoyN72t7l2kSrkkK7xh38cPY"
	r := rec()
	r.ID = RelayID(pin)
	pkt, _ := r.Announcement(false)
	if strings.Contains(string(pkt), pin) || strings.Contains(string(pkt), pin[:20]) {
		t.Error("the pin is in the announcement")
	}
	if strings.Count(string(pkt), "id=") != 1 {
		t.Error("expected exactly one id entry")
	}
}

func newTestResponder(addrs []net.IP, ifs []iface) *Responder {
	r := &Responder{opt: Options{ID: "e0qlJcoC7seZPfim", Port: 23800, Addrs: func() []net.IP { return addrs }}, joined: map[int]bool{}}
	r.ifaces = ifs
	return r
}

func TestPlanChoosesInterfaceAndMode(t *testing.T) {
	wifi := iface{Index: 5, Name: "wifi", Prefixes: []netip.Prefix{netip.MustParsePrefix("192.168.1.20/24")}}
	vpn := iface{Index: 9, Name: "vm", Prefixes: []netip.Prefix{netip.MustParsePrefix("10.1.1.2/24")}}
	r := newTestResponder([]net.IP{net.ParseIP("192.168.1.20"), net.ParseIP("10.1.1.2")}, []iface{wifi, vpn})
	q, _ := Query(ServiceType, dnsmessage.TypePTR, false)

	// from a phone on the wifi, port 5353: multicast on the wifi, with the wifi address only
	got := r.plan(q, netip.MustParseAddrPort("192.168.1.77:5353"))
	if len(got) != 1 || got[0].Iface != 5 || got[0].To.IsValid() {
		t.Fatalf("plan = %+v", got)
	}
	f, err := Parse(got[0].Pkt)
	if err != nil || len(f.IPs) != 1 || f.IPs[0].String() != "192.168.1.20" {
		t.Errorf("wifi reply should hold only the wifi address: %v %v", f.IPs, err)
	}
	// from the other network
	got = r.plan(q, netip.MustParseAddrPort("10.1.1.9:5353"))
	if f, _ := Parse(got[0].Pkt); len(got) != 1 || got[0].Iface != 9 || len(f.IPs) != 1 || f.IPs[0].String() != "10.1.1.2" {
		t.Errorf("vm plan = %+v", got)
	}
	// legacy resolver (source port not 5353): unicast, with its query id echoed
	got = r.plan(q, netip.MustParseAddrPort("192.168.1.77:50000"))
	if len(got) != 1 || got[0].To != netip.MustParseAddrPort("192.168.1.77:50000") || got[0].Iface != 0 {
		t.Errorf("legacy plan = %+v", got)
	}
	// QU bit: unicast to the sender
	qu, _ := Query(ServiceType, dnsmessage.TypePTR, true)
	got = r.plan(qu, netip.MustParseAddrPort("192.168.1.77:5353"))
	if len(got) != 1 || !got[0].To.IsValid() {
		t.Errorf("QU plan = %+v", got)
	}
	// a sender from the internet is ignored
	if got := r.plan(q, netip.MustParseAddrPort("8.8.8.8:5353")); len(got) != 0 {
		t.Errorf("answered a public address: %+v", got)
	}
	// no address at all: say nothing
	empty := newTestResponder(nil, []iface{wifi})
	if got := empty.plan(q, netip.MustParseAddrPort("192.168.1.77:5353")); len(got) != 0 {
		t.Errorf("answered without an address: %+v", got)
	}
	// link-local IPv6 is never published
	ll := newTestResponder([]net.IP{net.ParseIP("fe80::1"), net.ParseIP("192.168.1.20")}, []iface{wifi})
	rc := ll.recordsFor(&wifi)
	if len(rc.V6) != 0 || len(rc.V4) != 1 {
		t.Errorf("records = %+v", rc)
	}
}

func TestBucket(t *testing.T) {
	b := newBucket(3, 1)
	now := time.Unix(1000, 0)
	for i := 0; i < 3; i++ {
		if !b.allow(now) {
			t.Fatalf("call %d refused", i)
		}
	}
	if b.allow(now) {
		t.Error("4th call in the same instant allowed")
	}
	if !b.allow(now.Add(1500 * time.Millisecond)) {
		t.Error("not refilled after 1.5 s")
	}
}

// Unicast replies are rationed per destination and in total, so a forged sender
// address cannot make this computer flood someone else.
func TestUnicastRepliesAreRationed(t *testing.T) {
	r := &Responder{uniAll: newBucket(40, 20)}
	now := time.Unix(1000, 0)
	to := func(s string) send { return send{To: netip.MustParseAddrPort(s)} }

	// one destination: only the burst gets through in an instant
	got := 0
	for i := 0; i < 100; i++ {
		if r.allowSend(to("192.168.1.50:5353"), now) {
			got++
		}
	}
	if got != uniPeerBurst {
		t.Errorf("one destination received %d replies in an instant, want %d", got, uniPeerBurst)
	}
	// ... and it recovers after a while
	if !r.allowSend(to("192.168.1.50:5353"), now.Add(time.Second)) {
		t.Error("a destination was never served again")
	}
	// the port does not matter, the address does
	if r.allowSend(to("192.168.1.50:6000"), now) {
		t.Error("another port of the same address got its own allowance")
	}
	// many different destinations: the shared bucket caps the total
	total := 0
	for i := 0; i < 400; i++ {
		a := netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, 0, byte(i / 250), byte(i%250 + 1)}), 5353)
		if r.allowSend(send{To: a}, now) {
			total++
		}
	}
	if total > 40 {
		t.Errorf("%d replies to different destinations in an instant, want at most 40", total)
	}
	// the table of destinations stays bounded
	r2 := &Responder{uniAll: newBucket(1e9, 1e9)}
	for i := 0; i < 5000; i++ {
		a := netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, byte(i >> 8), byte(i), 1}), 5353)
		r2.allowSend(send{To: a}, now)
	}
	if len(r2.uniPeer) > uniPeerMax {
		t.Errorf("remembers %d destinations", len(r2.uniPeer))
	}
	// quiet entries are forgotten, so new destinations are served again later
	if !r2.allowSend(to("172.16.0.1:5353"), now.Add(time.Minute)) {
		t.Error("a new destination was refused for good after the table filled")
	}
	// multicast uses its own bucket
	r3 := &Responder{limiter: newBucket(2, 1)}
	m := send{Iface: 1}
	if !r3.allowSend(m, now) || !r3.allowSend(m, now) || r3.allowSend(m, now) {
		t.Error("multicast ration changed")
	}
}

func TestStartRejectsBadOptions(t *testing.T) {
	if _, err := Start(Options{}); err == nil {
		t.Error("empty options accepted")
	}
}
