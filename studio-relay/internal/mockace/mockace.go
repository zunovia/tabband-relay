// Package mockace is a stand-in for the ACE Music HTTP service, used to test
// the relay and the Android app without models. It follows upstream/docs/API.md.
//
// Differences from the real service (the mock is smaller on purpose):
//
//   - Audio is a fixed chord (see Sample), not music. The "generation" is a
//     schedule: with Speed 1 the audio grows 2 s per second, and Speed multiplies
//     that. Time comes from an injected clock, so tests can step it.
//   - GET /flac answers 501 {"error":"mock: not implemented"}. /wav is 16-bit
//     PCM (the real one is 24-bit), /pcm is float32, and /mp3 is a dummy with
//     the real file's shape (ID3v2 header, then silent 320 kbps 48 kHz
//     MPEG-1 Layer III frames; see writeMP3), as audio/mpeg with a
//     Content-Length. The real service encodes the whole file before it
//     answers; the mock answers at once.
//   - POST /score answers like the real service's order: the last abc or
//     abc_final event of the song if there is one, else the score the song was
//     made from (options.score), else a fixed one-bar score, all with source
//     "song". The song must be complete first (the real service answers a
//     song that already has an abc event even while it is running). Only an
//     uploaded song goes to "SheetSage2", which Options.SheetSage2
//     (--sheetsage2) plays: "missing" (default) answers 409
//     {"error":"Install SheetSage2 first","install":true}; "fail" answers 400
//     {"error":"SheetSage2 wrote no score: no ABC"} (the real service's
//     ValueError); "ready" waits (simulated transcription of half the song's
//     length, 2-30 s, divided by Speed, in real time; a closed request stops
//     the wait and saves nothing), then answers a fixed two-voice score with
//     chord names (mockTranscribed), source "sheetsage2", seconds and
//     transcribe_seconds, and adds the abc and stage_end (abc, transcribed)
//     events to the song, so the next /score is immediate with source "song".
//     The real transcription depends on the audio; the mock's does not.
//   - GET /api/cover answers {"ready":false,"folder":null,"python":null} for
//     "missing" (as the real service does before SheetSage2 is set up) and
//     {"ready":true,"folder":…,"python":…,"device":"cpu","error":null} for
//     "ready" and "fail". The real "ready" answer also carries the fields of
//     SheetSage2's own --check report. POST /api/cover/setup is not served
//     (404), as the relay never forwards it.
//   - Events: status, metadata, lm_progress, stage_end (plan, music), abc and
//     abc_final (only for "abc": true without a score; fixed short scores),
//     dit (one per window; start/end in frames, 25 per second), audio,
//     first_pcm, fork. No decoder, warning or error events, and no abc stage
//     in lm_progress/stage_end. "pausing" is skipped: pause goes straight to
//     "paused".
//   - progress (events?progress=1) is null outside a stage, while paused and
//     after completion. The stage timing is invented: music (128 tokens) from
//     0.15 s to 0.35 s of simulated time, then first_window (the DiT pass of
//     the first window, 8 steps) and dit (later windows, 8 steps each);
//     "current" counts steps/tokens done and "total" is never null.
//   - Only the options duration (0.08-600, default 30), seed (random if missing
//     or negative), batch (1-4), caption (required), score (non-empty text),
//     score_semitones (integer -12..12) and score_octaves (integer -2..2) are
//     checked; the other options are echoed back as sent. A null score,
//     score_semitones or score_octaves counts as missing. A score is followed
//     only in the sense that its Q:, K: and M: header lines fill the metadata
//     event (default 120, C major, 4; the key is "<tonic> major" or
//     "<tonic> minor"); the audio is the same chord, and the transposition
//     options are validated but not applied (the score is kept as sent).
//     yue2_cot is ignored.
//   - With Options.AudioCPP (--audiocpp NAME) the mock plays the audio.cpp
//     (GGUF) engine: /api/info adds "audiocpp": NAME, "audio_kind" (default
//     "music"; --audio-kind) and "audiocpp_fields": {}, and POST /api/sessions
//     with a score answers 400 {"error":"mock: this engine does not follow
//     scores"}. This is an ASSUMPTION: the real audio.cpp path's answer to a
//     score is unconfirmed (docs/MODELS.md only says scores need the native
//     Flash). Only audiocpp, not audio_kind, makes the mock refuse a score;
//     without --audiocpp the keys audiocpp and audiocpp_fields are absent.
//   - A new song is queued only while another one is running or queued; a
//     paused song does not hold the queue.
//   - Uploads are counted and discarded (300 MB limit kept; an oversize body
//     is 413 here, 400 "The audio file must be smaller than 300 MB" in the real
//     service); any bytes are accepted (the real service decodes WAV, FLAC,
//     MP3 and Ogg itself and needs FFmpeg for the rest, else 400); the song
//     gets an invented length of one second per 16 kB. The answer is the song
//     object (id, status, options, song) as the real job.public(); options
//     carry "upload": the file name, as the real ones do.
//   - GET /api/sessions ignores workspace/playlist/source; sort is newest,
//     oldest or liked. POST /api/library and POST .../cover answer 501.
//   - GET /api/info answers readiness from Options.Readiness; while it is not
//     "ready", POST /api/sessions answers 503. Other routes (settings, update,
//     profile, prompts, model/*, startup, launch, desktop) answer 404; POST
//     /api/shutdown answers 202 but does nothing, and is recorded so a test can
//     prove the relay never forwards it.
//   - ACEMUSIC_ALLOWED_HOSTS is not supported.
//   - /examples.json holds five entries, not 200.
//
// The Host/Origin guard is the same as ACE Music's (guard.rs).
package mockace

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	mrand "math/rand/v2"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Limits (the same as upstream).
const (
	MaxJSONBody   = 64 << 10
	MaxUploadBody = 300 << 20
	pageSize      = 20
	maxEvents     = 256
	maxRecords    = 2000
)

// Options configure a Server.
type Options struct {
	// Speed multiplies simulated time (default 10).
	Speed float64
	// Clock gives the current time (default time.Now). Tests inject their own.
	Clock func() time.Time
	// Readiness is what /api/info reports (default "ready").
	Readiness string
	// Version is reported by /api/identity (default "0.0.0-mock").
	Version string
	// AudioCPP, when set, makes the mock answer as the audio.cpp engine: /api/info
	// gains audiocpp, audio_kind and audiocpp_fields, and POST /api/sessions
	// refuses a score (400).
	AudioCPP string
	// AudioKind is reported as audio_kind (default "music" when AudioCPP is set;
	// when AudioCPP is empty it is reported only if set).
	AudioKind string
	// SheetSage2 is the state of the transcription add-on: "missing" (default),
	// "ready" or "fail". See the package comment.
	SheetSage2 string
}

// SheetSage2 states.
const (
	SheetSage2Missing = "missing"
	SheetSage2Ready   = "ready"
	SheetSage2Fail    = "fail"
)

// Record is one request the server saw (before the guard decided).
type Record struct {
	Method        string
	Path          string
	RawQuery      string
	Host          string
	Origin        string
	Authorization string
	Cookie        string
	Forwarded     string
	XForwarded    string
	Status        int
}

// Server is the mock service. Use Handler to serve it.
type Server struct {
	opt Options

	mu        sync.Mutex
	last      time.Time
	sessions  map[string]*session
	order     []string
	records   []Record
	readiness string
}

// New makes a server.
func New(o Options) *Server {
	if o.Speed <= 0 {
		o.Speed = 10
	}
	if o.Clock == nil {
		o.Clock = time.Now
	}
	if o.Readiness == "" {
		o.Readiness = "ready"
	}
	if o.Version == "" {
		o.Version = "0.0.0-mock"
	}
	if o.AudioCPP != "" && o.AudioKind == "" {
		o.AudioKind = "music"
	}
	if o.SheetSage2 == "" {
		o.SheetSage2 = SheetSage2Missing
	}
	return &Server{opt: o, last: o.Clock(), sessions: map[string]*session{}, readiness: o.Readiness}
}

// SetReadiness changes what /api/info reports.
func (s *Server) SetReadiness(r string) {
	s.mu.Lock()
	s.readiness = r
	s.mu.Unlock()
}

// Records returns a copy of the requests seen so far.
func (s *Server) Records() []Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Record(nil), s.records...)
}

// CountPath counts recorded requests with this exact path (any method).
func (s *Server) CountPath(p string) int {
	n := 0
	for _, r := range s.Records() {
		if r.Path == p {
			n++
		}
	}
	return n
}

var idRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// Handler returns the HTTP handler.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(s.serve)
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (s *Server) serve(rw http.ResponseWriter, r *http.Request) {
	w := &statusWriter{ResponseWriter: rw}
	rec := Record{
		Method: r.Method, Path: r.URL.Path, RawQuery: r.URL.RawQuery, Host: r.Host,
		Origin: r.Header.Get("Origin"), Authorization: r.Header.Get("Authorization"),
		Cookie: r.Header.Get("Cookie"), Forwarded: r.Header.Get("Forwarded"),
		XForwarded: r.Header.Get("X-Forwarded-For"),
	}
	defer func() {
		rec.Status = w.status
		s.mu.Lock()
		if len(s.records) >= maxRecords {
			s.records = s.records[1:]
		}
		s.records = append(s.records, rec)
		s.mu.Unlock()
	}()

	origin, hasOrigin := r.Header["Origin"]
	o := ""
	if hasOrigin && len(origin) > 0 {
		o = origin[0]
	}
	if msg := refuse(r.Method, r.Host, o, hasOrigin); msg != "" {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": msg})
		return
	}
	s.route(w, r)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func errJSON(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}

func (s *Server) route(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	get, post := r.Method == http.MethodGet, r.Method == http.MethodPost
	switch {
	case get && p == "/api/identity":
		writeJSON(w, 200, map[string]any{"service": "acemusic", "version": s.opt.Version})
	case get && p == "/api/info":
		s.info(w)
	case get && p == "/examples.json":
		writeJSON(w, 200, examples)
	case get && p == "/api/cover":
		s.coverStatus(w)
	case get && p == "/api/library":
		writeJSON(w, 200, map[string]any{
			"workspaces": []map[string]any{{"id": "default", "name": ""}},
			"playlists":  []any{},
		})
	case post && p == "/api/library":
		errJSON(w, http.StatusNotImplemented, "mock: not implemented")
	case post && p == "/api/library/upload":
		s.upload(w, r)
	case post && p == "/api/shutdown":
		writeJSON(w, http.StatusAccepted, map[string]any{"shutting_down": true})
	case get && p == "/api/sessions":
		s.list(w, r)
	case post && p == "/api/sessions":
		s.create(w, r)
	case strings.HasPrefix(p, "/api/sessions/"):
		s.sessionRoute(w, r, strings.TrimPrefix(p, "/api/sessions/"))
	default:
		errJSON(w, http.StatusNotFound, "not found")
	}
}

func (s *Server) info(w http.ResponseWriter) {
	s.mu.Lock()
	s.tickLocked()
	running, queued := []string{}, []string{}
	for _, id := range s.order {
		switch s.sessions[id].status {
		case "running":
			running = append(running, id)
		case "queued":
			queued = append(queued, id)
		}
	}
	var current any
	if len(running) > 0 {
		current = running[0]
	}
	ready := s.readiness
	s.mu.Unlock()
	out := map[string]any{
		"readiness": ready, "busy": len(running) > 0, "current": current,
		"running": running, "queued": queued,
		"lm_backend": "mock", "flash_precision": "none", "audio_backend": "mock",
		"audio_device": "cpu", "can_initialize": false, "warmup_seconds": 0.0,
		"sampling_defaults": map[string]any{
			"plan":  map[string]any{"temperature": 1.0, "top_k": 30, "top_p": 0.9, "penalty": 1.0, "window": 0},
			"abc":   map[string]any{"temperature": 0.7, "top_k": 30, "top_p": 0.9, "penalty": 1.005, "window": 100},
			"music": map[string]any{"temperature": 1.0, "top_k": 100, "top_p": 0.95, "penalty": 1.2, "window": 50},
		},
	}
	if s.opt.AudioCPP != "" {
		out["audiocpp"] = s.opt.AudioCPP
		out["audiocpp_fields"] = map[string]any{}
	}
	if s.opt.AudioKind != "" {
		out["audio_kind"] = s.opt.AudioKind
	}
	writeJSON(w, 200, out)
}

// readJSON reads a JSON object body of at most 64 KiB. An empty body is {}.
func readJSON(w http.ResponseWriter, r *http.Request) (map[string]any, bool) {
	if r.ContentLength > MaxJSONBody {
		errJSON(w, http.StatusRequestEntityTooLarge, "request too large")
		return nil, false
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxJSONBody))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			errJSON(w, http.StatusRequestEntityTooLarge, "request too large")
		} else {
			errJSON(w, http.StatusBadRequest, "could not read the body")
		}
		return nil, false
	}
	m := map[string]any{}
	if len(strings.TrimSpace(string(data))) == 0 {
		return m, true
	}
	if err := json.Unmarshal(data, &m); err != nil {
		errJSON(w, http.StatusBadRequest, "invalid JSON")
		return nil, false
	}
	return m, true
}

func newID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// ---- POST /api/sessions ----

func (s *Server) create(w http.ResponseWriter, r *http.Request) {
	body, ok := readJSON(w, r)
	if !ok {
		return
	}
	caption, _ := body["caption"].(string)
	if strings.TrimSpace(caption) == "" {
		errJSON(w, http.StatusBadRequest, "caption is required")
		return
	}
	duration := 30.0
	if v, has := body["duration"]; has && v != nil {
		f, isNum := v.(float64)
		if !isNum || f < 0.08 || f > 600 || math.IsNaN(f) {
			errJSON(w, http.StatusBadRequest, "duration must be between 0.08 and 600 seconds")
			return
		}
		duration = f
	}
	seed := int64(-1)
	if v, has := body["seed"]; has && v != nil {
		f, isNum := v.(float64)
		if !isNum || f != math.Trunc(f) {
			errJSON(w, http.StatusBadRequest, "seed must be an integer")
			return
		}
		seed = int64(f)
	}
	if seed < 0 {
		seed = mrand.Int64N(1 << 31)
	}
	batch := 1
	if v, has := body["batch"]; has && v != nil {
		f, isNum := v.(float64)
		if !isNum || f != math.Trunc(f) || f < 1 || f > 4 {
			errJSON(w, http.StatusBadRequest, "batch must be 1 to 4")
			return
		}
		batch = int(f)
	}

	if v, has := body["score"]; has && v != nil {
		sc, isStr := v.(string)
		if !isStr || strings.TrimSpace(sc) == "" {
			errJSON(w, http.StatusBadRequest, "score must be non-empty ABC text")
			return
		}
	}
	for _, f := range []struct {
		key      string
		min, max float64
	}{{"score_semitones", -12, 12}, {"score_octaves", -2, 2}} {
		if v, has := body[f.key]; has && v != nil {
			n, isNum := v.(float64)
			if !isNum || n != math.Trunc(n) || n < f.min || n > f.max {
				errJSON(w, http.StatusBadRequest, fmt.Sprintf("%s must be an integer from %g to %g", f.key, f.min, f.max))
				return
			}
		}
	}
	if v, has := body["score"]; has && v != nil && s.opt.AudioCPP != "" {
		errJSON(w, http.StatusBadRequest, "mock: this engine does not follow scores")
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	// Same statuses as the real service (daemon/api.rs, mod.rs require_ready):
	// warming and failed are 503, cold is 400.
	switch s.readiness {
	case "ready":
	case "cold":
		errJSON(w, http.StatusBadRequest, "Load the resident models before generating")
		return
	case "failed":
		errJSON(w, http.StatusServiceUnavailable, "Model warmup failed; check the service log and restart")
		return
	default:
		errJSON(w, http.StatusServiceUnavailable, "The models are warming up")
		return
	}
	s.tickLocked()
	ids := make([]string, 0, batch)
	var first *session
	for i := 0; i < batch; i++ {
		opts := map[string]any{}
		for k, v := range body {
			opts[k] = v
		}
		opts["caption"] = caption
		opts["duration"] = duration
		opts["seed"] = seed + int64(i)
		se := s.newSessionLocked(opts, caption, duration, seed+int64(i), "")
		ids = append(ids, se.id)
		if first == nil {
			first = se
		}
	}
	obj := first.obj()
	obj["batch"] = ids
	writeJSON(w, http.StatusOK, obj)
}

func (s *Server) newSessionLocked(opts map[string]any, caption string, duration float64, seed int64, forkOf string) *session {
	se := &session{
		id: newID(), opts: opts, caption: caption, title: caption, duration: duration, seed: seed,
		workspace: "default", created: s.opt.Clock(), clock: s.opt.Clock, forkOf: forkOf,
	}
	s.sessions[se.id] = se
	s.order = append(s.order, se.id)
	if s.generatingLocked() {
		se.status = "queued"
		se.emit(map[string]any{"event": "status", "status": "queued", "elapsed": 0.0})
	} else {
		s.startLocked(se)
	}
	return se
}

func (s *Server) generatingLocked() bool {
	for _, se := range s.sessions {
		if se.status == "running" || se.status == "queued" {
			return true
		}
	}
	return false
}

// ---- session routes ----

func (s *Server) sessionRoute(w http.ResponseWriter, r *http.Request, rest string) {
	id, sub, _ := strings.Cut(rest, "/")
	if !idRe.MatchString(id) {
		errJSON(w, http.StatusNotFound, "unknown session or range")
		return
	}
	get, post := r.Method == http.MethodGet, r.Method == http.MethodPost
	s.mu.Lock()
	s.tickLocked()
	se := s.sessions[id]
	s.mu.Unlock()

	switch {
	case get && sub == "":
		s.withSession(w, se, true, func(se *session) { writeJSON(w, 200, se.obj()) })
	case get && sub == "events":
		s.events(w, r, se)
	case get && sub == "pcm":
		s.pcm(w, r, se)
	case get && sub == "wav":
		s.wav(w, se)
	case get && sub == "mp3":
		s.mp3(w, se)
	case get && sub == "flac":
		errJSON(w, http.StatusNotImplemented, "mock: not implemented")
	case get && sub == "cover":
		s.cover(w, se)
	case post && (sub == "pause" || sub == "resume" || sub == "stop"):
		s.control(w, r, se, sub)
	case post && sub == "retake":
		s.retake(w, r, se)
	case post && sub == "score":
		s.score(w, r, se)
	case post && sub == "song":
		s.song(w, r, se)
	case post && sub == "cover":
		errJSON(w, http.StatusNotImplemented, "mock: not implemented")
	default:
		errJSON(w, http.StatusNotFound, "not found")
	}
}

// withSession runs fn with the session under the lock; an unknown session is
// 404 for a read and 400 for a change (as in API.md).
func (s *Server) withSession(w http.ResponseWriter, se *session, read bool, fn func(*session)) {
	if se == nil {
		if read {
			errJSON(w, http.StatusNotFound, "unknown session or range")
		} else {
			errJSON(w, http.StatusBadRequest, "unknown session")
		}
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(se)
}

func (s *Server) events(w http.ResponseWriter, r *http.Request, se *session) {
	since := 0
	if v := r.URL.Query().Get("since"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			errJSON(w, http.StatusBadRequest, "since must be a non-negative integer")
			return
		}
		since = n
	}
	withProgress := r.URL.Query().Get("progress") == "1"
	s.withSession(w, se, true, func(se *session) {
		out := []map[string]any{}
		for _, ev := range se.events {
			if ev["seq"].(int) > since {
				out = append(out, ev)
				if len(out) == maxEvents {
					break
				}
			}
		}
		reply := map[string]any{"events": out, "status": se.status}
		if withProgress {
			reply["progress"] = se.progress()
		}
		writeJSON(w, 200, reply)
	})
}

func (s *Server) pcm(w http.ResponseWriter, r *http.Request, se *session) {
	q := r.URL.Query()
	start, e1 := strconv.ParseInt(q.Get("start"), 10, 64)
	end, e2 := strconv.ParseInt(q.Get("end"), 10, 64)
	if e1 != nil || e2 != nil || start < 0 || end <= start {
		errJSON(w, http.StatusBadRequest, "start and end must be integers with 0 <= start < end")
		return
	}
	if se == nil {
		errJSON(w, http.StatusNotFound, "unknown session or range")
		return
	}
	s.mu.Lock()
	avail := se.audioEnd
	s.mu.Unlock()
	if end-start > MaxPCMFrames || end > avail {
		errJSON(w, http.StatusNotFound, "unknown session or range")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	contentLength(w, (end-start)*bytesPerPCM)
	w.WriteHeader(http.StatusOK)
	_ = writePCM(w, start, end)
}

func (s *Server) wav(w http.ResponseWriter, se *session) {
	if se == nil {
		errJSON(w, http.StatusNotFound, "unknown session or range")
		return
	}
	s.mu.Lock()
	frames := se.audioEnd
	s.mu.Unlock()
	if frames <= 0 {
		errJSON(w, http.StatusBadRequest, "the song has no audio yet")
		return
	}
	w.Header().Set("Content-Type", "audio/wav")
	contentLength(w, wavHeaderBytes+frames*bytesPerWAV)
	w.WriteHeader(http.StatusOK)
	_ = writeWAV(w, frames)
}

// mp3 answers like the real service: 400 while the song has no audio yet,
// else the whole song so far as MP3 (a dummy; see writeMP3).
func (s *Server) mp3(w http.ResponseWriter, se *session) {
	if se == nil {
		errJSON(w, http.StatusNotFound, "unknown session or range")
		return
	}
	s.mu.Lock()
	frames := se.audioEnd
	s.mu.Unlock()
	if frames <= 0 {
		errJSON(w, http.StatusBadRequest, "the song has no audio yet")
		return
	}
	w.Header().Set("Content-Type", "audio/mpeg")
	contentLength(w, mp3Bytes(frames))
	w.WriteHeader(http.StatusOK)
	_ = writeMP3(w, frames)
}

func (s *Server) cover(w http.ResponseWriter, se *session) {
	if se == nil {
		errJSON(w, http.StatusNotFound, "unknown session or range")
		return
	}
	w.Header().Set("Content-Type", "image/png")
	_, _ = w.Write(coverPNG(se.id))
}

func (s *Server) control(w http.ResponseWriter, r *http.Request, se *session, action string) {
	if _, ok := readJSON(w, r); !ok {
		return
	}
	s.withSession(w, se, false, func(se *session) {
		switch action {
		case "pause":
			if se.status != "running" {
				errJSON(w, http.StatusBadRequest, "the song is not running")
				return
			}
			se.setStatus("paused", nil)
		case "resume":
			if se.status != "paused" {
				errJSON(w, http.StatusBadRequest, "the song is not paused")
				return
			}
			se.setStatus("running", nil)
		case "stop":
			switch se.status {
			case "running", "paused", "queued", "created":
				se.pending = nil
				se.setStatus("stopped", map[string]any{"samples": se.audioEnd})
			}
		}
		s.tickLocked() // a stop may free the queue
		writeJSON(w, 200, se.obj())
	})
}

func (s *Server) retake(w http.ResponseWriter, r *http.Request, se *session) {
	body, ok := readJSON(w, r)
	if !ok {
		return
	}
	s.withSession(w, se, false, func(se *session) {
		if se.status == "running" || se.status == "queued" {
			errJSON(w, http.StatusBadRequest, "pause or stop the song first")
			return
		}
		seed := se.seed + 1
		if v, ok := body["seed"].(float64); ok && v >= 0 {
			seed = int64(v)
		}
		opts := map[string]any{}
		for k, v := range se.opts {
			opts[k] = v
		}
		opts["seed"] = seed
		n := s.newSessionLocked(opts, se.caption, se.duration, seed, se.id)
		writeJSON(w, 200, n.obj())
	})
}

func (s *Server) coverStatus(w http.ResponseWriter) {
	if s.opt.SheetSage2 == SheetSage2Missing {
		writeJSON(w, 200, map[string]any{"ready": false, "folder": nil, "python": nil})
		return
	}
	writeJSON(w, 200, map[string]any{
		"ready": true, "folder": mockSheetSage2Folder, "python": mockSheetSage2Folder + "/.venv/bin/python",
		"device": "cpu", "error": nil,
	})
}

const mockSheetSage2Folder = "/mock/sheetsage2"

func (s *Server) score(w http.ResponseWriter, r *http.Request, se *session) {
	if _, ok := readJSON(w, r); !ok {
		return
	}
	if se == nil {
		errJSON(w, http.StatusBadRequest, "unknown session")
		return
	}
	s.mu.Lock()
	if se.status != "complete" {
		s.mu.Unlock()
		errJSON(w, http.StatusBadRequest, "the song must be finished")
		return
	}
	abc, found := se.lastABC()
	if !found {
		abc = mockABC
		if sc, _ := se.opts["score"].(string); sc != "" {
			abc = sc // a song made from a score keeps it
		}
	}
	seconds := se.duration
	upload := se.upload
	s.mu.Unlock()
	if found || !upload {
		writeJSON(w, 200, map[string]any{"abc": strings.TrimSpace(abc), "source": "song", "seconds": seconds})
		return
	}

	switch s.opt.SheetSage2 {
	case SheetSage2Missing:
		// The same shape as the real 409 (daemon/api.rs adds "install": true).
		writeJSON(w, http.StatusConflict, map[string]any{"error": "Install SheetSage2 first", "install": true})
		return
	case SheetSage2Fail:
		// engine.py raises ValueError, which api.rs answers with 400.
		errJSON(w, http.StatusBadRequest, "SheetSage2 wrote no score: no ABC")
		return
	}
	took := math.Min(math.Max(seconds/2, 2), 30)
	t := time.NewTimer(time.Duration(took / s.opt.Speed * float64(time.Second)))
	defer t.Stop()
	select {
	case <-t.C:
	case <-r.Context().Done():
		return // the caller went away; nothing is saved
	}
	s.mu.Lock()
	se.emit(map[string]any{"event": "abc", "text": mockTranscribed})
	se.emit(map[string]any{"event": "stage_end", "stage": "abc", "reason": "transcribed", "seconds": took})
	s.mu.Unlock()
	writeJSON(w, 200, map[string]any{
		"abc": strings.TrimSpace(mockTranscribed), "source": "sheetsage2", "seconds": seconds, "transcribe_seconds": took,
	})
}

func (s *Server) song(w http.ResponseWriter, r *http.Request, se *session) {
	body, ok := readJSON(w, r)
	if !ok {
		return
	}
	s.withSession(w, se, false, func(se *session) {
		if v, has := body["title"]; has {
			t, isStr := v.(string)
			if !isStr {
				errJSON(w, http.StatusBadRequest, "title must be text")
				return
			}
			se.title = t
		}
		if v, has := body["rating"]; has {
			f, isNum := v.(float64)
			if !isNum || (f != -1 && f != 0 && f != 1) {
				errJSON(w, http.StatusBadRequest, "rating must be 1, 0 or -1")
				return
			}
			se.rating = int(f)
		}
		if v, has := body["workspace"]; has {
			ws, isStr := v.(string)
			if !isStr || ws == "" {
				errJSON(w, http.StatusBadRequest, "workspace must be text")
				return
			}
			se.workspace = ws
		}
		se.updated = s.opt.Clock()
		writeJSON(w, 200, se.row())
	})
}

// ---- library ----

func (s *Server) list(w http.ResponseWriter, r *http.Request) {
	q := strings.ToLower(r.URL.Query().Get("q"))
	sortBy := r.URL.Query().Get("sort")
	offset := 0
	if v := r.URL.Query().Get("offset"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			errJSON(w, http.StatusBadRequest, "offset must be a non-negative integer")
			return
		}
		offset = n
	}
	switch sortBy {
	case "", "newest", "oldest", "liked":
	default:
		errJSON(w, http.StatusBadRequest, "sort must be newest, oldest or liked")
		return
	}
	s.mu.Lock()
	s.tickLocked()
	var all []*session
	for i, id := range s.order {
		se := s.sessions[id]
		se.index = i
		if q == "" || strings.Contains(strings.ToLower(se.title+" "+se.caption), q) {
			all = append(all, se)
		}
	}
	sort.SliceStable(all, func(i, j int) bool {
		switch sortBy {
		case "oldest":
			return all[i].index < all[j].index
		case "liked":
			if all[i].rating != all[j].rating {
				return all[i].rating > all[j].rating
			}
		}
		return all[i].index > all[j].index
	})
	rows := []map[string]any{}
	for i := offset; i < len(all) && i < offset+pageSize; i++ {
		rows = append(rows, all[i].row())
	}
	more := offset+pageSize < len(all)
	s.mu.Unlock()
	writeJSON(w, 200, map[string]any{"sessions": rows, "more": more})
}

func (s *Server) upload(w http.ResponseWriter, r *http.Request) {
	if r.ContentLength > MaxUploadBody {
		errJSON(w, http.StatusRequestEntityTooLarge, "file too large")
		return
	}
	n, err := io.Copy(io.Discard, http.MaxBytesReader(w, r.Body, MaxUploadBody))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			errJSON(w, http.StatusRequestEntityTooLarge, "file too large")
		} else {
			errJSON(w, http.StatusBadRequest, "could not read the file")
		}
		return
	}
	if n == 0 {
		errJSON(w, http.StatusBadRequest, "the file is empty")
		return
	}
	name, err := url.QueryUnescape(r.Header.Get("X-Filename"))
	if err != nil || name == "" {
		name = "upload"
	}
	name = path.Base(strings.ReplaceAll(name, "\\", "/"))
	title := strings.TrimSuffix(name, path.Ext(name))
	if title == "" {
		title = name
	}
	seconds := math.Min(math.Max(float64(n)/16000, 1), 600)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.tickLocked()
	se := &session{
		id: newID(), opts: map[string]any{"caption": title, "duration": seconds, "upload": name}, caption: title, title: title,
		duration: seconds, workspace: "default", created: s.opt.Clock(), clock: s.opt.Clock, upload: true,
		status: "complete",
	}
	total := int64(seconds * SampleRate)
	se.emit(map[string]any{"event": "status", "status": "complete", "samples": total, "elapsed": 0.0})
	se.audioEnd = total
	se.samples = total
	s.sessions[se.id] = se
	s.order = append(s.order, se.id)
	writeJSON(w, 200, se.obj())
}

var examples = []map[string]any{
	{"id": "001", "language": "en", "family": "Jazz", "style": "Piano trio", "caption": "Warm jazz piano, brushed drums", "lyrics": ""},
	{"id": "002", "language": "en", "family": "Pop", "style": "Synth pop", "caption": "Synth pop, bright female vocal, 118 BPM", "lyrics": "[Verse]\nNeon on the water"},
	{"id": "003", "language": "ja", "family": "Rock", "style": "Band", "caption": "Driving rock band, male vocal", "lyrics": "[Chorus]\nLa la la"},
	{"id": "004", "language": "en", "family": "Classical", "style": "Strings", "caption": "Slow string quartet", "lyrics": ""},
	{"id": "005", "language": "en", "family": "Folk", "style": "Acoustic", "caption": "Acoustic guitar and soft voice", "lyrics": "[Verse]\nWalking home"},
}
