package proxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const id32 = "0123456789abcdef0123456789abcdef"

func TestMatchTable(t *testing.T) {
	type c struct {
		method, target string
		want           bool
	}
	cases := []c{
		// allowed reads
		{"GET", "/api/identity", true},
		{"GET", "/api/info", true},
		{"GET", "/api/sessions", true},
		{"GET", "/api/sessions?q=jazz&offset=20", true},
		{"GET", "/api/sessions/" + id32, true},
		{"GET", "/api/sessions/" + id32 + "/events?since=3&progress=1", true},
		{"GET", "/api/sessions/" + id32 + "/pcm?start=0&end=10", true},
		{"GET", "/api/sessions/" + id32 + "/flac", true},
		{"GET", "/api/sessions/" + id32 + "/mp3", true},
		{"GET", "/api/sessions/" + id32 + "/wav", true},
		{"GET", "/api/sessions/" + id32 + "/cover", true},
		{"GET", "/api/library", true},
		{"GET", "/api/cover", true},
		{"GET", "/examples.json", true},
		// allowed changes
		{"POST", "/api/sessions", true},
		{"POST", "/api/sessions/" + id32 + "/pause", true},
		{"POST", "/api/sessions/" + id32 + "/resume", true},
		{"POST", "/api/sessions/" + id32 + "/stop", true},
		{"POST", "/api/sessions/" + id32 + "/retake", true},
		{"POST", "/api/sessions/" + id32 + "/score", true},
		{"POST", "/api/sessions/" + id32 + "/song", true},
		{"POST", "/api/library/upload", true},
		// never relayed
		{"POST", "/api/shutdown", false},
		{"GET", "/api/shutdown", false},
		{"GET", "/api/settings", false},
		{"POST", "/api/settings", false},
		{"POST", "/api/model/wake", false},
		{"POST", "/api/model/initialize", false},
		{"GET", "/api/update", false},
		{"POST", "/api/update", false},
		{"GET", "/api/profile", false},
		{"POST", "/api/profile/stop", false},
		{"GET", "/api/profile/history", false},
		{"GET", "/api/desktop", false},
		{"GET", "/api/prompts", false},
		{"POST", "/api/prompts", false},
		{"GET", "/api/startup", false},
		{"GET", "/api/launch", false},
		{"POST", "/api/library", false},
		{"POST", "/api/sessions/" + id32 + "/cover", false},
		{"GET", "/", false},
		{"GET", "/index.html", false},
		{"GET", "", false},
		// wrong method
		{"DELETE", "/api/sessions/" + id32, false},
		{"PUT", "/api/sessions", false},
		{"HEAD", "/api/info", false},
		{"OPTIONS", "/api/info", false},
		{"POST", "/api/info", false},
		{"GET", "/api/library/upload", false},
		{"GET", "/api/sessions/" + id32 + "/stop", false},
		{"POST", "/api/sessions/" + id32 + "/pcm", false},
		// bad ids
		{"GET", "/api/sessions/" + strings.ToUpper(id32), false},
		{"GET", "/api/sessions/" + id32[:31], false},
		{"GET", "/api/sessions/" + id32 + "0", false},
		{"GET", "/api/sessions/" + "g" + id32[1:], false},
		{"GET", "/api/sessions/latest", false},
		// path tricks
		{"GET", "/api/sessions/../shutdown", false},
		{"POST", "/api/sessions/../shutdown", false},
		{"GET", "/api/sessions/" + id32 + "/../" + id32, false},
		{"GET", "/api/%2e%2e/api/info", false},
		{"POST", "/api/sessions/%2e%2e/shutdown", false},
		{"POST", "/api/sessions/%2E%2E/shutdown", false},
		{"GET", "/api/sessions/" + id32 + "%2Fcover", false},
		{"GET", "/api/sessions/" + id32 + "%2fevents", false},
		{"GET", "/api/%69nfo", false},
		{"GET", "/api//info", false},
		{"GET", "//api/info", false},
		{"GET", "/api/sessions//" + id32, false},
		{"GET", "/api/./info", false},
		{"GET", "/api/info/", false},
		{"GET", "/api/sessions/", false},
		{"GET", "/api/sessions/" + id32 + "/", false},
		{"GET", "/api/sessions/" + id32 + "/events/", false},
		{"GET", "/examples.json/", false},
		{"GET", "/API/info", false},
		{"GET", "/api/info%00", false},
		{"GET", "/api/info;x", false},
		{"GET", "/api/info%5c..%5cshutdown", false},
	}
	for _, c := range cases {
		u, err := url.ParseRequestURI(c.target)
		if err != nil {
			if c.want {
				t.Errorf("%s %s: unparsable but expected allowed", c.method, c.target)
			}
			continue // an unparsable target never reaches the proxy
		}
		if _, got := Match(c.method, u); got != c.want {
			t.Errorf("Match(%s %q) = %v, want %v (Path=%q RawPath=%q)", c.method, c.target, got, c.want, u.Path, u.RawPath)
		}
	}
}

func TestKinds(t *testing.T) {
	for target, want := range map[string]Kind{
		"/api/info": KindRead, "/api/sessions": KindJSON,
		"/api/sessions/" + id32 + "/score": KindScore, "/api/library/upload": KindUpload,
		"/api/sessions/" + id32 + "/mp3": KindExport, "/api/sessions/" + id32 + "/wav": KindExport,
		"/api/sessions/" + id32 + "/flac": KindExport, "/api/sessions/" + id32 + "/pcm": KindRead,
	} {
		method := "GET"
		if want != KindRead && want != KindExport {
			method = "POST"
		}
		u, _ := url.Parse(target)
		if k, ok := Match(method, u); !ok || k != want {
			t.Errorf("%s: kind %v ok %v, want %v", target, k, ok, want)
		}
	}
}

// ---- helpers ----

type seen struct {
	mu   sync.Mutex
	reqs []*http.Request
	body [][]byte
}

func (s *seen) add(r *http.Request, b []byte) {
	s.mu.Lock()
	s.reqs = append(s.reqs, r)
	s.body = append(s.body, b)
	s.mu.Unlock()
}
func (s *seen) count() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.reqs) }
func (s *seen) last() (*http.Request, []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reqs[len(s.reqs)-1], s.body[len(s.body)-1]
}

// guardedUpstream mimics the ACE Music guard: loopback Host only, no cross-site Origin.
func guardedUpstream(rec *seen, inner http.HandlerFunc) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		rec.add(r, body)
		host, _, _ := net.SplitHostPort(r.Host)
		if host != "127.0.0.1" {
			w.WriteHeader(403)
			_, _ = w.Write([]byte(`{"error":"Host not allowed"}`))
			return
		}
		if inner != nil {
			inner(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
}

func newRelay(t *testing.T, up *Upstream, o Options) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(New(up, o))
	t.Cleanup(srv.Close)
	return srv
}

func fixed(t *testing.T, s *httptest.Server) *Upstream {
	t.Helper()
	up, err := NewFixed(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	return up
}

func errCode(t *testing.T, resp *http.Response) string {
	t.Helper()
	var b struct{ Error, Code string }
	_ = json.NewDecoder(resp.Body).Decode(&b)
	resp.Body.Close()
	return b.Code
}

// ---- tests ----

func TestHostRewriteAndHeaderStripping(t *testing.T) {
	var rec seen
	up := guardedUpstream(&rec, nil)
	defer up.Close()
	relay := newRelay(t, fixed(t, up), Options{})

	req, _ := http.NewRequest("POST", relay.URL+"/api/sessions", strings.NewReader(`{"caption":"x"}`))
	req.Host = "192.168.1.5:23800" // what a phone sends to the relay
	req.Header.Set("Origin", "https://evil.example")
	req.Header.Set("Authorization", "Bearer secret-token")
	req.Header.Set("Cookie", "a=b")
	req.Header.Set("Forwarded", "for=1.2.3.4")
	req.Header.Set("X-Forwarded-For", "1.2.3.4")
	req.Header.Set("X-Forwarded-Host", "evil.example")
	req.Header.Set("X-Real-Ip", "1.2.3.4")
	req.Header.Set("Referer", "https://evil.example/")
	req.Header.Set("Proxy-Authorization", "x")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Filename", "keep.flac")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s (the upstream guard saw a wrong Host?)", resp.StatusCode, b)
	}
	got, body := rec.last()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(up.URL, "http://"))
	if got.Host != "127.0.0.1:"+port {
		t.Errorf("upstream Host = %q, want 127.0.0.1:%s", got.Host, port)
	}
	for _, h := range []string{"Origin", "Authorization", "Cookie", "Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Real-Ip", "Referer", "Proxy-Authorization"} {
		if v := got.Header.Get(h); v != "" {
			t.Errorf("header %s reached the upstream: %q", h, v)
		}
	}
	if got.Header.Get("Content-Type") != "application/json" || got.Header.Get("X-Filename") != "keep.flac" {
		t.Error("needed headers were dropped")
	}
	if string(body) != `{"caption":"x"}` {
		t.Errorf("body %q", body)
	}
}

func TestQueryAndPathReachUpstream(t *testing.T) {
	var rec seen
	up := guardedUpstream(&rec, nil)
	defer up.Close()
	relay := newRelay(t, fixed(t, up), Options{})
	resp, err := http.Get(relay.URL + "/api/sessions/" + id32 + "/events?since=3&progress=1")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	got, _ := rec.last()
	if got.URL.Path != "/api/sessions/"+id32+"/events" || got.URL.RawQuery != "since=3&progress=1" {
		t.Errorf("upstream saw %s?%s", got.URL.Path, got.URL.RawQuery)
	}
}

func TestDisallowedNeverReachUpstream(t *testing.T) {
	var rec seen
	up := guardedUpstream(&rec, nil)
	defer up.Close()
	relay := newRelay(t, fixed(t, up), Options{})
	for _, c := range [][2]string{
		{"POST", "/api/shutdown"}, {"GET", "/api/settings"}, {"POST", "/api/library"},
		{"POST", "/api/sessions/" + id32 + "/cover"}, {"GET", "/"}, {"GET", "/api/sessions/" + id32 + "/../../shutdown"},
	} {
		req, _ := http.NewRequest(c[0], relay.URL+c[1], strings.NewReader("{}"))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != 404 {
			t.Errorf("%s %s: %d", c[0], c[1], resp.StatusCode)
		}
		if code := errCode(t, resp); code != "not_allowed" {
			t.Errorf("%s %s: code %q", c[0], c[1], code)
		}
	}
	if rec.count() != 0 {
		t.Errorf("%d disallowed requests reached the upstream", rec.count())
	}
}

func TestJSONBodyLimit(t *testing.T) {
	var rec seen
	up := guardedUpstream(&rec, nil)
	defer up.Close()
	relay := newRelay(t, fixed(t, up), Options{})

	ok := `{"caption":"` + strings.Repeat("a", MaxJSONBody-20) + `"}`
	resp, _ := http.Post(relay.URL+"/api/sessions", "application/json", strings.NewReader(ok))
	if resp.StatusCode != 200 {
		t.Errorf("just under the limit: %d", resp.StatusCode)
	}
	resp.Body.Close()
	before := rec.count()

	big := `{"caption":"` + strings.Repeat("a", MaxJSONBody+10) + `"}`
	resp, _ = http.Post(relay.URL+"/api/sessions", "application/json", strings.NewReader(big))
	if resp.StatusCode != 413 || errCode(t, resp) != "too_large" {
		t.Errorf("over the limit: %d", resp.StatusCode)
	}
	// chunked, no Content-Length
	req, _ := http.NewRequest("POST", relay.URL+"/api/sessions", io.NopCloser(strings.NewReader(big)))
	resp, _ = http.DefaultClient.Do(req)
	if resp.StatusCode != 413 {
		t.Errorf("chunked over the limit: %d", resp.StatusCode)
	}
	resp.Body.Close()
	if rec.count() != before {
		t.Error("an oversized body reached the upstream")
	}
}

func TestUploadStreamsAndLimit(t *testing.T) {
	var rec seen
	var got int64
	up := guardedUpstream(&rec, func(w http.ResponseWriter, r *http.Request) {
		atomic.StoreInt64(&got, int64(len(rec.body[len(rec.body)-1])))
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	defer up.Close()
	relay := newRelay(t, fixed(t, up), Options{})
	payload := bytes.Repeat([]byte("0123456789abcdef"), 1<<18) // 4 MiB
	req, _ := http.NewRequest("POST", relay.URL+"/api/library/upload", bytes.NewReader(payload))
	req.Header.Set("X-Filename", "a%20b.flac")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || atomic.LoadInt64(&got) != int64(len(payload)) {
		t.Errorf("upload: %d, upstream got %d of %d bytes", resp.StatusCode, got, len(payload))
	}
	r, _ := rec.last()
	if r.Header.Get("X-Filename") != "a%20b.flac" {
		t.Error("X-Filename lost")
	}

	// declared size over 300 MB: refused before any byte is sent on
	n := rec.count()
	hreq := httptest.NewRequest("POST", "/api/library/upload", strings.NewReader("x"))
	hreq.ContentLength = MaxUploadBody + 1
	rw := httptest.NewRecorder()
	New(fixed(t, up), Options{}).ServeHTTP(rw, hreq)
	if rw.Code != 413 {
		t.Errorf("declared 300 MB+: %d", rw.Code)
	}
	if rec.count() != n {
		t.Error("oversized upload reached the upstream")
	}
}

func TestUpstreamDown(t *testing.T) {
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := l.Addr().String()
	l.Close() // nothing listens here now
	up, err := NewFixed("http://" + addr)
	if err != nil {
		t.Fatal(err)
	}
	relay := newRelay(t, up, Options{})
	resp, err := http.Get(relay.URL + "/api/info")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 502 || errCode(t, resp) != "upstream_down" {
		t.Errorf("status %d", resp.StatusCode)
	}
}

func TestUpstreamErrorsPassThrough(t *testing.T) {
	var rec seen
	up := guardedUpstream(&rec, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(409)
		_, _ = w.Write([]byte(`{"error":"Install SheetSage2 first","install":true}`))
	})
	defer up.Close()
	relay := newRelay(t, fixed(t, up), Options{})
	resp, _ := http.Post(relay.URL+"/api/sessions/"+id32+"/score", "application/json", strings.NewReader("{}"))
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 409 || !strings.Contains(string(b), `"install":true`) {
		t.Errorf("%d %s", resp.StatusCode, b)
	}
}

func TestHeaderTimeouts(t *testing.T) {
	var rec seen
	up := guardedUpstream(&rec, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(400 * time.Millisecond)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	defer up.Close()
	relay := newRelay(t, fixed(t, up), Options{HeaderTimeout: 100 * time.Millisecond, ScoreTimeout: 5 * time.Second})

	resp, _ := http.Get(relay.URL + "/api/info")
	if resp.StatusCode != 502 || errCode(t, resp) != "upstream_down" {
		t.Errorf("slow upstream on a short route: %d", resp.StatusCode)
	}
	resp, _ = http.Post(relay.URL+"/api/sessions/"+id32+"/score", "application/json", strings.NewReader("{}"))
	if resp.StatusCode != 200 {
		t.Errorf("/score must wait longer: %d", resp.StatusCode)
	}
	resp.Body.Close()
	// An upload is decoded (FFmpeg for M4A and the like) before the answer, so
	// it waits as long as /score does.
	resp, _ = http.Post(relay.URL+"/api/library/upload", "application/octet-stream", strings.NewReader("RIFF"))
	if resp.StatusCode != 200 {
		t.Errorf("/api/library/upload must wait longer: %d", resp.StatusCode)
	}
	resp.Body.Close()
	// A song written out as a file (MP3: 8.3 s for a 91 s song on the
	// development PC) waits as long as /score does; /pcm and /events do not.
	for _, f := range []string{"mp3", "wav", "flac"} {
		resp, _ = http.Get(relay.URL + "/api/sessions/" + id32 + "/" + f)
		if resp.StatusCode != 200 {
			t.Errorf("/%s must wait longer: %d", f, resp.StatusCode)
		}
		resp.Body.Close()
	}
	resp, _ = http.Get(relay.URL + "/api/sessions/" + id32 + "/pcm?start=0&end=1")
	if resp.StatusCode != 502 || errCode(t, resp) != "upstream_down" {
		t.Errorf("slow upstream on /pcm: %d", resp.StatusCode)
	}
	// A short JSON POST still has the short limit.
	resp, _ = http.Post(relay.URL+"/api/sessions", "application/json", strings.NewReader("{}"))
	if resp.StatusCode != 502 || errCode(t, resp) != "upstream_down" {
		t.Errorf("slow upstream on POST /api/sessions: %d", resp.StatusCode)
	}
}

func TestUploadLongWaitIsBounded(t *testing.T) {
	var rec seen
	up := guardedUpstream(&rec, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		time.Sleep(400 * time.Millisecond)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	defer up.Close()
	relay := newRelay(t, fixed(t, up), Options{HeaderTimeout: 50 * time.Millisecond, ScoreTimeout: 150 * time.Millisecond})
	resp, err := http.Post(relay.URL+"/api/library/upload", "application/octet-stream", strings.NewReader("RIFF"))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 502 || errCode(t, resp) != "upstream_down" {
		t.Errorf("upload past ScoreTimeout: %d", resp.StatusCode)
	}
}

func TestResponseIsStreamed(t *testing.T) {
	release := make(chan struct{})
	var rec seen
	up := guardedUpstream(&rec, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(bytes.Repeat([]byte{7}, 1000))
		w.(http.Flusher).Flush()
		<-release
		_, _ = w.Write(bytes.Repeat([]byte{8}, 1000))
	})
	defer up.Close()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	relay := newRelay(t, fixed(t, up), Options{})

	resp, err := http.Get(relay.URL + "/api/sessions/" + id32 + "/pcm?start=0&end=10")
	if err != nil {
		t.Fatal(err)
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
		t.Fatal("the first chunk was held back until the upstream finished")
	}
	close(release)
	rest, _ := io.ReadAll(resp.Body)
	if len(rest) != 1000 {
		t.Errorf("rest %d", len(rest))
	}
}

func TestDiscoveryAndRediscovery(t *testing.T) {
	reserve := func() (net.Listener, int) {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		return l, l.Addr().(*net.TCPAddr).Port
	}
	serve := func(l net.Listener, svc string) *http.Server {
		srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/identity" {
				fmt.Fprintf(w, `{"service":%q,"version":"9.9"}`, svc)
				return
			}
			_, _ = w.Write([]byte(`{"ok":true}`))
		})}
		go srv.Serve(l)
		return srv
	}
	lDead, pDead := reserve()
	lDead.Close()
	lOther, pOther := reserve() // answers, but is not ACE Music
	other := serve(lOther, "something-else")
	defer other.Close()
	lA, pA := reserve()
	a := serve(lA, "acemusic")
	lB, pB := reserve()
	lB.Close() // port B is free for now

	up := NewAuto()
	up.Ports = []int{pDead, pOther, pA, pB}
	up.RetryAfterFail = 0
	relay := newRelay(t, up, Options{})

	get := func() (int, string) {
		resp, err := http.Get(relay.URL + "/api/info")
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp.StatusCode, string(b)
	}
	if code, _ := get(); code != 200 {
		t.Fatalf("discovery should find the ACE Music at %d: %d", pA, code)
	}
	st := up.Status(context.Background())
	if !st.Reachable || st.Version != "9.9" || !strings.HasSuffix(st.URL, fmt.Sprint(pA)) {
		t.Errorf("status %+v", st)
	}

	// ACE Music moves from A to B.
	a.Close()
	if code, _ := get(); code != 502 {
		t.Fatalf("after the upstream stopped: %d", code)
	}
	lB2, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", pB))
	if err != nil {
		t.Skipf("could not re-bind port %d: %v", pB, err)
	}
	b := serve(lB2, "acemusic")
	defer b.Close()
	if code, _ := get(); code != 200 {
		t.Fatalf("should have found the service again at %d: %d", pB, code)
	}
	if st := up.Status(context.Background()); !strings.HasSuffix(st.URL, fmt.Sprint(pB)) {
		t.Errorf("status after move %+v", st)
	}
}

func TestNoUpstreamAtAll(t *testing.T) {
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	up := NewAuto()
	up.Ports = []int{port}
	relay := newRelay(t, up, Options{})
	resp, _ := http.Get(relay.URL + "/api/info")
	if resp.StatusCode != 502 || errCode(t, resp) != "upstream_down" {
		t.Errorf("status %d", resp.StatusCode)
	}
	if st := up.Status(context.Background()); st.Reachable {
		t.Errorf("status %+v", st)
	}
}

func TestParseUpstreamURL(t *testing.T) {
	good := []string{"http://127.0.0.1:23765", "http://localhost:23766", "http://[::1]:23765/", "http://127.0.0.2:5"}
	bad := []string{"", "127.0.0.1:23765", "https://127.0.0.1:23765", "http://192.168.1.5:23765", "http://evil.example:23765",
		"http://127.0.0.1", "http://127.0.0.1:0", "http://127.0.0.1:99999", "http://127.0.0.1:23765/api", "http://u:p@127.0.0.1:23765", "http://127.0.0.1:23765?x=1"}
	for _, g := range good {
		if _, err := ParseUpstreamURL(g); err != nil {
			t.Errorf("%q: %v", g, err)
		}
	}
	for _, b := range bad {
		if _, err := ParseUpstreamURL(b); err == nil {
			t.Errorf("%q accepted", b)
		}
	}
}

// Status carries /api/info's readiness; when the upstream does not say (an old
// build, an error, junk) the field stays empty and the status is still reachable.
func TestStatusReportsReadiness(t *testing.T) {
	cases := []struct {
		name string
		info func(w http.ResponseWriter)
		want string
	}{
		{"ready", func(w http.ResponseWriter) { fmt.Fprint(w, `{"readiness":"ready","busy":false}`) }, "ready"},
		{"failed", func(w http.ResponseWriter) { fmt.Fprint(w, `{"readiness":"failed"}`) }, "failed"},
		{"cold", func(w http.ResponseWriter) { fmt.Fprint(w, `{"readiness":"cold"}`) }, "cold"},
		{"no field", func(w http.ResponseWriter) { fmt.Fprint(w, `{"busy":false}`) }, ""},
		{"error", func(w http.ResponseWriter) { w.WriteHeader(500) }, ""},
		{"junk", func(w http.ResponseWriter) { fmt.Fprint(w, `not json`) }, ""},
		{"long label", func(w http.ResponseWriter) { fmt.Fprintf(w, `{"readiness":%q}`, strings.Repeat("x", 100)) }, ""},
	}
	for _, c := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasPrefix(r.Host, "127.0.0.1:") {
				t.Errorf("%s: Host %q", c.name, r.Host)
			}
			switch r.URL.Path {
			case "/api/identity":
				fmt.Fprint(w, `{"service":"acemusic","version":"1.0"}`)
			case "/api/info":
				c.info(w)
			}
		}))
		for _, up := range []*Upstream{fixedUp(t, srv.URL), autoUp(t, srv.URL)} {
			st := up.Status(context.Background())
			if !st.Reachable || st.Readiness != c.want {
				t.Errorf("%s: %+v, want readiness %q", c.name, st, c.want)
			}
			b, _ := json.Marshal(st)
			if c.want == "" && strings.Contains(string(b), "readiness") {
				t.Errorf("%s: empty readiness must be left out of the JSON: %s", c.name, b)
			}
		}
		srv.Close()
	}
	// not reachable: no readiness, no request to /api/info
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	dead := l.Addr().(*net.TCPAddr).Port
	l.Close()
	none := NewAuto()
	none.Ports = []int{dead} // never the real ACE Music's ports
	if st := none.Status(context.Background()); st.Reachable || st.Readiness != "" {
		t.Errorf("unreachable: %+v", st)
	}
}

func fixedUp(t *testing.T, raw string) *Upstream {
	t.Helper()
	u, err := NewFixed(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func autoUp(t *testing.T, raw string) *Upstream {
	t.Helper()
	u, _ := url.Parse(raw)
	port, _ := strconv.Atoi(u.Port())
	up := NewAuto()
	up.Ports = []int{port}
	return up
}

// rawUpload sends the head of an upload by hand (a Content-Length of total)
// and then the body as the chunks say, pausing pause between them; it returns
// the status line the relay answered (or "" if it closed without one).
func rawUpload(t *testing.T, relayURL string, total int, chunks []int, pause time.Duration) string {
	t.Helper()
	addr := strings.TrimPrefix(relayURL, "http://")
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(c, "POST /api/library/upload HTTP/1.1\r\nHost: %s\r\nContent-Type: application/octet-stream\r\nContent-Length: %d\r\n\r\n", addr, total)
	for i, n := range chunks {
		if i > 0 {
			time.Sleep(pause)
		}
		if _, err := c.Write(bytes.Repeat([]byte{9}, n)); err != nil {
			break
		}
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	var b struct{ Code string }
	_ = json.NewDecoder(resp.Body).Decode(&b)
	return fmt.Sprintf("HTTP/1.1 %d code=%s", resp.StatusCode, b.Code)
}

func TestUploadThatStopsArrivingIsCut(t *testing.T) {
	var rec seen
	up := guardedUpstream(&rec, nil)
	defer up.Close()
	relay := newRelay(t, fixed(t, up), Options{UploadIdle: 200 * time.Millisecond})
	start := time.Now()
	line := rawUpload(t, relay.URL, 100_000, []int{10}, 0) // 10 bytes, then silence
	if line != "HTTP/1.1 408 code=request_timeout" {
		t.Errorf("a stalled upload: %q", line)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("cut after %v, want about the idle limit", d)
	}
	// ACE Music was not marked down by the phone's silence: a normal request still goes through
	resp, err := http.Get(relay.URL + "/api/info")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("after a stalled upload: %v %v", err, resp)
	}
	resp.Body.Close()
}

func TestSlowButMovingUploadIsNotCut(t *testing.T) {
	var rec seen
	up := guardedUpstream(&rec, nil)
	defer up.Close()
	relay := newRelay(t, fixed(t, up), Options{UploadIdle: 300 * time.Millisecond})
	// 8 pieces 120 ms apart: about 1 s in all, far beyond the idle limit, never idle for that long
	line := rawUpload(t, relay.URL, 8000, []int{1000, 1000, 1000, 1000, 1000, 1000, 1000, 1000}, 120*time.Millisecond)
	if !strings.Contains(line, " 200 ") {
		t.Errorf("a slow, moving upload: %q", line)
	}
	if rec.count() != 1 || len(rec.body[0]) != 8000 {
		t.Errorf("upstream got %d requests", rec.count())
	}
}

func TestUploadIdleLimitEndsWithTheBody(t *testing.T) {
	var rec seen
	up := guardedUpstream(&rec, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(700 * time.Millisecond) // decoding: longer than the idle limit, after the whole body arrived
		_, _ = w.Write([]byte(`{"id":"x"}`))
	})
	defer up.Close()
	relay := newRelay(t, fixed(t, up), Options{UploadIdle: 200 * time.Millisecond})
	line := rawUpload(t, relay.URL, 5000, []int{5000}, 0)
	if !strings.Contains(line, " 200 ") {
		t.Errorf("the idle limit must not cover the wait for the answer: %q", line)
	}
}

func TestEmptyUploadIsNotCutWhileACEMusicAnswers(t *testing.T) {
	// An empty body is never read, so a read deadline on it would never move and
	// would end the request while ACE Music is still answering.
	var rec seen
	up := guardedUpstream(&rec, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(700 * time.Millisecond)
		w.WriteHeader(400)
		_, _ = w.Write([]byte(`{"error":"The audio file must be smaller than 300 MB"}`))
	})
	defer up.Close()
	relay := newRelay(t, fixed(t, up), Options{UploadIdle: 200 * time.Millisecond})
	line := rawUpload(t, relay.URL, 0, nil, 0)
	if line != "HTTP/1.1 400 code=" {
		t.Errorf("an empty upload must reach ACE Music and get its answer: %q", line)
	}
	if rec.count() != 1 {
		t.Errorf("upstream got %d requests", rec.count())
	}
}
