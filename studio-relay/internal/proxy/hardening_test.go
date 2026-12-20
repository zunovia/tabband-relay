package proxy

// Tests that watch the guards of the proxy: if one of them is taken out, one of
// these fails. Limits are tested at their exact edges.

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDefaultLimitsAreTheSpecifiedNumbers(t *testing.T) {
	if MaxJSONBody != 65536 {
		t.Errorf("MaxJSONBody = %d, want 65536 (64 KiB)", MaxJSONBody)
	}
	if MaxUploadBody != 314572800 {
		t.Errorf("MaxUploadBody = %d, want 314572800 (300 MB)", MaxUploadBody)
	}
	h := New(nil, Options{})
	if h.jsonLimit != 65536 || h.uploadLimit != 314572800 {
		t.Errorf("default limits in use: json %d, upload %d", h.jsonLimit, h.uploadLimit)
	}
	h = New(nil, Options{JSONLimit: 10, UploadLimit: 20})
	if h.jsonLimit != 10 || h.uploadLimit != 20 {
		t.Errorf("overrides not used: json %d, upload %d", h.jsonLimit, h.uploadLimit)
	}
}

// post sends n bytes; chunked hides the length so only the running count can stop it.
func post(t *testing.T, url string, n int, chunked bool) int {
	t.Helper()
	body := bytes.Repeat([]byte("a"), n)
	var rd io.Reader = bytes.NewReader(body)
	if chunked {
		rd = io.NopCloser(rd) // no known length: Transfer-Encoding: chunked
	}
	req, err := http.NewRequest("POST", url, rd)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST %d bytes (chunked=%v): %v", n, chunked, err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestJSONBodyEdges(t *testing.T) {
	var rec seen
	up := guardedUpstream(&rec, nil)
	defer up.Close()
	relay := newRelay(t, fixed(t, up), Options{})
	for _, chunked := range []bool{false, true} {
		if got := post(t, relay.URL+"/api/sessions", 65536, chunked); got != 200 {
			t.Errorf("exactly 64 KiB (chunked=%v): %d, want 200", chunked, got)
		}
		n := rec.count()
		if got := post(t, relay.URL+"/api/sessions", 65537, chunked); got != 413 {
			t.Errorf("64 KiB + 1 (chunked=%v): %d, want 413", chunked, got)
		}
		if rec.count() != n {
			t.Errorf("64 KiB + 1 (chunked=%v) reached the upstream", chunked)
		}
	}
	// /score has the same JSON limit
	if got := post(t, relay.URL+"/api/sessions/"+id32+"/score", 65537, false); got != 413 {
		t.Errorf("score 64 KiB + 1: %d", got)
	}
}

func TestUploadLimitWithSmallLimit(t *testing.T) {
	var rec seen
	up := guardedUpstream(&rec, nil)
	defer up.Close()
	relay := newRelay(t, fixed(t, up), Options{UploadLimit: 1000})
	url := relay.URL + "/api/library/upload"
	for _, chunked := range []bool{false, true} {
		if got := post(t, url, 1000, chunked); got != 200 {
			t.Errorf("exactly the limit (chunked=%v): %d, want 200", chunked, got)
		}
		_, body := rec.last()
		if len(body) != 1000 {
			t.Errorf("upstream got %d bytes, want 1000", len(body))
		}
		n := rec.count()
		if got := post(t, url, 1001, chunked); got != 413 {
			t.Errorf("limit + 1 (chunked=%v): %d, want 413", chunked, got)
		}
		if !chunked && rec.count() != n {
			t.Error("a declared oversize upload reached the upstream")
		}
		if chunked && rec.count() > n {
			if _, body := rec.last(); len(body) > 1000 {
				t.Errorf("upstream received %d bytes of an oversize chunked upload", len(body))
			}
		}
	}
}

func TestSetCookieNeverReturned(t *testing.T) {
	var rec seen
	up := guardedUpstream(&rec, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Set-Cookie", "session=abc; Path=/")
		w.Header().Add("Set-Cookie", "other=1")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	defer up.Close()
	relay := newRelay(t, fixed(t, up), Options{})
	resp, err := http.Get(relay.URL + "/api/info")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if v := resp.Header.Values("Set-Cookie"); len(v) != 0 {
		t.Errorf("Set-Cookie reached the phone: %v", v)
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Error("nosniff missing")
	}
}

func TestGetBodyIsNotForwarded(t *testing.T) {
	var rec seen
	up := guardedUpstream(&rec, nil)
	defer up.Close()
	relay := newRelay(t, fixed(t, up), Options{})
	req, _ := http.NewRequest("GET", relay.URL+"/api/info", strings.NewReader("secret-body-that-must-not-travel"))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	got, body := rec.last()
	if len(body) != 0 {
		t.Errorf("upstream got a GET body: %q", body)
	}
	if got.ContentLength > 0 {
		t.Errorf("upstream got Content-Length %d on a GET", got.ContentLength)
	}
}

func TestHostHeaderIsNumericLoopbackWhateverTheUpstreamIsCalled(t *testing.T) {
	for in, want := range map[string]string{
		"http://localhost:23765": "127.0.0.1:23765",
		"http://[::1]:5":         "127.0.0.1:5",
		"http://127.0.0.2:7":     "127.0.0.1:7",
		"http://127.0.0.1:9":     "127.0.0.1:9",
	} {
		u, err := url.Parse(in)
		if err != nil {
			t.Fatal(err)
		}
		if got := HostHeader(u); got != want {
			t.Errorf("HostHeader(%s) = %q, want %q", in, got, want)
		}
	}

	// through the proxy: the upstream guard refuses any Host that is not 127.0.0.1
	var rec seen
	up := guardedUpstream(&rec, nil)
	defer up.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(up.URL, "http://"))
	upstream, err := NewFixed("http://localhost:" + port)
	if err != nil {
		t.Fatal(err)
	}
	relay := newRelay(t, upstream, Options{})
	resp, err := http.Get(relay.URL + "/api/info")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: the upstream saw Host %q", resp.StatusCode, func() string { r, _ := rec.last(); return r.Host }())
	}
	if r, _ := rec.last(); r.Host != "127.0.0.1:"+port {
		t.Errorf("upstream Host = %q", r.Host)
	}
}

// A response with a known Content-Length is not collected either: the first
// part must arrive while the upstream is still writing.
func TestKnownLengthResponseIsStreamedToo(t *testing.T) {
	release := make(chan struct{})
	var once sync.Once
	closeRelease := func() { once.Do(func() { close(release) }) }
	var rec seen
	up := guardedUpstream(&rec, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/flac")
		w.Header().Set("Content-Length", "2000")
		_, _ = w.Write(bytes.Repeat([]byte{7}, 1000))
		w.(http.Flusher).Flush()
		<-release
		_, _ = w.Write(bytes.Repeat([]byte{8}, 1000))
	})
	defer up.Close()
	defer closeRelease()
	relay := newRelay(t, fixed(t, up), Options{})

	// the headers come with the first part: a relay that holds both back fails here
	client := &http.Client{Transport: &http.Transport{ResponseHeaderTimeout: 3 * time.Second, DisableKeepAlives: true}}
	resp, err := client.Get(relay.URL + "/api/sessions/" + id32 + "/flac")
	if err != nil {
		closeRelease()
		t.Fatalf("nothing arrived while the upstream was still writing (response is being buffered): %v", err)
	}
	defer resp.Body.Close()
	first := make([]byte, 1000)
	done := make(chan error, 1)
	go func() { _, err := io.ReadFull(resp.Body, first); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		closeRelease()
		t.Fatal("the first part was held back until the upstream finished (response is being buffered)")
	}
	closeRelease()
	rest, _ := io.ReadAll(resp.Body)
	if len(rest) != 1000 {
		t.Errorf("rest %d", len(rest))
	}
}

// The allow table is checked as a whole: every (method, path) in a large set of
// candidates is either in the expected list with the expected kind, or refused.
func TestAllowTableIsExactlyThis(t *testing.T) {
	sid := "/api/sessions/" + id32
	want := map[string]Kind{}
	for _, p := range []string{"/api/identity", "/api/info", "/api/sessions", "/api/library", "/api/cover", "/examples.json", sid,
		sid + "/events", sid + "/pcm", sid + "/cover"} {
		want["GET "+p] = KindRead
	}
	for _, f := range []string{"flac", "mp3", "wav"} {
		want["GET "+sid+"/"+f] = KindExport
	}
	want["POST /api/sessions"] = KindJSON
	for _, w := range []string{"pause", "resume", "stop", "retake", "song"} {
		want["POST "+sid+"/"+w] = KindJSON
	}
	want["POST "+sid+"/score"] = KindScore
	want["POST /api/library/upload"] = KindUpload
	if len(want) != 21 {
		t.Fatalf("the expected table has %d lines, want 21", len(want))
	}

	words := []string{"identity", "info", "sessions", "library", "cover", "upload", "settings", "shutdown", "events", "pcm", "flac",
		"mp3", "wav", "pause", "resume", "stop", "retake", "song", "score", "delete", "profile", "model", "prompts", "examples.json",
		"update", "desktop", "startup", "launch", "wake", "initialize", "history", "config", "latest", "download", "export", "list",
		"stream", "progress", "lyrics", "abc", "midi", "status", "debug", "logs", "admin", "keys", "token", "files", "open", "save"}
	bases := []string{"", "/api", "/api/sessions", sid, "/api/library", "/api/model", "/api/profile"}
	methods := []string{"GET", "POST", "PUT", "DELETE", "PATCH", "HEAD", "OPTIONS", "TRACE", "CONNECT"}

	seenWanted := map[string]bool{}
	check := func(method, p string) {
		u, err := url.Parse(p)
		if err != nil {
			t.Fatal(err)
		}
		kind, ok := Match(method, u)
		key := method + " " + p
		if w, listed := want[key]; listed {
			seenWanted[key] = true
			if !ok || kind != w {
				t.Errorf("%s: ok=%v kind=%v, want kind %v", key, ok, kind, w)
			}
			return
		}
		if ok {
			t.Errorf("%s is relayed but is not in the allow table", key)
		}
	}
	for _, m := range methods {
		for _, b := range bases {
			check(m, b)
			for _, w := range words {
				check(m, b+"/"+w)
				check(m, b+"/"+w+"/"+w)
			}
		}
	}
	for k := range want {
		if !seenWanted[k] {
			t.Errorf("candidate set never visited %s", k)
		}
	}
}

type countingReader struct {
	n    int64
	read int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	if c.n <= 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > c.n {
		p = p[:c.n]
	}
	c.n -= int64(len(p))
	c.read += int64(len(p))
	return len(p), nil
}

// A body whose declared length is over the limit is refused without reading it.
func TestDeclaredOversizeBodyIsNotRead(t *testing.T) {
	var rec seen
	up := guardedUpstream(&rec, nil)
	defer up.Close()
	h := New(fixed(t, up), Options{JSONLimit: 1000, UploadLimit: 5000})
	for _, c := range []struct {
		path string
		size int64
	}{{"/api/sessions", 1001}, {"/api/sessions/" + id32 + "/score", 5000}, {"/api/library/upload", 5001}} {
		body := &countingReader{n: c.size}
		req := httptest.NewRequest("POST", c.path, io.NopCloser(body))
		req.ContentLength = c.size
		rw := httptest.NewRecorder()
		h.ServeHTTP(rw, req)
		if rw.Code != 413 {
			t.Errorf("%s with %d declared bytes: %d, want 413", c.path, c.size, rw.Code)
		}
		if body.read != 0 {
			t.Errorf("%s: %d bytes were read although the declared length is over the limit", c.path, body.read)
		}
	}
	if rec.count() != 0 {
		t.Error("an oversized request reached the upstream")
	}
}
