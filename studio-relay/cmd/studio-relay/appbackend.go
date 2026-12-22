package main

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"studiorelay/internal/appui"
	"studiorelay/internal/relay"
)

// upstreamCacheFor is how long the state of ACE Music is reused: the page asks
// every few seconds, and each look is a few requests to ACE Music.
const upstreamCacheFor = 2 * time.Second

// appBackend connects the page to the running relay.
type appBackend struct {
	rl     *relay.Relay
	listen string
	mdns   string
	logger *slog.Logger
	stop   func()

	mu        sync.Mutex
	code      string
	serial    int64
	addrMoved bool // this computer's address changed after the code was shown
	upCached  time.Time
	up        appui.ACEInfo
}

var errNoAddress = errors.New("this computer has no local network address")

func (b *appBackend) refreshIPs() (changed bool) {
	cur := relay.IPsForListen(b.listen)
	if sameIPs(cur, b.rl.CurrentIPs()) {
		return false
	}
	b.rl.SetIPs(cur)
	return true
}

// RenewPairing opens a new 10-minute window.
func (b *appBackend) RenewPairing() error {
	b.refreshIPs()
	if len(b.rl.CurrentIPs()) == 0 {
		return errNoAddress
	}
	code, _, err := b.rl.Pairing.Open()
	if err != nil {
		return err
	}
	b.mu.Lock()
	b.code = code
	b.addrMoved = false // the new code is made from the address as it is now
	b.serial++
	b.mu.Unlock()
	b.logger.Info("pairing window opened from the page")
	return nil
}

// PairingURI is the text for the QR code while a window is open.
func (b *appBackend) PairingURI() (string, bool) {
	if !b.rl.Pairing.IsOpen() {
		return "", false
	}
	b.mu.Lock()
	code := b.code
	b.mu.Unlock()
	if code == "" || len(b.rl.CurrentIPs()) == 0 {
		return "", false
	}
	return b.rl.URIFor(code).String(), true
}

func (b *appBackend) Snapshot(ctx context.Context) appui.Snapshot {
	// A change of address closes nothing: the QR code is built from the new
	// address from now on, and the page asks the user to show it again.
	changed := b.refreshIPs()
	s := appui.Snapshot{
		PCName: b.rl.Name,
		Paired: b.rl.Store.Count(),
		MDNS:   b.mdns,
	}
	s.NoAddress = len(b.rl.CurrentIPs()) == 0
	if uri, ok := b.PairingURI(); ok {
		exp, _ := b.rl.Pairing.Expires()
		b.mu.Lock()
		serial := b.serial
		if changed {
			b.serial++ // the picture must be drawn again with the new address
			serial = b.serial
			b.addrMoved = true
		}
		s.AddrChanged = b.addrMoved
		b.mu.Unlock()
		left := int(time.Until(exp).Seconds())
		if left < 0 {
			left = 0
		}
		s.Pairing = appui.PairingInfo{Open: true, URI: uri, ExpiresIn: left, Serial: serial}
	}
	s.ACE = b.aceInfo(ctx)
	return s
}

func (b *appBackend) aceInfo(ctx context.Context) appui.ACEInfo {
	b.mu.Lock()
	if time.Since(b.upCached) < upstreamCacheFor {
		v := b.up
		b.mu.Unlock()
		return v
	}
	b.mu.Unlock()
	st := b.rl.Upstream.Status(ctx)
	v := appui.ACEInfo{Reachable: st.Reachable, Readiness: st.Readiness}
	b.mu.Lock()
	b.up, b.upCached = v, time.Now()
	b.mu.Unlock()
	return v
}

// Devices lists the registered phones for the page: id, name and two local dates.
// The token hash stays in the store; DeviceInfo has no field for it. An error
// means devices.json could not be read (the list is empty then).
func (b *appBackend) Devices() ([]appui.DeviceInfo, error) {
	devs, err := b.rl.Store.Read()
	out := make([]appui.DeviceInfo, 0, len(devs))
	for _, d := range devs {
		out = append(out, appui.DeviceInfo{ID: d.ID, Name: d.Name, Created: localDate(d.Created), LastSeen: localDate(d.LastSeen)})
	}
	return out, err
}

func localDate(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Local().Format("2006-01-02")
}

// RevokeDevice is `studio-relay revoke <id>` done from the page: the same Store.Remove
// (one locked write of devices.json), after which Find refuses the token at once.
func (b *appBackend) RevokeDevice(id string) (bool, error) {
	removed, err := b.rl.Store.Remove(id)
	if err != nil {
		b.logger.Warn("revoking a phone from the page failed", "err", err)
		return false, err
	}
	if removed {
		b.logger.Info("phone revoked from the page", "id", id)
	}
	return removed, nil
}

func (b *appBackend) Stop() {
	b.logger.Info("stop requested from the page")
	b.stop()
}
