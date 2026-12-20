// Command mockace is a stand-in for ACE Music's HTTP service, for developing
// the relay and the app without models. See package internal/mockace.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"studiorelay/internal/mockace"
)

var version = "dev"

func main() {
	port := flag.Int("port", 23765, "first port to try (the next free one up to +19 is taken)")
	speed := flag.Float64("speed", 10, "how many times faster than real time songs are \"generated\"")
	exact := flag.Bool("exact", false, "fail instead of taking another port when --port is busy")
	audiocpp := flag.String("audiocpp", "", "answer as the audio.cpp engine named NAME (no scores; /api/info gains audiocpp, audio_kind, audiocpp_fields)")
	audioKind := flag.String("audio-kind", "", "audio_kind reported by /api/info (default music when --audiocpp is set)")
	readiness := flag.String("readiness", "ready", "readiness reported by /api/info: ready, warming, failed or cold (creating a song answers like the real service)")
	sheetsage2 := flag.String("sheetsage2", "missing", "SheetSage2 for POST …/score of uploaded songs: missing (409 install), ready (transcribes after a short wait) or fail (400 no score)")
	showVersion := flag.Bool("version", false, "print the version")
	flag.Parse()
	if *showVersion {
		fmt.Println("mockace", version)
		return
	}
	switch *sheetsage2 {
	case mockace.SheetSage2Missing, mockace.SheetSage2Ready, mockace.SheetSage2Fail:
	default:
		fmt.Fprintln(os.Stderr, "--sheetsage2 must be missing, ready or fail")
		os.Exit(2)
	}
	if *speed <= 0 {
		fmt.Fprintln(os.Stderr, "--speed must be positive")
		os.Exit(2)
	}

	var ln net.Listener
	var err error
	last := *port + 19
	if *exact {
		last = *port
	}
	for p := *port; p <= last && p <= 65535; p++ {
		ln, err = net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(p)))
		if err == nil {
			break
		}
	}
	if err != nil || ln == nil {
		fmt.Fprintln(os.Stderr, "cannot listen:", err)
		os.Exit(1)
	}

	srv := &http.Server{
		Handler:           mockace.New(mockace.Options{Speed: *speed, Readiness: *readiness, AudioCPP: *audiocpp, AudioKind: *audioKind, SheetSage2: *sheetsage2}).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	fmt.Printf("mockace %s listening on http://%s (speed x%g). Ctrl+C to stop.\n", version, ln.Addr(), *speed)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case <-ctx.Done():
		sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}
}
