package mockace

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type harness struct {
	t   *testing.T
	srv *Server
	clk *fakeClock
	h   http.Handler
}

func newHarness(t *testing.T, speed float64) *harness {
	clk := &fakeClock{t: time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)}
	srv := New(Options{Speed: speed, Clock: clk.Now})
	return &harness{t: t, srv: srv, clk: clk, h: srv.Handler()}
}

func (h *harness) do(method, target string, body []byte, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://127.0.0.1:23765"+target, bytes.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.h.ServeHTTP(rec, req)
	return rec
}

func (h *harness) json(method, target string, v any) (int, map[string]any) {
	var body []byte
	if v != nil {
		body, _ = json.Marshal(v)
	}
	rec := h.do(method, target, body, nil)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func (h *harness) create(body map[string]any) map[string]any {
	code, out := h.json("POST", "/api/sessions", body)
	if code != 200 {
		h.t.Fatalf("create: %d %v", code, out)
	}
	return out
}

func TestGuardTable(t *testing.T) {
	cases := []struct {
		method, host, origin string
		hasOrigin            bool
		want                 bool // refused
	}{
		{"GET", "127.0.0.1:23765", "", false, false},
		{"GET", "localhost:1", "", false, false},
		{"GET", "[::1]:23765", "", false, false},
		{"GET", "LOCALHOST", "", false, false},
		{"GET", "192.168.1.5:23765", "", false, true},
		{"GET", "evil.example", "", false, true},
		{"GET", "127.0.0.1.evil.example", "", false, true},
		{"GET", "", "", false, true},
		{"POST", "127.0.0.1:23765", "", false, false},
		{"POST", "127.0.0.1:23765", "http://127.0.0.1:23765", true, false},
		{"POST", "127.0.0.1:23765", "https://evil.example", true, true},
		{"POST", "127.0.0.1:23765", "http://localhost:23765", true, true},
		{"POST", "127.0.0.1:23765", "null", true, true},
		{"POST", "127.0.0.1:23765", "", true, true},
		{"POST", "127.0.0.1:23765", "tauri://localhost", true, false},
		{"GET", "127.0.0.1:23765", "https://evil.example", true, false},
	}
	for _, c := range cases {
		got := refuse(c.method, c.host, c.origin, c.hasOrigin) != ""
		if got != c.want {
			t.Errorf("%s host=%q origin=%q(%v): refused=%v want %v", c.method, c.host, c.origin, c.hasOrigin, got, c.want)
		}
	}
}

func TestGuardOverHTTP(t *testing.T) {
	h := newHarness(t, 1)
	req := httptest.NewRequest("GET", "http://192.168.1.5:23765/api/identity", nil)
	rec := httptest.NewRecorder()
	h.h.ServeHTTP(rec, req)
	if rec.Code != 403 || !strings.Contains(rec.Body.String(), "Host not allowed") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	rec = h.do("POST", "/api/sessions", []byte(`{"caption":"x"}`), map[string]string{"Origin": "https://evil.example"})
	if rec.Code != 403 {
		t.Errorf("cross-origin POST: %d", rec.Code)
	}
}

func TestIdentityInfoExamples(t *testing.T) {
	h := newHarness(t, 1)
	code, out := h.json("GET", "/api/identity", nil)
	if code != 200 || out["service"] != "acemusic" || out["version"] != "0.0.0-mock" {
		t.Errorf("identity: %d %v", code, out)
	}
	code, out = h.json("GET", "/api/info", nil)
	if code != 200 || out["readiness"] != "ready" || out["busy"] != false {
		t.Errorf("info: %d %v", code, out)
	}
	rec := h.do("GET", "/examples.json", nil, nil)
	var ex []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &ex); err != nil || len(ex) < 3 {
		t.Errorf("examples: %v %d", err, len(ex))
	}
	if code, _ := h.json("GET", "/nope", nil); code != 404 {
		t.Errorf("unknown path: %d", code)
	}
}

func TestCreateValidation(t *testing.T) {
	h := newHarness(t, 1)
	code, out := h.json("POST", "/api/sessions", map[string]any{"lyrics": "x"})
	if code != 400 || out["error"] != "caption is required" {
		t.Errorf("no caption: %d %v", code, out)
	}
	for _, bad := range []map[string]any{
		{"caption": "x", "duration": 0.01},
		{"caption": "x", "duration": 601},
		{"caption": "x", "duration": "long"},
		{"caption": "x", "seed": 1.5},
		{"caption": "x", "batch": 9},
	} {
		if code, _ := h.json("POST", "/api/sessions", bad); code != 400 {
			t.Errorf("%v: %d", bad, code)
		}
	}
	rec := h.do("POST", "/api/sessions", []byte("{not json"), nil)
	if rec.Code != 400 {
		t.Errorf("bad json: %d", rec.Code)
	}
	big := `{"caption":"` + strings.Repeat("a", MaxJSONBody) + `"}`
	if rec := h.do("POST", "/api/sessions", []byte(big), nil); rec.Code != 413 {
		t.Errorf("64 KiB+: %d", rec.Code)
	}
	obj := h.create(map[string]any{"caption": "Warm jazz", "seed": 7})
	opts := obj["options"].(map[string]any)
	if opts["duration"] != 30.0 || opts["seed"] != 7.0 || obj["status"] != "running" {
		t.Errorf("defaults: %v", obj)
	}
	id := obj["id"].(string)
	if !idRe.MatchString(id) {
		t.Errorf("id %q", id)
	}
	if b := obj["batch"].([]any); len(b) != 1 || b[0] != id {
		t.Errorf("batch %v", b)
	}
	// seed missing: drawn
	obj = h.create(map[string]any{"caption": "x"})
	if s := obj["options"].(map[string]any)["seed"].(float64); s < 0 {
		t.Errorf("seed %v", s)
	}
}

func TestReadinessGate(t *testing.T) {
	h := newHarness(t, 1)
	h.srv.SetReadiness("warming")
	if code, _ := h.json("POST", "/api/sessions", map[string]any{"caption": "x"}); code != 503 {
		t.Errorf("warming: %d", code)
	}
	_, info := h.json("GET", "/api/info", nil)
	if info["readiness"] != "warming" {
		t.Errorf("info %v", info)
	}
}

func events(h *harness, id string, since int) (evs []map[string]any, status string, raw map[string]any) {
	code, out := h.json("GET", fmt.Sprintf("/api/sessions/%s/events?since=%d&progress=1", id, since), nil)
	if code != 200 {
		h.t.Fatalf("events: %d %v", code, out)
	}
	for _, e := range out["events"].([]any) {
		evs = append(evs, e.(map[string]any))
	}
	return evs, out["status"].(string), out
}

func names(evs []map[string]any) []string {
	var n []string
	for _, e := range evs {
		n = append(n, e["event"].(string))
	}
	return n
}

func TestGenerationSchedule(t *testing.T) {
	h := newHarness(t, 1)
	obj := h.create(map[string]any{"caption": "Warm jazz", "duration": 6, "seed": 5})
	id := obj["id"].(string)

	evs, status, raw := events(h, id, 0)
	if status != "running" || fmt.Sprint(names(evs)) != "[status metadata]" {
		t.Errorf("t=0: %v status=%s", names(evs), status)
	}
	if evs[0]["status"] != "running" || evs[0]["seed"] != 5.0 {
		t.Errorf("first event %v", evs[0])
	}
	if raw["progress"] != nil {
		t.Errorf("progress at t=0 is between stages, want null: %v", raw["progress"])
	}

	h.clk.Advance(time.Second) // simulated 1 s: first audio window (2 s of audio)
	evs, _, _ = events(h, id, 0)
	var audio []map[string]any
	var firstPCM bool
	for _, e := range evs {
		switch e["event"] {
		case "audio":
			audio = append(audio, e)
		case "first_pcm":
			firstPCM = true
		}
	}
	if len(audio) != 1 || audio[0]["end"] != float64(2*SampleRate) || audio[0]["sample_rate"] != float64(SampleRate) || !firstPCM {
		t.Errorf("after 1 s: audio=%v first_pcm=%v", audio, firstPCM)
	}

	// since: only later events
	last := int(evs[len(evs)-1]["seq"].(float64))
	later, _, _ := events(h, id, last)
	if len(later) != 0 {
		t.Errorf("since=last returned %d events", len(later))
	}

	h.clk.Advance(5 * time.Second)
	evs, status, raw = events(h, id, last)
	if status != "complete" {
		t.Fatalf("status %s", status)
	}
	if raw["progress"] != nil {
		t.Error("progress must be null when complete")
	}
	end := evs[len(evs)-1]
	if end["event"] != "status" || end["status"] != "complete" || end["samples"] != float64(6*SampleRate) {
		t.Errorf("last event %v", end)
	}
	// audio ends: 4 s then 6 s
	var ends []float64
	for _, e := range evs {
		if e["event"] == "audio" {
			ends = append(ends, e["end"].(float64))
		}
	}
	if fmt.Sprint(ends) != fmt.Sprint([]float64{4 * SampleRate, 6 * SampleRate}) {
		t.Errorf("ends %v", ends)
	}
	code, got := h.json("GET", "/api/sessions/"+id, nil)
	if code != 200 || got["status"] != "complete" {
		t.Errorf("get: %d %v", code, got)
	}
}

func TestEventsCapAt256(t *testing.T) {
	h := newHarness(t, 1)
	obj := h.create(map[string]any{"caption": "long", "duration": 600})
	h.clk.Advance(400 * time.Second)
	evs, _, _ := events(h, obj["id"].(string), 0)
	if len(evs) != 256 {
		t.Errorf("events = %d, want 256", len(evs))
	}
}

func TestPauseResumeStop(t *testing.T) {
	h := newHarness(t, 1)
	id := h.create(map[string]any{"caption": "x", "duration": 10})["id"].(string)
	h.clk.Advance(time.Second)
	if code, out := h.json("POST", "/api/sessions/"+id+"/pause", map[string]any{}); code != 200 || out["status"] != "paused" {
		t.Fatalf("pause %d %v", code, out)
	}
	h.clk.Advance(30 * time.Second)
	_, status, _ := events(h, id, 0)
	if status != "paused" {
		t.Fatalf("status %s", status)
	}
	if code, _ := h.json("POST", "/api/sessions/"+id+"/pause", nil); code != 400 {
		t.Errorf("double pause: %d", code)
	}
	h.json("POST", "/api/sessions/"+id+"/resume", map[string]any{})
	h.clk.Advance(time.Second)
	evs, _, _ := events(h, id, 0)
	audioEvents := 0
	for _, e := range evs {
		if e["event"] == "audio" {
			audioEvents++
		}
	}
	if audioEvents != 2 {
		t.Errorf("a pause must freeze generation: %d audio events", audioEvents)
	}
	if code, out := h.json("POST", "/api/sessions/"+id+"/stop", map[string]any{}); code != 200 || out["status"] != "stopped" {
		t.Errorf("stop %d %v", code, out)
	}
	h.clk.Advance(100 * time.Second)
	if _, status, _ := events(h, id, 0); status != "stopped" {
		t.Errorf("stopped song moved on: %s", status)
	}
	// unknown song in a POST is 400, in a GET 404
	bad := strings.Repeat("0", 32)
	if code, _ := h.json("POST", "/api/sessions/"+bad+"/stop", nil); code != 400 {
		t.Errorf("POST unknown: %d", code)
	}
	if code, _ := h.json("GET", "/api/sessions/"+bad, nil); code != 404 {
		t.Errorf("GET unknown: %d", code)
	}
}

func TestQueue(t *testing.T) {
	h := newHarness(t, 1)
	a := h.create(map[string]any{"caption": "a", "duration": 2})
	b := h.create(map[string]any{"caption": "b", "duration": 2})
	if b["status"] != "queued" {
		t.Fatalf("second song: %v", b["status"])
	}
	h.clk.Advance(1500 * time.Millisecond) // a completes at 1 s
	if _, st, _ := events(h, a["id"].(string), 0); st != "complete" {
		t.Errorf("a: %s", st)
	}
	_, st, _ := events(h, b["id"].(string), 0)
	if st != "running" {
		t.Errorf("b should have started: %s", st)
	}
	_, info := h.json("GET", "/api/info", nil)
	if info["busy"] != true {
		t.Errorf("info %v", info)
	}
}

func TestBatch(t *testing.T) {
	h := newHarness(t, 1)
	obj := h.create(map[string]any{"caption": "x", "seed": 10, "batch": 3})
	ids := obj["batch"].([]any)
	if len(ids) != 3 {
		t.Fatalf("batch %v", ids)
	}
	_, second := h.json("GET", "/api/sessions/"+ids[1].(string), nil)
	if second["status"] != "queued" || second["options"].(map[string]any)["seed"] != 11.0 {
		t.Errorf("second %v", second)
	}
}

func TestPCM(t *testing.T) {
	h := newHarness(t, 1)
	id := h.create(map[string]any{"caption": "x", "duration": 6})["id"].(string)
	h.clk.Advance(time.Second) // 96000 frames available
	rec := h.do("GET", "/api/sessions/"+id+"/pcm?start=1000&end=1100", nil, nil)
	if rec.Code != 200 || rec.Body.Len() != 100*8 {
		t.Fatalf("pcm: %d len %d", rec.Code, rec.Body.Len())
	}
	if rec.Header().Get("Content-Length") != "800" {
		t.Errorf("content-length %q", rec.Header().Get("Content-Length"))
	}
	for k := int64(0); k < 100; k++ {
		wl, wr := Sample(1000 + k)
		gl := math.Float32frombits(binary.LittleEndian.Uint32(rec.Body.Bytes()[k*8:]))
		gr := math.Float32frombits(binary.LittleEndian.Uint32(rec.Body.Bytes()[k*8+4:]))
		if gl != wl || gr != wr {
			t.Fatalf("frame %d: %v,%v want %v,%v", k, gl, gr, wl, wr)
		}
	}
	for _, q := range []string{"start=0&end=96001", "start=0&end=3000000", "start=2000000&end=2000010"} {
		if rec := h.do("GET", "/api/sessions/"+id+"/pcm?"+q, nil, nil); rec.Code != 404 || !strings.Contains(rec.Body.String(), "unknown session or range") {
			t.Errorf("%s: %d %s", q, rec.Code, rec.Body)
		}
	}
	for _, q := range []string{"", "start=a&end=2", "start=5&end=5", "start=-1&end=5"} {
		if rec := h.do("GET", "/api/sessions/"+id+"/pcm?"+q, nil, nil); rec.Code != 400 {
			t.Errorf("%q: %d", q, rec.Code)
		}
	}
}

func TestPCMCap(t *testing.T) {
	h := newHarness(t, 1000)
	id := h.create(map[string]any{"caption": "x", "duration": 100})["id"].(string)
	h.clk.Advance(time.Second)
	if rec := h.do("GET", fmt.Sprintf("/api/sessions/%s/pcm?start=0&end=%d", id, MaxPCMFrames), nil, nil); rec.Code != 200 || rec.Body.Len() != MaxPCMFrames*8 {
		t.Errorf("exactly the cap: %d len %d", rec.Code, rec.Body.Len())
	}
	if rec := h.do("GET", fmt.Sprintf("/api/sessions/%s/pcm?start=0&end=%d", id, MaxPCMFrames+1), nil, nil); rec.Code != 404 {
		t.Errorf("over the cap: %d", rec.Code)
	}
}

func TestWAVAndOtherAudio(t *testing.T) {
	h := newHarness(t, 1)
	id := h.create(map[string]any{"caption": "x", "duration": 4})["id"].(string)
	h.clk.Advance(500 * time.Millisecond) // nothing yet
	if rec := h.do("GET", "/api/sessions/"+id+"/wav", nil, nil); rec.Code != 400 {
		t.Errorf("no audio: %d", rec.Code)
	}
	h.clk.Advance(5 * time.Second)
	rec := h.do("GET", "/api/sessions/"+id+"/wav", nil, nil)
	b := rec.Body.Bytes()
	if rec.Code != 200 || len(b) != 44+4*SampleRate*4 {
		t.Fatalf("wav: %d len %d", rec.Code, len(b))
	}
	if string(b[0:4]) != "RIFF" || string(b[8:12]) != "WAVE" || string(b[12:16]) != "fmt " || string(b[36:40]) != "data" {
		t.Errorf("header %q", b[:44])
	}
	if binary.LittleEndian.Uint32(b[4:]) != uint32(len(b)-8) || binary.LittleEndian.Uint32(b[40:]) != uint32(len(b)-44) {
		t.Error("sizes in header")
	}
	if binary.LittleEndian.Uint16(b[22:]) != 2 || binary.LittleEndian.Uint32(b[24:]) != SampleRate || binary.LittleEndian.Uint16(b[34:]) != 16 {
		t.Error("format fields")
	}
	if rec := h.do("GET", "/api/sessions/"+id+"/flac", nil, nil); rec.Code != 501 || !strings.Contains(rec.Body.String(), "mock: not implemented") {
		t.Errorf("flac: %d %s", rec.Code, rec.Body)
	}
	rec = h.do("GET", "/api/sessions/"+id+"/cover", nil, nil)
	if rec.Code != 200 || !bytes.HasPrefix(rec.Body.Bytes(), []byte("\x89PNG")) {
		t.Errorf("cover: %d", rec.Code)
	}
}

func TestMP3(t *testing.T) {
	h := newHarness(t, 1)
	id := h.create(map[string]any{"caption": "x", "duration": 4})["id"].(string)
	h.clk.Advance(500 * time.Millisecond) // nothing yet
	if rec := h.do("GET", "/api/sessions/"+id+"/mp3", nil, nil); rec.Code != 400 {
		t.Errorf("no audio: %d", rec.Code)
	}
	if rec := h.do("GET", "/api/sessions/"+strings.Repeat("0", 32)+"/mp3", nil, nil); rec.Code != 404 {
		t.Errorf("unknown song: %d", rec.Code)
	}
	h.clk.Advance(5 * time.Second)
	rec := h.do("GET", "/api/sessions/"+id+"/mp3", nil, nil)
	b := rec.Body.Bytes()
	frames := int64(4 * SampleRate)
	nFrames := (frames + 1151) / 1152 // 167 frames of 1152 samples
	want := 10 + nFrames*960
	if rec.Code != 200 || int64(len(b)) != want {
		t.Fatalf("mp3: %d len %d want %d", rec.Code, len(b), want)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "audio/mpeg" {
		t.Errorf("content type %q", ct)
	}
	if cl := rec.Header().Get("Content-Length"); cl != fmt.Sprint(want) {
		t.Errorf("content length %q", cl)
	}
	if string(b[0:3]) != "ID3" {
		t.Errorf("id3 %q", b[:10])
	}
	// every frame starts with the MPEG-1 Layer III header: 320 kbps, 48 kHz
	for i := int64(0); i < nFrames; i++ {
		off := 10 + i*960
		if !bytes.Equal(b[off:off+4], []byte{0xFF, 0xFB, 0xE4, 0x00}) {
			t.Fatalf("frame %d header % x", i, b[off:off+4])
		}
	}
	// the same song asked again is the same bytes
	if again := h.do("GET", "/api/sessions/"+id+"/mp3", nil, nil); !bytes.Equal(again.Body.Bytes(), b) {
		t.Error("not deterministic")
	}
}

func TestScoreSongRetake(t *testing.T) {
	h := newHarness(t, 1)
	id := h.create(map[string]any{"caption": "x", "duration": 2, "seed": 3})["id"].(string)
	if code, _ := h.json("POST", "/api/sessions/"+id+"/score", map[string]any{}); code != 400 {
		t.Errorf("score before complete: %d", code)
	}
	if code, _ := h.json("POST", "/api/sessions/"+id+"/retake", map[string]any{}); code != 400 {
		t.Errorf("retake while running: %d", code)
	}
	h.clk.Advance(2 * time.Second)
	code, sc := h.json("POST", "/api/sessions/"+id+"/score", map[string]any{})
	if code != 200 || !strings.HasPrefix(sc["abc"].(string), "X:1\n") || sc["source"] != "song" || sc["seconds"] != 2.0 {
		t.Errorf("score %d %v", code, sc)
	}
	code, row := h.json("POST", "/api/sessions/"+id+"/song", map[string]any{"title": "Evening", "rating": 1})
	if code != 200 || row["title"] != "Evening" || row["rating"] != 1.0 {
		t.Errorf("song %d %v", code, row)
	}
	if code, _ := h.json("POST", "/api/sessions/"+id+"/song", map[string]any{"rating": 5}); code != 400 {
		t.Errorf("bad rating: %d", code)
	}
	code, nw := h.json("POST", "/api/sessions/"+id+"/retake", map[string]any{"seed": 43})
	if code != 200 || nw["id"] == id || nw["options"].(map[string]any)["seed"] != 43.0 {
		t.Fatalf("retake %d %v", code, nw)
	}
	evs, _, _ := events(h, nw["id"].(string), 0)
	hasFork := false
	for _, e := range evs {
		if e["event"] == "fork" && e["source"] == id {
			hasFork = true
		}
	}
	if !hasFork {
		t.Errorf("fork event missing: %v", names(evs))
	}
}

func TestLibraryListAndUpload(t *testing.T) {
	h := newHarness(t, 1)
	for i := 0; i < 25; i++ {
		rec := h.do("POST", "/api/library/upload", bytes.Repeat([]byte{1}, 32000), map[string]string{"X-Filename": fmt.Sprintf("song%02d%%20x.flac", i)})
		if rec.Code != 200 {
			t.Fatalf("upload: %d %s", rec.Code, rec.Body)
		}
		var obj map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &obj)
		if i == 0 {
			song, _ := obj["song"].(map[string]any)
			opts, _ := obj["options"].(map[string]any)
			id, _ := obj["id"].(string)
			if !idRe.MatchString(id) || obj["status"] != "complete" || song["title"] != "song00 x" || opts["upload"] != "song00 x.flac" {
				t.Errorf("upload answer %v", obj)
			}
			if _, row := h.json("GET", "/api/sessions?q=song00", nil); row["sessions"].([]any)[0].(map[string]any)["seconds"] != 2.0 {
				t.Errorf("row %v", row)
			}
		}
		h.clk.Advance(time.Second)
	}
	code, page := h.json("GET", "/api/sessions", nil)
	if code != 200 || len(page["sessions"].([]any)) != 20 || page["more"] != true {
		t.Fatalf("page 1: %d len %d more %v", code, len(page["sessions"].([]any)), page["more"])
	}
	if first := page["sessions"].([]any)[0].(map[string]any); first["title"] != "song24 x" {
		t.Errorf("newest first: %v", first["title"])
	}
	_, page2 := h.json("GET", "/api/sessions?offset=20", nil)
	if len(page2["sessions"].([]any)) != 5 || page2["more"] != false {
		t.Errorf("page 2: %v", page2)
	}
	_, old := h.json("GET", "/api/sessions?sort=oldest", nil)
	if old["sessions"].([]any)[0].(map[string]any)["title"] != "song00 x" {
		t.Error("oldest first")
	}
	_, found := h.json("GET", "/api/sessions?q=SONG07", nil)
	if len(found["sessions"].([]any)) != 1 {
		t.Errorf("search: %v", found)
	}
	if code, _ := h.json("GET", "/api/sessions?sort=weird", nil); code != 400 {
		t.Errorf("bad sort: %d", code)
	}
	if rec := h.do("POST", "/api/library/upload", nil, nil); rec.Code != 400 {
		t.Errorf("empty upload: %d", rec.Code)
	}
	_, lib := h.json("GET", "/api/library", nil)
	if lib["workspaces"] == nil {
		t.Errorf("library %v", lib)
	}
	if rec := h.do("POST", "/api/library", []byte(`{"action":"delete_song"}`), nil); rec.Code != 501 {
		t.Errorf("POST /api/library: %d", rec.Code)
	}
}

func TestRecords(t *testing.T) {
	h := newHarness(t, 1)
	h.do("POST", "/api/shutdown", nil, map[string]string{"Authorization": "Bearer x"})
	if h.srv.CountPath("/api/shutdown") != 1 {
		t.Error("shutdown not recorded")
	}
	r := h.srv.Records()
	if len(r) != 1 || r[0].Authorization != "Bearer x" || r[0].Status != 202 {
		t.Errorf("records %+v", r)
	}
}

// ---- scores, stages, audio.cpp ----

func createCode(h *harness, body map[string]any) (int, map[string]any) {
	return h.json("POST", "/api/sessions", body)
}

func TestScoreValidation(t *testing.T) {
	h := newHarness(t, 1)
	bad := []map[string]any{
		{"score": ""},
		{"score": "   \n"},
		{"score": 5},
		{"score": true},
		{"score": []any{"X:1"}},
		{"score": "X:1\nK:C\nC|", "score_semitones": 13},
		{"score": "X:1\nK:C\nC|", "score_semitones": -13},
		{"score": "X:1\nK:C\nC|", "score_semitones": 1.5},
		{"score": "X:1\nK:C\nC|", "score_semitones": "5"},
		{"score": "X:1\nK:C\nC|", "score_octaves": 3},
		{"score": "X:1\nK:C\nC|", "score_octaves": -3},
	}
	for _, b := range bad {
		b["caption"] = "x"
		if code, out := createCode(h, b); code != 400 {
			t.Errorf("%v: %d %v, want 400", b, code, out)
		}
	}
	good := []map[string]any{
		{"score": "X:1\nK:C\nC|", "score_semitones": 12, "score_octaves": 2},
		{"score": "X:1\nK:C\nC|", "score_semitones": -12, "score_octaves": -2},
		{"score": nil},
		{"caption": "x", "score_semitones": 0},
	}
	for _, g := range good {
		g["caption"] = "x"
		g["duration"] = 2
		if code, out := createCode(h, g); code != 200 {
			t.Errorf("%v: %d %v, want 200", g, code, out)
		}
	}
}

func metadataOf(t *testing.T, evs []map[string]any) map[string]any {
	for _, e := range evs {
		if e["event"] == "metadata" {
			return e["metadata"].(map[string]any)
		}
	}
	t.Fatalf("no metadata event in %v", names(evs))
	return nil
}

func TestScoreMetadataAndRoundTrip(t *testing.T) {
	cases := []struct {
		score   string
		bpm     float64
		key     string
		timesig float64
	}{
		{"X:1\nM:3/4\nL:1/8\nQ:1/4=96\nK:Am\nA|", 96, "A minor", 3},
		{"X:1\nM:C\nQ:140\nK:C\nC|", 140, "C major", 4},
		{"X:1\nM:6/8\nQ: 1/8 = 180\nK:F#m\nC|", 180, "F# minor", 6},
		{"X:1\nK:Bb\nC|", 120, "Bb major", 4},
		{"X:1\nK:D minor\nC|", 120, "D minor", 4},
		{"just notes CDEF|", 120, "C major", 4},
	}
	for _, c := range cases {
		h := newHarness(t, 1)
		obj := h.create(map[string]any{"caption": "x", "duration": 2, "score": c.score, "abc": true})
		id := obj["id"].(string)
		if obj["options"].(map[string]any)["score"] != c.score {
			t.Errorf("options.score not kept: %v", obj["options"])
		}
		h.clk.Advance(3 * time.Second)
		evs, status, _ := events(h, id, 0)
		if status != "complete" {
			t.Fatalf("status %s", status)
		}
		md := metadataOf(t, evs)
		if md["bpm"] != c.bpm || md["keyscale"] != c.key || md["timesignature"] != c.timesig {
			t.Errorf("%q: metadata %v, want bpm=%v key=%s ts=%v", c.score, md, c.bpm, c.key, c.timesig)
		}
		for _, n := range names(evs) {
			if n == "abc" || n == "abc_final" {
				t.Errorf("a song with a score must not emit %s", n)
			}
		}
		code, sc := h.json("POST", "/api/sessions/"+id+"/score", map[string]any{})
		if code != 200 || sc["abc"] != c.score || sc["source"] != "song" || sc["seconds"] != 2.0 {
			t.Errorf("score round trip: %d %v", code, sc)
		}
	}
}

func TestABCEventsOnlyWithoutScore(t *testing.T) {
	count := func(evs []map[string]any, name string) (n int) {
		for _, e := range evs {
			if e["event"] == name {
				n++
			}
		}
		return
	}
	h := newHarness(t, 1)
	id := h.create(map[string]any{"caption": "x", "duration": 2, "abc": true})["id"].(string)
	h.clk.Advance(3 * time.Second)
	evs, _, _ := events(h, id, 0)
	if count(evs, "abc") != 1 || count(evs, "abc_final") != 1 {
		t.Fatalf("abc:true -> %v", names(evs))
	}
	var partial, final string
	for _, e := range evs {
		switch e["event"] {
		case "abc":
			partial = e["text"].(string)
		case "abc_final":
			final = e["text"].(string)
		}
	}
	if !strings.HasPrefix(final, "X:1\n") || !strings.HasPrefix(final, strings.TrimSuffix(partial, "|")) || partial == final {
		t.Errorf("partial %q final %q", partial, final)
	}
	code, sc := h.json("POST", "/api/sessions/"+id+"/score", map[string]any{})
	if code != 200 || sc["abc"] != final {
		t.Errorf("score without a score keeps the fixed bar: %d %v", code, sc)
	}

	for _, body := range []map[string]any{
		{"caption": "x", "duration": 2},
		{"caption": "x", "duration": 2, "abc": false},
	} {
		h := newHarness(t, 1)
		id := h.create(body)["id"].(string)
		h.clk.Advance(3 * time.Second)
		evs, _, _ := events(h, id, 0)
		if count(evs, "abc")+count(evs, "abc_final") != 0 {
			t.Errorf("%v: unexpected abc events %v", body, names(evs))
		}
	}
}

func TestStageAndDitEvents(t *testing.T) {
	h := newHarness(t, 1)
	id := h.create(map[string]any{"caption": "x", "duration": 6})["id"].(string)
	h.clk.Advance(7 * time.Second)
	evs, _, _ := events(h, id, 0)
	var stages []string
	var dits []map[string]any
	lastAt := -1.0
	for _, e := range evs {
		switch e["event"] {
		case "stage_end":
			stages = append(stages, e["stage"].(string))
			if e["reason"] == nil || e["seconds"] == nil || e["tokens"] == nil {
				t.Errorf("stage_end fields: %v", e)
			}
		case "dit":
			dits = append(dits, e)
		}
		if el := e["elapsed"].(float64); el < lastAt {
			t.Errorf("events out of order at seq %v", e["seq"])
		} else {
			lastAt = el
		}
	}
	if fmt.Sprint(stages) != "[plan music]" {
		t.Errorf("stage_end %v", stages)
	}
	if len(dits) != 3 {
		t.Fatalf("dit events = %d, want 3", len(dits))
	}
	// frames: 25 per second, 2 s windows
	if dits[0]["start"] != 0.0 || dits[0]["end"] != 50.0 || dits[2]["end"] != 150.0 || dits[1]["seconds"] == nil {
		t.Errorf("dit %v", dits)
	}
	// stage_end music comes before the first dit, and each dit before its audio.
	order := " " + strings.Join(names(evs), " ") + " "
	want := " status metadata lm_progress stage_end lm_progress stage_end dit audio first_pcm dit audio dit audio status "
	if order != want {
		t.Errorf("order %q, want %q", order, want)
	}
}

func TestProgressShape(t *testing.T) {
	h := newHarness(t, 1)
	id := h.create(map[string]any{"caption": "x", "duration": 6})["id"].(string)
	at := func(sec float64) any {
		h.clk.Advance(time.Duration(sec * float64(time.Second)))
		_, _, raw := events(h, id, 0)
		return raw["progress"]
	}
	check := func(label string, v any, stage string) {
		t.Helper()
		m, ok := v.(map[string]any)
		if !ok {
			t.Fatalf("%s: progress = %v, want a %s object", label, v, stage)
		}
		cur, total := m["current"].(float64), m["total"].(float64)
		if m["stage"] != stage || total < 1 || cur < 0 || cur > total {
			t.Errorf("%s: %v", label, m)
		}
		if len(m) != 3 {
			t.Errorf("%s: extra keys %v", label, m)
		}
	}
	if p := at(0.05); p != nil { // 0.05: plan
		t.Errorf("plan: %v", p)
	}
	check("music", at(0.2), "music") // 0.25
	if p := at(0.2); p != nil {      // 0.45 is already the first window (0.4-0.9)
		check("first_window", p, "first_window")
	} else {
		t.Error("0.45 s should be inside the first window")
	}
	if p := at(0.6); p != nil { // 1.05: between window 1 and 2
		t.Errorf("between windows: %v", p)
	}
	check("dit", at(0.6), "dit") // 1.65
	h.clk.Advance(10 * time.Second)
	_, status, raw := events(h, id, 0)
	if status != "complete" || raw["progress"] != nil {
		t.Errorf("after completion: %s %v", status, raw["progress"])
	}
	if _, has := raw["progress"]; !has {
		t.Error("progress key must be present (null) with progress=1")
	}
	// without progress=1 the key is absent
	_, plain := h.json("GET", "/api/sessions/"+id+"/events?since=0", nil)
	if _, has := plain["progress"]; has {
		t.Error("progress key without progress=1")
	}
}

func TestAudioCPPEngine(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)}
	mk := func(o Options) *harness {
		o.Clock = clk.Now
		o.Speed = 1
		srv := New(o)
		return &harness{t: t, srv: srv, clk: clk, h: srv.Handler()}
	}

	// native: the keys are absent
	h := mk(Options{})
	_, info := h.json("GET", "/api/info", nil)
	for _, k := range []string{"audiocpp", "audio_kind", "audiocpp_fields"} {
		if _, has := info[k]; has {
			t.Errorf("native info has %s", k)
		}
	}
	if code, _ := createCode(h, map[string]any{"caption": "x", "score": "X:1\nK:C\nC|"}); code != 200 {
		t.Errorf("native with score: %d", code)
	}

	// audio.cpp: keys present, score refused, everything else works
	h = mk(Options{AudioCPP: "ace-step-gguf"})
	_, info = h.json("GET", "/api/info", nil)
	f, isMap := info["audiocpp_fields"].(map[string]any)
	if info["audiocpp"] != "ace-step-gguf" || info["audio_kind"] != "music" || !isMap || len(f) != 0 {
		t.Errorf("audiocpp info: %v", info)
	}
	code, out := createCode(h, map[string]any{"caption": "x", "score": "X:1\nK:C\nC|"})
	if code != 400 || out["error"] != "mock: this engine does not follow scores" {
		t.Errorf("audiocpp + score: %d %v", code, out)
	}
	if code, out := createCode(h, map[string]any{"caption": "x", "score": ""}); code != 400 {
		t.Errorf("empty score: %d %v", code, out)
	}
	if code, out := createCode(h, map[string]any{"caption": "x", "duration": 2}); code != 200 {
		t.Errorf("audiocpp without score: %d %v", code, out)
	}
	if n := len(h.srv.sessions); n != 1 {
		t.Errorf("the refused request must not create a song: %d sessions", n)
	}

	// audio_kind other than music
	h = mk(Options{AudioCPP: "tts", AudioKind: "speech"})
	_, info = h.json("GET", "/api/info", nil)
	if info["audio_kind"] != "speech" || info["audiocpp"] != "tts" {
		t.Errorf("speech info: %v", info)
	}
}

func TestABCMetaUnits(t *testing.T) {
	cases := map[string]string{
		"C": "C major", "Am": "A minor", "G": "G major", "Ebmaj": "E" + "b major",
		"F#min": "F# minor", "Bbm": "Bb minor", "": "", "x": "", "H": "",
	}
	for in, want := range cases {
		if got := parseKey(in); got != want {
			t.Errorf("parseKey(%q) = %q, want %q", in, got, want)
		}
	}
}

// The three not-ready states answer like the real service: warming and failed
// are 503 (failed with its own message), cold is 400.
func TestReadinessStatusesMatchTheRealService(t *testing.T) {
	cases := []struct {
		state string
		code  int
		text  string
	}{
		{"warming", 503, "warming up"},
		{"failed", 503, "warmup failed"},
		{"cold", 400, "Load the resident models"},
	}
	for _, c := range cases {
		h := newHarness(t, 1)
		h.srv.SetReadiness(c.state)
		code, out := h.json("POST", "/api/sessions", map[string]any{"caption": "x"})
		if code != c.code || !strings.Contains(fmt.Sprint(out), c.text) {
			t.Errorf("%s: %d %v", c.state, code, out)
		}
		_, info := h.json("GET", "/api/info", nil)
		if info["readiness"] != c.state {
			t.Errorf("%s: info %v", c.state, info["readiness"])
		}
	}
}

func uploadSong(t *testing.T, h *harness, bytesLen int) string {
	t.Helper()
	rec := h.do("POST", "/api/library/upload", bytes.Repeat([]byte{1}, bytesLen), map[string]string{"X-Filename": "my%20song.wav"})
	if rec.Code != 200 {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body)
	}
	var obj map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &obj)
	return obj["id"].(string)
}

func newSheetSage2Harness(t *testing.T, state string) *harness {
	clk := &fakeClock{t: time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)}
	srv := New(Options{Speed: 1000, Clock: clk.Now, SheetSage2: state})
	return &harness{t: t, srv: srv, clk: clk, h: srv.Handler()}
}

func TestCoverStatus(t *testing.T) {
	for _, c := range []struct {
		state string
		ready bool
	}{{"", false}, {SheetSage2Missing, false}, {SheetSage2Ready, true}, {SheetSage2Fail, true}} {
		h := newSheetSage2Harness(t, c.state)
		code, out := h.json("GET", "/api/cover", nil)
		if code != 200 || out["ready"] != c.ready {
			t.Errorf("%q: %d %v", c.state, code, out)
		}
		if c.ready && (out["device"] != "cpu" || out["folder"] == nil) {
			t.Errorf("%q: %v", c.state, out)
		}
		if !c.ready && out["folder"] != nil {
			t.Errorf("%q: folder must be null: %v", c.state, out)
		}
	}
}

func TestScoreOfUploadMissing(t *testing.T) {
	h := newSheetSage2Harness(t, "")
	id := uploadSong(t, h, 64000)
	rec := h.do("POST", "/api/sessions/"+id+"/score", nil, nil)
	if rec.Code != 409 || rec.Body.String() != "{\"error\":\"Install SheetSage2 first\",\"install\":true}\n" {
		t.Errorf("missing: %d %s", rec.Code, rec.Body)
	}
	// A generated song still answers its own score without SheetSage2.
	gen := h.create(map[string]any{"caption": "x", "duration": 1})["id"].(string)
	h.clk.Advance(time.Second)
	if code, sc := h.json("POST", "/api/sessions/"+gen+"/score", map[string]any{}); code != 200 || sc["source"] != "song" {
		t.Errorf("generated: %d %v", code, sc)
	}
}

func TestScoreOfUploadFail(t *testing.T) {
	h := newSheetSage2Harness(t, SheetSage2Fail)
	id := uploadSong(t, h, 64000)
	code, out := h.json("POST", "/api/sessions/"+id+"/score", map[string]any{})
	if code != 400 || out["error"] != "SheetSage2 wrote no score: no ABC" || out["install"] != nil {
		t.Errorf("fail: %d %v", code, out)
	}
}

func TestScoreOfUploadReady(t *testing.T) {
	h := newSheetSage2Harness(t, SheetSage2Ready)
	id := uploadSong(t, h, 64000) // 4 s
	start := time.Now()
	code, sc := h.json("POST", "/api/sessions/"+id+"/score", map[string]any{})
	if code != 200 || sc["source"] != "sheetsage2" || sc["seconds"] != 4.0 || sc["transcribe_seconds"] != 2.0 {
		t.Fatalf("first: %d %v", code, sc)
	}
	abc, _ := sc["abc"].(string)
	if !strings.HasPrefix(abc, "X:1\n") || !strings.Contains(abc, "K:G") || !strings.Contains(abc, "V:2") || !strings.Contains(abc, "\"C\"") || strings.HasSuffix(abc, "\n") {
		t.Errorf("abc %q", abc)
	}
	if time.Since(start) < time.Millisecond {
		t.Error("the transcription did not wait")
	}
	evs, _, _ := events(h, id, 0)
	var sawABC, sawEnd bool
	for _, e := range evs {
		if e["event"] == "abc" && strings.TrimSpace(e["text"].(string)) == abc {
			sawABC = true
		}
		if e["event"] == "stage_end" && e["stage"] == "abc" && e["reason"] == "transcribed" {
			sawEnd = true
		}
	}
	if !sawABC || !sawEnd {
		t.Errorf("events %v", names(evs))
	}
	code, again := h.json("POST", "/api/sessions/"+id+"/score", map[string]any{})
	if code != 200 || again["source"] != "song" || again["abc"] != abc || again["transcribe_seconds"] != nil {
		t.Errorf("second: %d %v", code, again)
	}
}

func TestScoreOfUploadCancelledSavesNothing(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)}
	srv := New(Options{Speed: 0.001, Clock: clk.Now, SheetSage2: SheetSage2Ready}) // a very long wait
	h := &harness{t: t, srv: srv, clk: clk, h: srv.Handler()}
	id := uploadSong(t, h, 64000)
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest("POST", "http://127.0.0.1:23765/api/sessions/"+id+"/score", nil).WithContext(ctx)
	done := make(chan struct{})
	go func() {
		h.h.ServeHTTP(httptest.NewRecorder(), req)
		close(done)
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the wait did not stop")
	}
	evs, _, _ := events(h, id, 0)
	for _, e := range evs {
		if e["event"] == "abc" {
			t.Error("a cancelled transcription saved a score")
		}
	}
}
