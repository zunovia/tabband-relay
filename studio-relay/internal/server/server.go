// Package server assembles the relay's HTTP interface: the /relay/v1 endpoints
// (hello, pair, status), token checking, and the allowed ACE Music paths.
package server

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode"

	"studiorelay/internal/apierr"
	"studiorelay/internal/auth"
	"studiorelay/internal/config"
	"studiorelay/internal/pairing"
	"studiorelay/internal/proxy"
)

// Service name reported by /relay/v1/hello.
const Service = "studio-relay"

// Server limits.
const (
	ReadHeaderTimeout = 10 * time.Second
	IdleTimeout       = 120 * time.Second
	MaxHeaderBytes    = 16 << 10
	maxPairBody       = 4 << 10
	maxDeviceName     = 64
)

// Deps are the parts the handler is built from.
type Deps struct {
	Version  string
	Store    *config.Store
	Pairing  *pairing.Manager
	Auth     *auth.Authenticator
	Upstream *proxy.Upstream
	Proxy    http.Handler
	Logger   *slog.Logger
	// OnPaired is called after a device was added (to close the pairing window display).
	OnPaired func(config.Device)
}

// Handler returns the relay's top-level handler, with request logging.
func Handler(d Deps) http.Handler {
	s := &srv{Deps: d}
	mux := http.NewServeMux() // only for the fixed /relay/v1 names; everything else goes to s.other
	mux.HandleFunc("/relay/v1/hello", s.hello)
	mux.HandleFunc("/relay/v1/pair", s.pair)
	mux.Handle("/relay/v1/status", d.Auth.Require(http.HandlerFunc(s.status)))
	protected := d.Auth.Require(d.Proxy)
	root := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/relay/v1/") {
			// ServeMux would clean paths and redirect; take only exact names. A name written with
			// needless encoding (%68ello: RawPath is set) is refused too, like the allow table does.
			switch {
			case r.URL.RawPath != "" || r.URL.Opaque != "":
				apierr.Write(w, http.StatusNotFound, apierr.NotAllowed, "unknown relay path")
			case r.URL.Path == "/relay/v1/hello", r.URL.Path == "/relay/v1/pair", r.URL.Path == "/relay/v1/status":
				mux.ServeHTTP(w, r)
			default:
				apierr.Write(w, http.StatusNotFound, apierr.NotAllowed, "unknown relay path")
			}
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/examples.json" {
			protected.ServeHTTP(w, r) // token first, then the allow table
			return
		}
		apierr.Write(w, http.StatusNotFound, apierr.NotAllowed, "this path is not available through the relay")
	})
	return logging(d.Logger, root)
}

type srv struct{ Deps }

func methodOnly(w http.ResponseWriter, r *http.Request, method string) bool {
	if r.Method == method {
		return true
	}
	w.Header().Set("Allow", method)
	apierr.Write(w, http.StatusMethodNotAllowed, apierr.NotAllowed, "method not allowed")
	return false
}

func (s *srv) hello(w http.ResponseWriter, r *http.Request) {
	if !methodOnly(w, r, http.MethodGet) || s.Auth.Block(w, r) {
		return
	}
	apierr.JSON(w, http.StatusOK, map[string]string{
		"service": Service, "version": s.Version, "relay_id": s.Store.RelayID(),
	})
}

type pairRequest struct {
	Code   string `json:"code"`
	Device string `json:"device"`
	// ReplaceToken is optional: the token this phone holds now. Together with a
	// correct pairing code it lets the phone re-pair after the PC's address
	// changed without adding a second device (see config.Store.Replace). Without
	// the code nothing happens, and a token that is not registered is ignored.
	ReplaceToken string `json:"replace_token"`
}

// saveFailedMessage is the reply when the pairing code was right (and is now used
// up) but the device could not be saved. The app shows it under "details".
const saveFailedMessage = "could not save the device; the pairing code is used up, so show a new QR code on the PC (run studio-relay serve --pair again) and read it again"

func (s *srv) pair(w http.ResponseWriter, r *http.Request) {
	if !methodOnly(w, r, http.MethodPost) || s.Auth.Block(w, r) {
		return
	}
	var req pairRequest
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPairBody))
	if err != nil || json.Unmarshal(body, &req) != nil {
		apierr.Write(w, http.StatusBadRequest, apierr.BadRequest, "expected JSON {\"code\":\"...\",\"device\":\"...\"}")
		return
	}
	key := auth.ClientKey(r)
	switch err := s.Pairing.Redeem(req.Code); {
	case errors.Is(err, pairing.ErrClosed):
		s.Auth.Limiter.Fail(key)
		apierr.Write(w, http.StatusForbidden, apierr.PairingClosed, "pairing is not open; start the relay with --pair")
		return
	case errors.Is(err, pairing.ErrInvalid):
		s.Auth.Limiter.Fail(key)
		apierr.Write(w, http.StatusForbidden, apierr.PairingInvalid, "the pairing code is wrong")
		return
	case err != nil:
		apierr.Write(w, http.StatusInternalServerError, apierr.BadRequest, "pairing failed")
		return
	}
	token, hash, err := auth.NewToken()
	if err != nil {
		apierr.Write(w, http.StatusInternalServerError, apierr.BadRequest, "could not make a token")
		return
	}
	oldHash := ""
	if req.ReplaceToken != "" {
		oldHash = auth.HashToken(req.ReplaceToken)
	}
	dev, replaced, err := s.Store.Replace(oldHash, cleanName(req.Device), hash)
	if err != nil {
		s.Logger.Error("saving device failed", "err", err)
		// The code was already used up (one use only), so the phone cannot just try again: say what to do.
		apierr.Write(w, http.StatusInternalServerError, apierr.BadRequest, saveFailedMessage)
		return
	}
	s.Logger.Info("device paired", "device_id", dev.ID, "name", dev.Name, "replaced", replaced)
	if s.OnPaired != nil {
		s.OnPaired(dev)
	}
	apierr.JSON(w, http.StatusOK, map[string]any{
		"token": token, "device_id": dev.ID, "relay_id": s.Store.RelayID(), "replaced": replaced,
	})
}

func (s *srv) status(w http.ResponseWriter, r *http.Request) {
	if !methodOnly(w, r, http.MethodGet) {
		return
	}
	apierr.JSON(w, http.StatusOK, map[string]any{
		"relay_version": s.Version,
		"upstream":      s.Upstream.Status(r.Context()),
	})
}

// cleanName keeps a device name short and printable: control characters and
// format characters (Cf: right-to-left override U+202E, zero-width marks, BOM)
// are dropped, so a name cannot reorder or hide text where it is shown.
func cleanName(n string) string {
	var out []rune
	for _, r := range strings.TrimSpace(n) {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		out = append(out, r)
		if len(out) >= maxDeviceName {
			break
		}
	}
	if len(out) == 0 {
		return "device"
	}
	return string(out)
}

// ---- logging ----

type recorder struct {
	http.ResponseWriter
	status int
}

func (w *recorder) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *recorder) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach Flush on the real writer.
func (w *recorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *recorder) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// logging writes one line per request: method, path (no query), status,
// duration, source. Tokens, codes, Authorization, query strings and bodies are
// never logged.
func logging(l *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &recorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		status := rec.status
		if status == 0 {
			status = http.StatusOK
		}
		l.Info("request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", status,
			"ms", time.Since(start).Milliseconds(),
			"from", auth.ClientKey(r),
		)
	})
}
