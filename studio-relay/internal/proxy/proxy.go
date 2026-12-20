// Package proxy relays the allowed part of the ACE Music HTTP API.
//
// The relay is the only thing that listens on the LAN. It forwards a request
// to ACE Music on this computer with Host=127.0.0.1:<port> (what the service's
// guard accepts) and without Origin, Authorization, Cookie or forwarding
// headers. Answers are streamed, never collected.
package proxy

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strconv"
	"sync/atomic"
	"time"

	"studiorelay/internal/apierr"
)

// Limits (the same numbers as ACE Music's own).
const (
	MaxJSONBody   = 64 << 10  // 64 KiB
	MaxUploadBody = 300 << 20 // 300 MB
)

// forwardHeaders is the list of request headers that reach the upstream.
// Anything else (Origin, Authorization, Cookie, Forwarded, X-Forwarded-*,
// Referer, Proxy-*, …) is dropped.
var forwardHeaders = []string{
	"Accept", "Accept-Language", "Content-Type", "Range", "If-Range",
	"If-None-Match", "If-Modified-Since", "User-Agent", "X-Filename", "X-Workspace",
}

type baseKey struct{}

// stallKey holds the *atomic.Bool an upload body sets when it stalled.
type stallKey struct{}

// Options tunes timeouts (tests use small values).
type Options struct {
	// HeaderTimeout is how long the upstream may take to start answering (30 s).
	HeaderTimeout time.Duration
	// ScoreTimeout is the same for POST …/score, which transcribes audio, for
	// POST /api/library/upload, which decodes the file (FFmpeg for M4A and the
	// like) before it answers, and for GET …/wav, …/mp3 and …/flac, which ACE
	// Music writes out in full before it answers (15 min). The clock starts once the request
	// body has been sent, so a slow upload over Wi-Fi is not cut by it.
	ScoreTimeout time.Duration
	// JSONLimit and UploadLimit override MaxJSONBody and MaxUploadBody (tests use
	// small values so that nobody has to send 300 MB). Zero means the default.
	JSONLimit   int64
	UploadLimit int64
	// UploadIdle is how long the body of an upload may stop arriving before the
	// relay gives up on it (60 s). The deadline moves forward on every read, so a
	// slow but moving upload is never cut; a phone that vanished (Wi-Fi gone, no
	// FIN) no longer holds ACE Music's single upload slot until TCP notices.
	UploadIdle time.Duration
}

// Handler relays allowed requests to the upstream.
type Handler struct {
	up          *Upstream
	short       *httputil.ReverseProxy
	long        *httputil.ReverseProxy
	jsonLimit   int64
	uploadLimit int64
	uploadIdle  time.Duration
}

// New builds the handler.
func New(up *Upstream, o Options) *Handler {
	if o.HeaderTimeout <= 0 {
		o.HeaderTimeout = 30 * time.Second
	}
	if o.ScoreTimeout <= 0 {
		o.ScoreTimeout = 15 * time.Minute
	}
	if o.JSONLimit <= 0 {
		o.JSONLimit = MaxJSONBody
	}
	if o.UploadLimit <= 0 {
		o.UploadLimit = MaxUploadBody
	}
	if o.UploadIdle <= 0 {
		o.UploadIdle = 60 * time.Second
	}
	h := &Handler{up: up, jsonLimit: o.JSONLimit, uploadLimit: o.UploadLimit, uploadIdle: o.UploadIdle}
	h.short = h.newProxy(o.HeaderTimeout)
	h.long = h.newProxy(o.ScoreTimeout)
	return h
}

func (h *Handler) newProxy(headerTimeout time.Duration) *httputil.ReverseProxy {
	tr := &http.Transport{
		Proxy:                 nil,
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		ResponseHeaderTimeout: headerTimeout,
		MaxIdleConns:          4,
		IdleConnTimeout:       60 * time.Second,
		DisableCompression:    true, // pass bytes through untouched
	}
	return &httputil.ReverseProxy{
		Transport:     tr,
		FlushInterval: -1, // flush every write: audio and events are never held back
		Rewrite: func(pr *httputil.ProxyRequest) {
			base := pr.In.Context().Value(baseKey{}).(*url.URL)
			out := pr.Out
			out.URL.Scheme = "http"
			out.URL.Host = base.Host
			out.URL.Path = pr.In.URL.Path
			out.URL.RawPath = ""
			out.URL.RawQuery = pr.In.URL.RawQuery
			out.Host = HostHeader(base)
			hdr := make(http.Header, len(forwardHeaders))
			for _, k := range forwardHeaders {
				if v, ok := pr.In.Header[http.CanonicalHeaderKey(k)]; ok {
					hdr[http.CanonicalHeaderKey(k)] = v
				}
			}
			out.Header = hdr
		},
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Del("Set-Cookie")
			resp.Header.Set("X-Content-Type-Options", "nosniff")
			return nil
		},
		ErrorHandler: h.errorHandler,
	}
}

func (h *Handler) errorHandler(w http.ResponseWriter, r *http.Request, err error) {
	var mbe *http.MaxBytesError
	stalled, _ := r.Context().Value(stallKey{}).(*atomic.Bool)
	switch {
	case stalled != nil && stalled.Load():
		// The phone stopped sending; ACE Music is fine, so it is not marked down.
		apierr.Write(w, http.StatusRequestTimeout, apierr.RequestTimeout, "the upload stopped arriving")
	case errors.As(err, &mbe):
		apierr.Write(w, http.StatusRequestEntityTooLarge, apierr.TooLarge, "request body is too large")
	case errors.Is(err, context.Canceled):
		w.WriteHeader(499) // the phone went away; nothing to tell it
	default:
		if base, ok := r.Context().Value(baseKey{}).(*url.URL); ok {
			h.up.Invalidate(base)
		}
		apierr.Write(w, http.StatusBadGateway, apierr.UpstreamDown, "ACE Music is not reachable")
	}
}

// ServeHTTP relays r if the allow table permits it.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	kind, ok := Match(r.Method, r.URL)
	if !ok {
		apierr.Write(w, http.StatusNotFound, apierr.NotAllowed, "this path is not available through the relay")
		return
	}

	switch kind {
	case KindRead, KindExport:
		r.Body = http.NoBody
		r.ContentLength = 0
	case KindJSON, KindScore:
		if r.ContentLength > h.jsonLimit {
			tooLarge(w)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, h.jsonLimit))
		if err != nil {
			var mbe *http.MaxBytesError
			if errors.As(err, &mbe) {
				tooLarge(w)
			} else {
				apierr.Write(w, http.StatusBadRequest, apierr.BadRequest, "could not read the request body")
			}
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
		r.Header.Set("Content-Length", strconv.Itoa(len(body)))
	case KindUpload:
		if r.ContentLength > h.uploadLimit {
			tooLarge(w)
			return
		}
		if r.ContentLength == 0 {
			// No body to wait for: a read deadline here would never be cleared by a
			// read, and would end the request while ACE Music answers.
			break
		}
		// A stalled body must also end the request to ACE Music at once: the
		// transport otherwise keeps waiting for ACE Music's answer, which waits for
		// the rest of the body.
		stalled := new(atomic.Bool)
		ctx, cancel := context.WithCancel(context.WithValue(r.Context(), stallKey{}, stalled))
		defer cancel()
		r = r.WithContext(ctx)
		r.Body = newIdleBody(http.MaxBytesReader(w, r.Body, h.uploadLimit), http.NewResponseController(w), h.uploadIdle, r.ContentLength, stalled, cancel)
	}

	base, err := h.up.Resolve(r.Context())
	if err != nil {
		apierr.Write(w, http.StatusBadGateway, apierr.UpstreamDown, "ACE Music is not reachable")
		return
	}
	r = r.WithContext(context.WithValue(r.Context(), baseKey{}, base))
	if kind == KindScore || kind == KindUpload || kind == KindExport {
		h.long.ServeHTTP(w, r)
		return
	}
	h.short.ServeHTTP(w, r)
}

func tooLarge(w http.ResponseWriter) {
	apierr.Write(w, http.StatusRequestEntityTooLarge, apierr.TooLarge, "request body is too large")
}

// idleBody moves the connection's read deadline forward before every read of
// an upload body, so the body may pause at most idle at a time. Once the body
// has been read to its end the deadline is cleared: after that the server's own
// read (which watches for the phone going away while ACE Music answers, up to
// ScoreTimeout) must not hit it.
type idleBody struct {
	r       io.ReadCloser
	rc      *http.ResponseController
	idle    time.Duration
	left    int64 // bytes still expected, or -1 when unknown
	stalled *atomic.Bool
	abort   context.CancelFunc
	done    bool
}

func newIdleBody(r io.ReadCloser, rc *http.ResponseController, idle time.Duration, length int64, stalled *atomic.Bool, abort context.CancelFunc) *idleBody {
	if length < 0 {
		length = -1
	}
	b := &idleBody{r: r, rc: rc, idle: idle, left: length, stalled: stalled, abort: abort}
	_ = rc.SetReadDeadline(time.Now().Add(idle))
	return b
}

func (b *idleBody) Read(p []byte) (int, error) {
	if b.done {
		return 0, io.EOF
	}
	_ = b.rc.SetReadDeadline(time.Now().Add(b.idle))
	n, err := b.r.Read(p)
	if b.left > 0 {
		b.left -= int64(n)
	}
	if err != nil {
		var ne net.Error
		if errors.Is(err, os.ErrDeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
			b.stalled.Store(true)
			b.abort()
		}
	}
	if err == io.EOF || b.left == 0 {
		b.finish()
	}
	return n, err
}

func (b *idleBody) finish() {
	if !b.done {
		b.done = true
		_ = b.rc.SetReadDeadline(time.Time{})
	}
}

// Close is called by the transport, also after a failed read. It leaves the
// deadline as it is: closing the server's body drains what is left of it, and
// clearing the deadline here would let that drain wait for a vanished phone
// (after a stall the deadline has already passed, so the drain ends at once).
func (b *idleBody) Close() error {
	return b.r.Close()
}
