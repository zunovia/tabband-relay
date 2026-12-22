package main

import (
	"io"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

// maxReasonBytes keeps the box short; the full text is in relay.log.
const maxReasonBytes = 600

// tailBuffer keeps the first maxReasonBytes of what is written to it.
type tailBuffer struct {
	mu sync.Mutex
	b  []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if room := maxReasonBytes - len(t.b); room > 0 {
		if len(p) < room {
			room = len(p)
		}
		t.b = append(t.b, p[:room]...)
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.ToValidUTF8(string(t.b), "")
}

// notices is what the user is told when there is no console window to read
// standard error (the double-click build). Either may be nil.
type notices struct {
	// failed: the app ended with an error. running is true if it had started
	// (the page was up) and then stopped, false if it never started.
	failed func(dir, reason string, running bool)
	// browserFailed: the app is running but the page could not be opened.
	browserFailed func(dir string)
}

var (
	// pageAddressRe finds a page address and the page key in a text. The key is
	// the secret of the page that only this computer can see: it must not appear in
	// any box, and the address (which carries it) is never put in one.
	pageAddressRe = regexp.MustCompile(`(?i)https?://\S*`)
	pageKeyRe     = regexp.MustCompile(`(?i)\bk=[0-9a-z_-]*`)
)

// scrubReason removes page addresses and keys from a text that goes into a box.
func scrubReason(s string) string {
	s = pageAddressRe.ReplaceAllString(s, "<address>")
	return pageKeyRe.ReplaceAllString(s, "k=<hidden>")
}

// failureText is the one box for an app that could not start (or, with running,
// that stopped by itself): English and Japanese together, short, with the reason
// (as printed, without any page address or key) and where the log is.
func failureText(dir, reason string, running bool) string {
	reason = scrubReason(strings.TrimSpace(strings.ReplaceAll(reason, "\x00", "")))
	var sb strings.Builder
	if running {
		sb.WriteString("TABband relay stopped.\nTABband の中継が止まりました。\n")
	} else {
		sb.WriteString("TABband relay could not start.\nTABband の中継を起動できませんでした。\n")
	}
	if reason != "" {
		sb.WriteString("\n" + reason + "\n")
	}
	if dir != "" {
		sb.WriteString("\nLog / ログ:\n" + filepath.Join(dir, LogFileName))
	}
	return sb.String()
}

// browserFailureText is the box for "running, but the page did not open". It
// never carries the page address: starting the icon again opens the same page.
func browserFailureText(dir string) string {
	var sb strings.Builder
	sb.WriteString("TABband relay is running, but the browser could not be opened.\nPlease start it again from the icon.\n")
	sb.WriteString("TABband の中継は動いていますが、ブラウザを開けませんでした。\nもう一度アイコンから起動してください。\n")
	if dir != "" {
		sb.WriteString("\nLog / ログ:\n" + filepath.Join(dir, LogFileName))
	}
	return sb.String()
}

// teeWriter writes to the capture first and always reports success: with no
// console (the double-click build) standard error is not valid, and a failing
// writer must not stop the text from reaching the box.
type teeWriter struct {
	capture *tailBuffer
	out     io.Writer
}

func (w teeWriter) Write(p []byte) (int, error) {
	_, _ = w.capture.Write(p)
	if w.out != nil {
		_, _ = w.out.Write(p)
	}
	return len(p), nil
}
