// Command mdnsprobe is a development tool: it asks the local network for
// _studiorelay._tcp the way a phone would, from a separate process, and prints
// what comes back. It is not part of what is handed out.
//
//	mdnsprobe -mode legacy    one-shot query from a random port (answer comes by unicast)
//	mdnsprobe -mode multicast join 224.0.0.251:5353 like a real mDNS client and listen for answers
package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"os"
	"time"

	"golang.org/x/net/dns/dnsmessage"
	"golang.org/x/net/ipv4"

	"studiorelay/internal/mdns"
)

func main() {
	mode := flag.String("mode", "multicast", "legacy or multicast")
	iface := flag.String("iface-ip", "", "IPv4 address of the interface to use (multicast mode)")
	wait := flag.Duration("wait", 4*time.Second, "how long to listen")
	flag.Parse()
	var err error
	switch *mode {
	case "legacy":
		err = legacy(*iface, *wait)
	case "multicast":
		err = multicast(*iface, *wait)
	default:
		err = fmt.Errorf("unknown mode %q", *mode)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "mdnsprobe:", err)
		os.Exit(1)
	}
}

func show(from net.Addr, pkt []byte) bool {
	f, err := mdns.Parse(pkt)
	if err != nil {
		return false
	}
	fmt.Printf("answer from %s: id=%s port=%d ips=%v txt=%v\n", from, f.ID, f.Port, f.IPs, f.TXT)
	return f.ID != ""
}

func legacy(ifaceIP string, wait time.Duration) error {
	q, err := mdns.Query(mdns.ServiceType, dnsmessage.TypePTR, false)
	if err != nil {
		return err
	}
	laddr := &net.UDPAddr{}
	if ifaceIP != "" {
		laddr.IP = net.ParseIP(ifaceIP)
	}
	conn, err := net.ListenUDP("udp4", laddr)
	if err != nil {
		return err
	}
	defer conn.Close()
	fmt.Println("asking from", conn.LocalAddr())
	if _, err := conn.WriteToUDP(q, &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}); err != nil {
		return err
	}
	_ = conn.SetReadDeadline(time.Now().Add(wait))
	buf := make([]byte, 9000)
	for {
		n, from, err := conn.ReadFromUDP(buf)
		if err != nil {
			return fmt.Errorf("no answer: %w", err)
		}
		if show(from, buf[:n]) {
			return nil
		}
	}
}

func multicast(ifaceIP string, wait time.Duration) error {
	lc := net.ListenConfig{Control: mdns.ReuseControl}
	raw, err := lc.ListenPacket(context.Background(), "udp4", "0.0.0.0:5353")
	if err != nil {
		return err
	}
	defer raw.Close()
	pc := ipv4.NewPacketConn(raw)
	ifs, _ := net.Interfaces()
	var use *net.Interface
	for i := range ifs {
		addrs, _ := ifs[i].Addrs()
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && ifaceIP != "" && ipn.IP.Equal(net.ParseIP(ifaceIP)) {
				use = &ifs[i]
			}
		}
	}
	if use == nil {
		return fmt.Errorf("give -iface-ip with this computer's LAN address")
	}
	if err := pc.JoinGroup(use, &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251)}); err != nil {
		return err
	}
	_ = pc.SetMulticastInterface(use)
	_ = pc.SetMulticastLoopback(true)
	q, err := mdns.Query(mdns.ServiceType, dnsmessage.TypePTR, false)
	if err != nil {
		return err
	}
	if _, err := pc.WriteTo(q, nil, &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}); err != nil {
		return err
	}
	fmt.Println("asked on", use.Name, "- listening")
	_ = raw.SetReadDeadline(time.Now().Add(wait))
	buf := make([]byte, 9000)
	for {
		n, _, from, err := pc.ReadFrom(buf)
		if err != nil {
			return fmt.Errorf("no answer: %w", err)
		}
		if show(from, buf[:n]) {
			return nil
		}
	}
}
