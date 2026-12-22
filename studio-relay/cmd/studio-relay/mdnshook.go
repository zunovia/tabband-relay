package main

import (
	"log/slog"
	"net"
	"net/netip"

	"studiorelay/internal/mdns"
	"studiorelay/internal/relay"
)

// mDNS states shown to the user.
const (
	mdnsOn    = "on"
	mdnsOff   = "off"
	mdnsError = "error"
)

// startMDNS advertises the relay on the local network (so the phone can find
// this computer again after its address changes). It returns the state and a
// function that stops it. Failing to start is not fatal: the QR code works
// without it.
//
// It is skipped when the relay listens on a loopback address only (tests and
// development), because there is nothing for a phone to find then.
func startMDNS(rl *relay.Relay, listen string, disabled bool, logger *slog.Logger) (state string, stop func(), err error) {
	stop = func() {}
	if disabled || listensOnLoopbackOnly(listen) {
		return mdnsOff, stop, nil
	}
	resp, err := mdns.Start(mdns.Options{
		ID:     mdns.RelayID(rl.Pin),
		Port:   rl.Port,
		Addrs:  func() []net.IP { return relay.IPsForListen(listen) },
		Logger: logger,
	})
	if err != nil {
		logger.Warn("mDNS advertisement did not start", "err", err)
		return mdnsError, stop, err
	}
	return mdnsOn, resp.Close, nil
}

func listensOnLoopbackOnly(listen string) bool {
	host, _, err := net.SplitHostPort(listen)
	if err != nil || host == "" {
		return false
	}
	a, err := netip.ParseAddr(host)
	return err == nil && a.IsLoopback()
}
