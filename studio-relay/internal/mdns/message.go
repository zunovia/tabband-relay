package mdns

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/netip"
	"strings"

	"golang.org/x/net/dns/dnsmessage"
)

const (
	// ServiceType is the DNS-SD service the relay advertises.
	ServiceType = "_studiorelay._tcp.local."
	// metaQuery is the DNS-SD "list the service types" name.
	metaQuery = "_services._dns-sd._udp.local."
	// txtVersion is the only TXT entry besides id.
	txtVersion = "v=1"

	// recordTTL is short on purpose: the addresses change when the network does.
	recordTTL = 120
	// legacyTTL caps the TTL of replies to plain (non-mDNS) resolvers (RFC 6762 6.7).
	legacyTTL = 10

	cacheFlush = 0x8000 // top bit of the class: "this replaces what you have"
	quBit      = 0x8000 // in a question: "answer me by unicast"
	classANY   = 255
	maxPerKind = 4
)

// Records is what one relay announces on one network interface.
type Records struct {
	ID   string // the relay_id; also the service instance name
	Port uint16
	V4   []netip.Addr
	V6   []netip.Addr // global or unique-local only; never link-local
}

// Instance is the DNS-SD instance name.
func (r Records) Instance() string { return r.ID + "." + ServiceType }

// Host is the name the SRV record points to.
func (r Records) Host() string {
	sum := sha256.Sum256([]byte("studiorelay-host:" + r.ID))
	return "sr-" + hex.EncodeToString(sum[:])[:12] + ".local."
}

// sel says which records to put in a section.
type sel struct{ ptr, meta, srv, txt, a, aaaa bool }

func (s sel) any() bool { return s.ptr || s.meta || s.srv || s.txt || s.a || s.aaaa }

// Answer reads one query packet and builds the reply, or reports ok=false when
// there is nothing to say (not a query, not about this relay, or unreadable).
// Only PTR, SRV, TXT, A and AAAA questions for this relay's names are answered.
//
// unicast tells that a question asked for a unicast reply (the "QU" bit).
// When legacy is true the reply is for a resolver that is not a real mDNS
// responder (its source port is not 5353): it repeats the query ID and the
// questions and uses short TTLs.
func (r Records) Answer(query []byte, legacy bool) (reply []byte, unicast bool, ok bool) {
	var p dnsmessage.Parser
	h, err := p.Start(query)
	if err != nil || h.Response || h.OpCode != 0 {
		return nil, false, false
	}
	qs, err := p.AllQuestions()
	if err != nil || len(qs) == 0 || len(qs) > 16 {
		return nil, false, false
	}
	var ans, add sel
	var echoed []dnsmessage.Question
	for _, q := range qs {
		cls := uint16(q.Class) &^ quBit
		if cls != uint16(dnsmessage.ClassINET) && cls != classANY {
			continue
		}
		name := q.Name.String()
		matched := true
		switch {
		case strings.EqualFold(name, ServiceType) && q.Type == dnsmessage.TypePTR:
			ans.ptr = true
			add.srv, add.txt, add.a, add.aaaa = true, true, true, true
		case strings.EqualFold(name, metaQuery) && q.Type == dnsmessage.TypePTR:
			ans.meta = true
		case strings.EqualFold(name, r.Instance()) && q.Type == dnsmessage.TypeSRV:
			ans.srv = true
			add.a, add.aaaa = true, true
		case strings.EqualFold(name, r.Instance()) && q.Type == dnsmessage.TypeTXT:
			ans.txt = true
		case strings.EqualFold(name, r.Host()) && q.Type == dnsmessage.TypeA:
			ans.a = len(r.V4) > 0
			matched = ans.a
		case strings.EqualFold(name, r.Host()) && q.Type == dnsmessage.TypeAAAA:
			ans.aaaa = len(r.V6) > 0
			matched = ans.aaaa
		default:
			matched = false
		}
		if matched {
			echoed = append(echoed, q)
			if uint16(q.Class)&quBit != 0 {
				unicast = true
			}
		}
	}
	if !ans.any() {
		return nil, false, false
	}
	// Do not repeat in "additional" what is already an answer.
	add.srv = add.srv && !ans.srv
	add.txt = add.txt && !ans.txt
	add.a = add.a && !ans.a
	add.aaaa = add.aaaa && !ans.aaaa

	var id uint16
	var echo []dnsmessage.Question
	ttl := uint32(recordTTL)
	if legacy {
		id, echo, ttl = h.ID, echoed, legacyTTL
	}
	reply, err = r.build(ans, add, id, echo, ttl)
	if err != nil {
		return nil, false, false
	}
	return reply, unicast, true
}

// Announcement is an unsolicited reply that tells the network about this relay.
// With goodbye it carries TTL 0, which tells caches to forget it.
func (r Records) Announcement(goodbye bool) ([]byte, error) {
	ttl := uint32(recordTTL)
	if goodbye {
		ttl = 0
	}
	return r.build(sel{ptr: true, srv: true, txt: true, a: true, aaaa: true}, sel{}, 0, nil, ttl)
}

func (r Records) build(ans, add sel, id uint16, echo []dnsmessage.Question, ttl uint32) ([]byte, error) {
	instance, err := dnsmessage.NewName(r.Instance())
	if err != nil {
		return nil, err
	}
	service, err := dnsmessage.NewName(ServiceType)
	if err != nil {
		return nil, err
	}
	host, err := dnsmessage.NewName(r.Host())
	if err != nil {
		return nil, err
	}
	meta, err := dnsmessage.NewName(metaQuery)
	if err != nil {
		return nil, err
	}
	b := dnsmessage.NewBuilder(make([]byte, 0, 512), dnsmessage.Header{ID: id, Response: true, Authoritative: true})
	b.EnableCompression()
	if len(echo) > 0 {
		if err := b.StartQuestions(); err != nil {
			return nil, err
		}
		for _, q := range echo {
			q.Class &^= quBit
			if err := b.Question(q); err != nil {
				return nil, err
			}
		}
	}
	hdr := func(n dnsmessage.Name, t dnsmessage.Type, flush bool) dnsmessage.ResourceHeader {
		cls := dnsmessage.ClassINET
		if flush {
			cls |= cacheFlush
		}
		return dnsmessage.ResourceHeader{Name: n, Type: t, Class: cls, TTL: ttl}
	}
	section := func(s sel) error {
		if s.ptr {
			if err := b.PTRResource(hdr(service, dnsmessage.TypePTR, false), dnsmessage.PTRResource{PTR: instance}); err != nil {
				return err
			}
		}
		if s.meta {
			if err := b.PTRResource(hdr(meta, dnsmessage.TypePTR, false), dnsmessage.PTRResource{PTR: service}); err != nil {
				return err
			}
		}
		if s.srv {
			if err := b.SRVResource(hdr(instance, dnsmessage.TypeSRV, true), dnsmessage.SRVResource{Port: r.Port, Target: host}); err != nil {
				return err
			}
		}
		if s.txt {
			if err := b.TXTResource(hdr(instance, dnsmessage.TypeTXT, true), dnsmessage.TXTResource{TXT: []string{"id=" + r.ID, txtVersion}}); err != nil {
				return err
			}
		}
		if s.a {
			for i, a := range r.V4 {
				if i == maxPerKind {
					break
				}
				if err := b.AResource(hdr(host, dnsmessage.TypeA, true), dnsmessage.AResource{A: a.Unmap().As4()}); err != nil {
					return err
				}
			}
		}
		if s.aaaa {
			for i, a := range r.V6 {
				if i == maxPerKind {
					break
				}
				if err := b.AAAAResource(hdr(host, dnsmessage.TypeAAAA, true), dnsmessage.AAAAResource{AAAA: a.As16()}); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := b.StartAnswers(); err != nil {
		return nil, err
	}
	if err := section(ans); err != nil {
		return nil, err
	}
	if add.any() {
		if err := b.StartAdditionals(); err != nil {
			return nil, err
		}
		if err := section(add); err != nil {
			return nil, err
		}
	}
	return b.Finish()
}

// Query builds a one-question query (used by tests and by the probe tool).
func Query(name string, t dnsmessage.Type, unicast bool) ([]byte, error) {
	n, err := dnsmessage.NewName(name)
	if err != nil {
		return nil, err
	}
	cls := dnsmessage.ClassINET
	if unicast {
		cls |= quBit
	}
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{})
	if err := b.StartQuestions(); err != nil {
		return nil, err
	}
	if err := b.Question(dnsmessage.Question{Name: n, Type: t, Class: cls}); err != nil {
		return nil, err
	}
	return b.Finish()
}

// ErrNoAnswer is returned by Parse when a packet holds no usable records.
var ErrNoAnswer = errors.New("mdns: no records")

// Found is what a client learns about a relay from a reply.
type Found struct {
	ID   string
	Port uint16
	IPs  []netip.Addr
	TXT  []string
}

// Parse reads a reply the way a client would (used by tests and the probe tool):
// the PTR, SRV, TXT, A and AAAA records of the first relay instance in it.
func Parse(reply []byte) (Found, error) {
	var p dnsmessage.Parser
	h, err := p.Start(reply)
	if err != nil {
		return Found{}, err
	}
	if !h.Response {
		return Found{}, errors.New("mdns: not a response")
	}
	if err := p.SkipAllQuestions(); err != nil {
		return Found{}, err
	}
	var f Found
	var any bool
	read := func(next func() (dnsmessage.ResourceHeader, error), skip func() error) error {
		for {
			rh, err := next()
			if errors.Is(err, dnsmessage.ErrSectionDone) {
				return nil
			}
			if err != nil {
				return err
			}
			any = true
			switch rh.Type {
			case dnsmessage.TypePTR:
				r, err := p.PTRResource()
				if err != nil {
					return err
				}
				if f.ID == "" {
					if suffix := "." + ServiceType; strings.HasSuffix(strings.ToLower(r.PTR.String()), suffix) {
						f.ID = r.PTR.String()[:len(r.PTR.String())-len(suffix)]
					}
				}
			case dnsmessage.TypeSRV:
				r, err := p.SRVResource()
				if err != nil {
					return err
				}
				f.Port = r.Port
			case dnsmessage.TypeTXT:
				r, err := p.TXTResource()
				if err != nil {
					return err
				}
				f.TXT = r.TXT
				for _, t := range r.TXT {
					if v, ok := strings.CutPrefix(t, "id="); ok && f.ID == "" {
						f.ID = v
					}
				}
			case dnsmessage.TypeA:
				r, err := p.AResource()
				if err != nil {
					return err
				}
				f.IPs = append(f.IPs, netip.AddrFrom4(r.A))
			case dnsmessage.TypeAAAA:
				r, err := p.AAAAResource()
				if err != nil {
					return err
				}
				f.IPs = append(f.IPs, netip.AddrFrom16(r.AAAA))
			default:
				if err := skip(); err != nil {
					return err
				}
			}
		}
	}
	if err := read(p.AnswerHeader, p.SkipAnswer); err != nil {
		return Found{}, err
	}
	// Skip authorities, then read additionals.
	if err := p.SkipAllAuthorities(); err != nil {
		return Found{}, err
	}
	if err := read(p.AdditionalHeader, p.SkipAdditional); err != nil {
		return Found{}, err
	}
	if !any {
		return Found{}, ErrNoAnswer
	}
	return f, nil
}
