package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"studiorelay/internal/appui"
	"studiorelay/internal/config"
	"studiorelay/internal/relay"
)

// cmdApp is the "app form": start the relay, open a page only this computer can
// see (QR code, ACE Music state, a stop button), and run until it is stopped.
// Started with no arguments (double-click, Store version) this is what runs.
//
// If another app form is already running for the same settings folder, this one
// opens that page and ends.
func cmdApp(args []string, stdout, stderr io.Writer) int {
	return runAppNotify(args, stdout, stderr, openBrowser, windowNotices)
}

// startLockWait is how long a second start waits for the first one to finish
// starting (it then finds the first one's page and opens it).
const startLockWait = 20 * time.Second

func runApp(args []string, stdout, stderr io.Writer, open func(string) error) int {
	return runAppNotify(args, stdout, stderr, open, notices{})
}

// runAppNotify is runApp plus a word to the user when something goes wrong:
// without a console window (the Windows build for double-clicking) the text on
// standard error is not seen by anyone, so notify gets it, with the settings
// folder (empty if it is not known yet). The page address (it carries the page
// key) is never written to standard error, so it can not reach a box.
func runAppNotify(args []string, stdout, stderr io.Writer, open func(string) error, notify notices) (code int) {
	var dir string
	running := false // the relay and the page were up
	if notify.failed != nil {
		var seen tailBuffer
		stderr = teeWriter{&seen, stderr}
		defer func() {
			if code != 0 {
				notify.failed(dir, seen.String(), running)
			}
		}()
	}
	// the box blocks until it is closed: never hold the relay up for it
	browserFailed := func() {
		if notify.browserFailed != nil {
			go notify.browserFailed(dir)
		}
	}
	fs := flag.NewFlagSet("app", flag.ContinueOnError)
	fs.SetOutput(stderr)
	listen := fs.String("listen", "", "address the phone connects to (default: first free port 23800-23809)")
	upstream := fs.String("upstream", "", "ACE Music address, e.g. http://127.0.0.1:23765 (default: find it)")
	cfgFlag := fs.String("config", "", "settings folder")
	logLevel := fs.String("log-level", "info", "debug, info, warn or error")
	noMDNS := fs.Bool("no-mdns", false, "do not advertise this relay on the local network")
	noBrowser := fs.Bool("no-browser", false, "do not open the browser (the address is printed)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "app takes no arguments")
		return 2
	}
	level, err := parseLevel(*logLevel)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	dir, err = configDir(*cfgFlag)
	if err != nil {
		fmt.Fprintln(stderr, "cannot find the settings folder:", err)
		return 1
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		fmt.Fprintln(stderr, "cannot make the settings folder:", err)
		return 1
	}

	// Two starts at the same moment (a double double-click) must not both pass
	// the check below: hold an OS lock from the check until app.json is written.
	unlockStart, err := config.LockApp(dir, startLockWait)
	if err != nil {
		fmt.Fprintln(stderr, "cannot start:", err)
		return 1
	}
	defer unlockStart() // safe to call twice

	// Only one at a time: if a page is already up, show it and leave.
	if in, err := appui.ReadInstance(dir); err == nil && appui.Alive(in, 1500*time.Millisecond) {
		u := appui.URL(in.Port, in.Key)
		fmt.Fprintln(stdout, "studio-relay is already running:", u)
		if !*noBrowser {
			if err := open(u); err != nil {
				fmt.Fprintln(stderr, "cannot open the browser; the address is shown above")
				// this start ends right after, so the box is shown here (not in the background), without holding the start lock
				unlockStart()
				if notify.browserFailed != nil {
					notify.browserFailed(dir)
				}
			}
		}
		return 0
	}

	lf, err := openLogFile(dir, maxLogBytes)
	if err != nil {
		fmt.Fprintln(stderr, "cannot open the log file:", err)
		return 1
	}
	defer lf.Close()
	logger := slog.New(slog.NewTextHandler(lf, &slog.HandlerOptions{Level: level}))
	logger.Info("studio-relay app starting", "version", version)

	rl, err := relay.Start(relay.Options{Dir: dir, Listen: *listen, Upstream: *upstream, Version: version, Logger: logger})
	if err != nil {
		logger.Error("cannot start", "err", err)
		fmt.Fprintln(stderr, "cannot start:", err)
		return 1
	}

	ctx, cancelAll := context.WithCancel(context.Background())
	defer cancelAll()
	sigCtx, stopSig := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stopSig()

	mdnsState, stopMDNS, merr := startMDNS(rl, *listen, *noMDNS, logger)
	defer stopMDNS()
	if merr != nil {
		fmt.Fprintln(stderr, "automatic discovery is off:", merr)
	}

	back := &appBackend{rl: rl, listen: *listen, mdns: mdnsState, logger: logger, stop: cancelAll}
	if rl.Store.Count() == 0 && len(rl.CurrentIPs()) > 0 {
		if err := back.RenewPairing(); err != nil {
			logger.Warn("cannot open the pairing window", "err", err)
		}
	}

	key, err := appui.NewKey()
	if err != nil {
		fmt.Fprintln(stderr, "cannot make a key:", err)
		_ = rl.Shutdown(context.Background())
		return 1
	}
	uiLn, uiPort, err := appui.Listen()
	if err != nil {
		logger.Error("cannot open the page", "err", err)
		fmt.Fprintln(stderr, "cannot open the page:", err)
		_ = rl.Shutdown(context.Background())
		return 1
	}
	handler, err := appui.New(appui.Deps{Key: key, Port: uiPort, Version: version, Backend: back})
	if err != nil {
		fmt.Fprintln(stderr, err)
		_ = rl.Shutdown(context.Background())
		return 1
	}
	uiSrv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelDebug),
	}
	mine := appui.Instance{Port: uiPort, Key: key}
	if err := appui.WriteInstance(dir, mine); err != nil {
		logger.Warn("cannot write app.json (a second start will not find this one)", "err", err)
	}
	defer appui.RemoveInstance(dir, mine)
	unlockStart()

	running = true
	errc := make(chan error, 2)
	go func() { errc <- rl.Serve() }()
	go func() {
		if err := uiSrv.Serve(uiLn); err != nil && err != http.ErrServerClosed {
			errc <- err
		}
	}()

	pageURL := appui.URL(uiPort, key)
	fmt.Fprintln(stdout, "studio-relay is running:", pageURL)
	logger.Info("page ready", "port", uiPort, "relay_port", rl.Port, "mdns", mdnsState)
	if !*noBrowser {
		if err := open(pageURL); err != nil {
			logger.Warn("cannot open the browser", "err", err)
			// the address is on standard output above; it is not repeated here (it carries the page key)
			fmt.Fprintln(stderr, "cannot open the browser; open the address shown above yourself")
			browserFailed()
		}
	}

	select {
	case err := <-errc:
		logger.Error("server stopped", "err", err)
		fmt.Fprintln(stderr, "server stopped:", err)
		code = 1
	case <-sigCtx.Done():
	}
	logger.Info("stopping")
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = uiSrv.Shutdown(sctx)
	_ = rl.Shutdown(sctx)
	_ = os.Remove(filepath.Join(dir, "pair-qr.png"))
	return code
}
