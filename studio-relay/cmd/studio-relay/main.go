// Command studio-relay lets a phone on the same Wi-Fi reach ACE Music running
// on this computer. It is not a service: it runs while its window is open.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"studiorelay/internal/config"
	"studiorelay/internal/proxy"
	"studiorelay/internal/qr"
	"studiorelay/internal/relay"
)

// version is set at build time: -ldflags "-X main.version=0.1.0".
var version = "dev"

const usage = `studio-relay - lets your phone reach ACE Music on this computer (same Wi-Fi)

Usage:
  studio-relay                     same as "studio-relay app"
  studio-relay app     [--listen ADDR] [--upstream URL] [--config DIR] [--no-mdns] [--no-browser] [--log-level info]
  studio-relay serve   [--listen :23800] [--upstream URL] [--pair] [--config DIR] [--no-mdns] [--log-level info]
  studio-relay devices [--config DIR]
  studio-relay revoke  <id> [--config DIR]
  studio-relay reset   [--yes] [--config DIR]
  studio-relay version

app      Start the relay and open a page on this computer (QR code, ACE Music state,
         stop button). If it is already running, just open that page.
serve    Start the relay. With --pair (or when no phone is paired yet) it opens a
         10-minute pairing window and shows a QR code.
devices  List paired phones.
revoke   Remove one phone (a running relay refuses its token from the next request).
reset    Make a new certificate and remove every phone.
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, os.Stdin))
}

func run(args []string, stdout, stderr io.Writer, stdin io.Reader) int {
	if len(args) == 0 {
		// Double-click / Store start: the app form.
		return cmdApp(nil, stdout, stderr)
	}
	switch args[0] {
	case "app":
		return cmdApp(args[1:], stdout, stderr)
	case "serve":
		return cmdServe(args[1:], stdout, stderr)
	case "devices":
		return cmdDevices(args[1:], stdout, stderr)
	case "revoke":
		return cmdRevoke(args[1:], stdout, stderr)
	case "reset":
		return cmdReset(args[1:], stdout, stderr, stdin)
	case "version", "--version", "-v":
		fmt.Fprintln(stdout, "studio-relay", version)
		return 0
	case "help", "--help", "-h":
		fmt.Fprint(stdout, usage)
		return 0
	}
	fmt.Fprintf(stderr, "unknown command %q\n\n%s", args[0], usage)
	return 2
}

func configDir(flagValue string) (string, error) {
	if flagValue != "" {
		return filepath.Clean(flagValue), nil
	}
	return config.DefaultDir()
}

func parseLevel(s string) (slog.Level, error) {
	var l slog.Level
	if err := l.UnmarshalText([]byte(strings.ToUpper(s))); err != nil {
		return 0, fmt.Errorf("--log-level must be debug, info, warn or error")
	}
	return l, nil
}

func cmdServe(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	listen := fs.String("listen", "", "address to listen on (default: first free port 23800-23809)")
	upstream := fs.String("upstream", "", "ACE Music address, e.g. http://127.0.0.1:23765 (default: find it)")
	pair := fs.Bool("pair", false, "open the pairing window and show the QR code")
	cfgFlag := fs.String("config", "", "settings folder")
	logLevel := fs.String("log-level", "info", "debug, info, warn or error")
	noMDNS := fs.Bool("no-mdns", false, "do not advertise this relay on the local network")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "serve takes no arguments")
		return 2
	}
	level, err := parseLevel(*logLevel)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	dir, err := configDir(*cfgFlag)
	if err != nil {
		fmt.Fprintln(stderr, "cannot find the settings folder:", err)
		return 1
	}
	utf8ok := enableUTF8Console()
	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: level}))

	pngPath := filepath.Join(dir, "pair-qr.png")
	_ = os.Remove(pngPath) // left over from a relay that was killed; its code is dead anyway
	var rl *relay.Relay
	rl, err = relay.Start(relay.Options{
		Dir: dir, Listen: *listen, Upstream: *upstream, Version: version, Logger: logger,
		OnPaired: func(d config.Device) {
			_ = os.Remove(pngPath)
			fmt.Fprintf(stdout, "\nPaired: %s (id %s). The pairing window is closed.\n", d.Name, d.ID)
		},
	})
	if err != nil {
		fmt.Fprintln(stderr, "cannot start:", err)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	printBanner(stdout, rl, *upstream)
	mdnsState, stopMDNS, merr := startMDNS(rl, *listen, *noMDNS, logger)
	defer stopMDNS()
	switch {
	case merr != nil:
		fmt.Fprintln(stdout, "Automatic discovery (mDNS): not started:", merr)
	case mdnsState == mdnsOn:
		fmt.Fprintln(stdout, "Automatic discovery (mDNS): on. App versions that support it can find this computer again if its address changes.")
	}

	if *pair || rl.Store.Count() == 0 {
		if refuseWithoutAddress(stderr, rl) {
			_ = rl.Shutdown(context.Background())
			return 1
		}
		if err := showPairing(stdout, rl, pngPath, utf8ok); err != nil {
			fmt.Fprintln(stderr, "cannot open pairing:", err)
			return 1
		}
		go watchPairing(ctx, stdout, rl, pngPath, *listen, addrCheckEvery)
	} else {
		fmt.Fprintln(stdout, "Paired phones:", rl.Store.Count(), "(run with --pair to add another)")
	}
	fmt.Fprintln(stdout, "\nRunning. Press Ctrl+C to stop.")

	errc := make(chan error, 1)
	go func() { errc <- rl.Serve() }()
	select {
	case err := <-errc:
		fmt.Fprintln(stderr, "server stopped:", err)
		_ = os.Remove(pngPath)
		return 1
	case <-ctx.Done():
	}
	fmt.Fprintln(stdout, "\nStopping...")
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = rl.Shutdown(sctx)
	_ = os.Remove(pngPath)
	return 0
}

// noAddressMessage is shown when this computer has no local-network address
// (airplane mode, Wi-Fi off, cable out).
const noAddressMessage = `No local network address was found on this computer (Wi-Fi off, airplane mode, or no cable?).
The phone has nothing to connect to, so no QR code is shown.
Connect to the same Wi-Fi or LAN as the phone, then run studio-relay again.`

// refuseWithoutAddress explains and returns true when there is no address to put
// in a QR code: it would be useless (the phone could not find the PC).
func refuseWithoutAddress(w io.Writer, rl *relay.Relay) bool {
	if len(rl.IPs) > 0 {
		return false
	}
	fmt.Fprintln(w, noAddressMessage)
	return true
}

// addrChangedMessage is one line, printed when the computer's address changes
// while the pairing window is open: the QR code on screen holds the old one.
const addrChangedMessage = "\nThis computer's network address changed after the QR code was made. Stop (Ctrl+C) and run studio-relay serve --pair again to get a new QR code."

// addrCheckEvery is how often the pairing window looks at the addresses.
const addrCheckEvery = 5 * time.Second

// sameIPs reports whether two address lists hold the same addresses (order does not matter).
func sameIPs(a, b []net.IP) bool {
	if len(a) != len(b) {
		return false
	}
	seen := map[string]int{}
	for _, ip := range a {
		seen[ip.String()]++
	}
	for _, ip := range b {
		seen[ip.String()]--
	}
	for _, n := range seen {
		if n != 0 {
			return false
		}
	}
	return true
}

func printBanner(w io.Writer, rl *relay.Relay, upstreamFlag string) {
	fmt.Fprintf(w, "studio-relay %s\n", version)
	port := rl.Port
	if len(rl.IPs) == 0 {
		fmt.Fprintf(w, "Listening on port %d (no local network address found: the phone cannot find this computer)\n", port)
	}
	for _, ip := range rl.IPs {
		fmt.Fprintf(w, "Listening on https://%s\n", hostPort(ip.String(), port))
	}
	fmt.Fprintf(w, "Certificate pin: %s\n", rl.Pin)
	switch {
	case rl.CertCreated:
		fmt.Fprintln(w, "(a new certificate was made)")
	case rl.CertReissued:
		fmt.Fprintln(w, "(the certificate was signed again for the new address; the pin is unchanged)")
	}
	if upstreamFlag != "" {
		fmt.Fprintln(w, "ACE Music:", upstreamFlag, "(fixed)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	printUpstream(w, rl.Upstream.Status(ctx))
}

// printUpstream says where ACE Music is and, if it is up, whether it can make
// songs: a failed or not-yet-started model needs the user at the PC.
func printUpstream(w io.Writer, st proxy.Status) {
	if !st.Reachable {
		fmt.Fprintln(w, "ACE Music: not found yet. Start ACE Music; the relay looks for it on every request.")
		return
	}
	fmt.Fprintf(w, "ACE Music: found at %s (version %s)\n", st.URL, st.Version)
	switch st.Readiness {
	case "ready":
		fmt.Fprintln(w, "ACE Music is ready.")
	case "warming":
		fmt.Fprintln(w, "ACE Music is still loading its models (a few minutes). The phone waits.")
	case "failed":
		fmt.Fprintln(w, "WARNING: ACE Music failed to load its models and cannot make songs. Restart ACE Music on this computer.")
	case "cold":
		fmt.Fprintln(w, "ACE Music is running but has not loaded its models. Start the model loading in ACE Music on this computer.")
	}
}

func hostPort(host string, port int) string {
	if strings.Contains(host, ":") {
		return fmt.Sprintf("[%s]:%d", host, port)
	}
	return fmt.Sprintf("%s:%d", host, port)
}

func showPairing(w io.Writer, rl *relay.Relay, pngPath string, utf8ok bool) error {
	uri, expires, err := rl.OpenPairing()
	if err != nil {
		return err
	}
	text := uri.String()
	m, err := qr.Matrix(text)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "\nPairing is open until %s (10 minutes, one phone, one time).\n", expires.Format("15:04:05"))
	fmt.Fprintln(w, "In the app, choose \"Connect\" and scan this QR code:")
	if utf8ok {
		fmt.Fprintln(w)
		fmt.Fprint(w, qr.Text(m))
	} else {
		fmt.Fprintln(w, "(this console cannot show the QR code; use the picture or the text below)")
	}
	if data, err := qr.PNG(m, 8); err == nil {
		if err := config.WriteFileAtomic(pngPath, data, 0o600); err == nil {
			fmt.Fprintln(w, "\nQR picture:", pngPath)
		}
	}
	fmt.Fprintln(w, "Pairing text (paste it into the app if you cannot scan):")
	fmt.Fprintln(w, text)
	return nil
}

// watchPairing removes the QR picture and says so when the window closes
// without a phone (time ran out or five wrong codes).
//
// While the window is open it also looks at this computer's addresses every
// addrEvery; if they are no longer the ones in the QR code (the router gave out
// a new address, Wi-Fi and cable were switched), it says so once.
func watchPairing(ctx context.Context, w io.Writer, rl *relay.Relay, pngPath, listen string, addrEvery time.Duration) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	last := time.Now()
	warned := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if !rl.Pairing.IsOpen() {
				if err := os.Remove(pngPath); err == nil {
					fmt.Fprintln(w, "\nThe pairing window is closed. Run with --pair to open it again.")
				}
				return
			}
			if !warned && time.Since(last) >= addrEvery {
				last = time.Now()
				if !sameIPs(relay.IPsForListen(listen), rl.IPs) {
					warned = true
					fmt.Fprintln(w, addrChangedMessage)
				}
			}
		}
	}
}

func cmdDevices(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("devices", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgFlag := fs.String("config", "", "settings folder")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	store, ok := openStore(*cfgFlag, stderr)
	if !ok {
		return 1
	}
	devs := store.List()
	if len(devs) == 0 {
		fmt.Fprintln(stdout, "No phones are paired.")
		return 0
	}
	tw := tabwriter.NewWriter(stdout, 0, 8, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tPAIRED\tLAST SEEN")
	for _, d := range devs {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", d.ID, d.Name, d.Created.Local().Format("2006-01-02 15:04"), d.LastSeen.Local().Format("2006-01-02 15:04"))
	}
	_ = tw.Flush()
	return 0
}

func cmdRevoke(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("revoke", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgFlag := fs.String("config", "", "settings folder")
	// allow "revoke <id> --config DIR" as well as "revoke --config DIR <id>"
	var id string
	rest := args
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		id, rest = rest[0], rest[1:]
	}
	if err := fs.Parse(rest); err != nil {
		return 2
	}
	if id == "" && fs.NArg() == 1 {
		id = fs.Arg(0)
	} else if fs.NArg() != 0 {
		id = ""
	}
	if id == "" {
		fmt.Fprintln(stderr, "usage: studio-relay revoke <id>   (see: studio-relay devices)")
		return 2
	}
	store, ok := openStore(*cfgFlag, stderr)
	if !ok {
		return 1
	}
	removed, err := store.Remove(id)
	if err != nil {
		fmt.Fprintln(stderr, "cannot save:", err)
		return 1
	}
	if !removed {
		fmt.Fprintf(stderr, "no phone with id %q\n", id)
		return 1
	}
	fmt.Fprintf(stdout, "Removed %s. A running relay refuses its token from the next request on.\n", id)
	return 0
}

func cmdReset(args []string, stdout, stderr io.Writer, stdin io.Reader) int {
	fs := flag.NewFlagSet("reset", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgFlag := fs.String("config", "", "settings folder")
	yes := fs.Bool("yes", false, "do not ask")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	dir, err := configDir(*cfgFlag)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if !*yes {
		fmt.Fprintf(stdout, "This makes a new certificate and removes every paired phone (folder: %s).\nPhones must pair again. Continue? [y/N] ", dir)
		line, _ := bufio.NewReader(stdin).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
			fmt.Fprintln(stdout, "Cancelled.")
			return 1
		}
	}
	if err := config.Reset(dir); err != nil {
		fmt.Fprintln(stderr, "cannot reset:", err)
		return 1
	}
	fmt.Fprintln(stdout, "Done. A new certificate is made the next time you run: studio-relay serve")
	return 0
}

func openStore(cfgFlag string, stderr io.Writer) (*config.Store, bool) {
	dir, err := configDir(cfgFlag)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return nil, false
	}
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		// Do not create folders just to list nothing.
		fmt.Fprintln(stderr, "no settings folder yet:", dir)
		return nil, false
	}
	store, err := config.Open(dir, nil)
	if err != nil {
		fmt.Fprintln(stderr, "cannot read settings:", err)
		return nil, false
	}
	return store, true
}
