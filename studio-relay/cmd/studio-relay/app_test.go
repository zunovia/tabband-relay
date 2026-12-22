package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"studiorelay/internal/appui"
)

func TestCheckLocalURL(t *testing.T) {
	k := "0123456789abcdef0123456789abcdef"
	good := []string{"http://127.0.0.1:23810/?k=" + k, "http://127.0.0.1:23819/?k=" + k}
	for _, u := range good {
		if err := checkLocalURL(u); err != nil {
			t.Errorf("%s: %v", u, err)
		}
	}
	bad := []string{
		"", "file:///C:/Windows/System32/calc.exe", "calc.exe", "https://127.0.0.1:23810/?k=" + k,
		"http://example.com:23810/?k=" + k, "http://127.0.0.1:80/?k=" + k, "http://127.0.0.1:23820/?k=" + k,
		"http://127.0.0.1:23810/?k=short", "http://127.0.0.1:23810/", "http://user@127.0.0.1:23810/?k=" + k,
		"http://127.0.0.1:23810/?k=" + k + "#x", "http://127.0.0.1.evil.com:23810/?k=" + k,
	}
	for _, u := range bad {
		if err := checkLocalURL(u); err == nil {
			t.Errorf("%q was accepted", u)
		}
	}
}

func TestLogFileIsCapped(t *testing.T) {
	dir := t.TempDir()
	lf, err := openLogFile(dir, 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer lf.Close()
	line := strings.Repeat("x", 99) + "\n"
	for i := 0; i < 50; i++ {
		if n, err := lf.Write([]byte(line)); err != nil || n != len(line) {
			t.Fatalf("write: %d %v", n, err)
		}
	}
	for _, name := range []string{LogFileName, LogFileName + ".1"} {
		st, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if st.Size() > 1000 {
			t.Errorf("%s is %d bytes, cap is 1000", name, st.Size())
		}
	}
	if _, err := os.Stat(filepath.Join(dir, LogFileName+".2")); err == nil {
		t.Error("more than one old log kept")
	}
}

type pageClient struct {
	t    *testing.T
	base string
	k    string
	port string
}

func (c pageClient) get(path string) (int, string) {
	resp, err := http.Get(c.base + path + "?k=" + c.k)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	var sb strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		sb.Write(buf[:n])
		if err != nil {
			break
		}
	}
	return resp.StatusCode, sb.String()
}

func (c pageClient) post(path string) int {
	req, _ := http.NewRequest("POST", c.base+path+"?k="+c.k, nil)
	req.Header.Set("Origin", c.base)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// The whole app form: it starts, opens its page, opens pairing (no phone yet),
// a second start only opens the same page, the page stops it, and it cleans up.
func TestAppRunsAndStops(t *testing.T) {
	dir := t.TempDir()
	// a leftover app.json of a program that is gone must not block the start
	if err := appui.WriteInstance(dir, appui.Instance{Port: 23819, Key: "ffffffffffffffffffffffffffffffff"}); err != nil {
		t.Fatal(err)
	}
	args := []string{"--config", dir, "--listen", "127.0.0.1:0", "--upstream", "http://127.0.0.1:1", "--no-mdns"}

	opened := make(chan string, 4)
	open := func(u string) error { opened <- u; return nil }
	var out, errOut safeBuf
	done := make(chan int, 1)
	go func() { done <- runApp(args, &out, &errOut, open) }()

	var pageURL string
	select {
	case pageURL = <-opened:
	case code := <-done:
		t.Fatalf("exited early (%d): %s %s", code, out.String(), errOut.String())
	case <-time.After(15 * time.Second):
		t.Fatal("the page was not opened")
	}
	in, err := appui.ReadInstance(dir)
	if err != nil {
		t.Fatal(err)
	}
	if pageURL != appui.URL(in.Port, in.Key) {
		t.Fatalf("opened %q, app.json says %+v", pageURL, in)
	}
	c := pageClient{t: t, base: "http://127.0.0.1:" + itoa(in.Port), k: in.Key}

	code, body := c.get("/api/state")
	if code != 200 {
		t.Fatalf("state: %d", code)
	}
	var st struct {
		Paired  int `json:"paired"`
		Pairing struct {
			Open bool   `json:"open"`
			URI  string `json:"uri"`
		} `json:"pairing"`
		ACE  struct{ Reachable bool } `json:"ace"`
		MDNS string                   `json:"mdns"`
	}
	if err := json.Unmarshal([]byte(body), &st); err != nil {
		t.Fatal(err)
	}
	if st.Paired != 0 || !st.Pairing.Open || !strings.HasPrefix(st.Pairing.URI, "studiorelay://pair?") || st.ACE.Reachable || st.MDNS != "off" {
		t.Errorf("state = %+v", st)
	}
	if code, svg := c.get("/qr.svg"); code != 200 || !strings.HasPrefix(svg, "<svg") {
		t.Errorf("qr: %d", code)
	}
	// "show a new QR code" gives a different code
	if c.post("/api/pair") != 200 {
		t.Error("pair failed")
	}
	_, body2 := c.get("/api/state")
	var st2 struct {
		Pairing struct{ URI string }
	}
	_ = json.Unmarshal([]byte(body2), &st2)
	if st2.Pairing.URI == "" || st2.Pairing.URI == st.Pairing.URI {
		t.Error("a new QR code was not made")
	}
	// the page is only for this origin
	badReq, _ := http.NewRequest("POST", c.base+"/api/stop?k="+c.k, nil)
	badReq.Header.Set("Origin", "http://evil.example")
	if resp, err := http.DefaultClient.Do(badReq); err != nil || resp.StatusCode != 403 {
		t.Errorf("cross-origin stop: %v %v", resp, err)
	}

	// a second start shows the same page and does not start another relay
	var out2, err2 safeBuf
	if code := runApp(args, &out2, &err2, open); code != 0 {
		t.Fatalf("second start: %d %s", code, err2.String())
	}
	select {
	case u := <-opened:
		if u != pageURL {
			t.Errorf("second start opened %q, want %q", u, pageURL)
		}
	default:
		t.Error("the second start did not open the page")
	}
	if !strings.Contains(out2.String(), "already running") {
		t.Errorf("second start said: %q", out2.String())
	}

	if c.post("/api/stop") != 200 {
		t.Fatal("stop refused")
	}
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("exit code %d: %s", code, errOut.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the app did not stop")
	}
	if _, err := os.Stat(filepath.Join(dir, appui.InstanceFile)); err == nil {
		t.Error("app.json was left behind")
	}
	log, err := os.ReadFile(filepath.Join(dir, LogFileName))
	if err != nil || !strings.Contains(string(log), "page ready") || strings.Contains(string(log), in.Key) {
		t.Errorf("log: %v %q", err, log)
	}
}

// Two starts at the same moment make one relay: the other shows its page and
// ends. (Without the start lock both pass the "is one running" check.)
func TestSimultaneousStartsMakeOneRelay(t *testing.T) {
	dir := t.TempDir()
	args := []string{"--config", dir, "--listen", "127.0.0.1:0", "--upstream", "http://127.0.0.1:1", "--no-mdns", "--no-browser"}
	type res struct {
		code int
		out  *safeBuf
	}
	results := make(chan res, 2)
	for i := 0; i < 2; i++ {
		go func() {
			var out, errOut safeBuf
			code := runApp(args, &out, &errOut, func(string) error { return nil })
			results <- res{code, &out}
		}()
	}
	// exactly one ends by itself, saying another is running
	var first res
	select {
	case first = <-results:
	case <-time.After(30 * time.Second):
		t.Fatal("both starts kept running: two relays were made")
	}
	if first.code != 0 || !strings.Contains(first.out.String(), "already running") {
		t.Fatalf("the one that ended: code %d, %q", first.code, first.out.String())
	}
	in, err := appui.ReadInstance(dir)
	if err != nil {
		t.Fatal(err)
	}
	c := pageClient{t: t, base: "http://127.0.0.1:" + itoa(in.Port), k: in.Key}
	if c.post("/api/stop") != 200 {
		t.Fatal("stop refused")
	}
	select {
	case r := <-results:
		if r.code != 0 {
			t.Errorf("the running one ended with %d", r.code)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the app did not stop")
	}
}

// A failed start is reported to the user once, with the reason and the folder;
// a successful or "already running" start reports nothing.
func TestStartFailureIsReported(t *testing.T) {
	dir := t.TempDir()
	// make the settings "folder" a file so the start cannot use it
	bad := filepath.Join(dir, "afile")
	if err := os.WriteFile(bad, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	var gotDir, gotReason string
	var gotRunning bool
	calls := 0
	notify := notices{failed: func(d, r string, running bool) { calls++; gotDir, gotReason, gotRunning = d, r, running }}
	var out, errOut safeBuf
	code := runAppNotify([]string{"--config", bad, "--no-mdns", "--no-browser"}, &out, &errOut, func(string) error { return nil }, notify)
	if code != 1 || calls != 1 || gotDir != bad || !strings.Contains(gotReason, "cannot make the settings folder") {
		t.Errorf("code %d calls %d dir %q reason %q", code, calls, gotDir, gotReason)
	}
	if !strings.Contains(errOut.String(), "cannot make the settings folder") {
		t.Errorf("stderr lost the text: %q", errOut.String())
	}
	if gotRunning {
		t.Error("a start that failed was reported as one that had been running")
	}
	txt := failureText(bad, gotReason, false)
	for _, want := range []string{"could not start", "起動できません", "cannot make the settings folder", LogFileName} {
		if !strings.Contains(txt, want) {
			t.Errorf("box text lacks %q: %q", want, txt)
		}
	}
	// a standard error that fails (no console) must not hide the reason
	calls, gotReason = 0, ""
	code = runAppNotify([]string{"--config", bad, "--no-mdns", "--no-browser"}, &out, failingWriter{}, func(string) error { return nil }, notify)
	if code != 1 || calls != 1 || !strings.Contains(gotReason, "cannot make the settings folder") {
		t.Errorf("with a broken stderr: code %d calls %d reason %q", code, calls, gotReason)
	}
	// the reason is capped
	var tb tailBuffer
	_, _ = tb.Write([]byte(strings.Repeat("x", 5000)))
	if len(tb.String()) != maxReasonBytes {
		t.Errorf("reason length %d", len(tb.String()))
	}
}

// The box text never carries the page address or its key, whatever the reason
// holds (the key is the secret of the page that only this computer can see).
func TestFailureTextNeverCarriesThePageKey(t *testing.T) {
	k := "0123456789abcdef0123456789abcdef"
	reasons := []string{
		"cannot open the browser; open this address yourself: http://127.0.0.1:23810/?k=" + k,
		"x https://127.0.0.1:23810/?k=" + k + " y",
		"left over k=" + k,
		"cut: http://127.0.0.1:23810/?k=0123456789ab",
		"K=" + k,
		"a&k=" + k + "&b=1",
	}
	for _, r := range reasons {
		for _, running := range []bool{false, true} {
			txt := failureText("C:/settings", r, running)
			for _, bad := range []string{k, "0123456789ab", "?k=", "127.0.0.1:23810"} {
				if strings.Contains(txt, bad) {
					t.Errorf("running=%v: box carries %q for reason %q: %q", running, bad, r, txt)
				}
			}
		}
	}
	// the reason that is not secret stays
	if txt := failureText("", "cannot make the settings folder: access denied", false); !strings.Contains(txt, "access denied") {
		t.Errorf("a plain reason was lost: %q", txt)
	}
	// "stopped" and "could not start" are told apart, in both languages
	run, start := failureText("", "", true), failureText("", "", false)
	if !strings.Contains(run, "stopped") || !strings.Contains(run, "止まりました") || strings.Contains(run, "could not start") {
		t.Errorf("running text: %q", run)
	}
	if !strings.Contains(start, "could not start") || !strings.Contains(start, "起動できません") || strings.Contains(start, "stopped") {
		t.Errorf("start text: %q", start)
	}
	bt := browserFailureText("C:/settings")
	for _, want := range []string{"browser", "ブラウザを開けませんでした", "もう一度アイコンから起動してください", LogFileName} {
		if !strings.Contains(bt, want) {
			t.Errorf("browser box lacks %q: %q", want, bt)
		}
	}
	if strings.Contains(bt, "http") || strings.Contains(bt, "k=") {
		t.Errorf("browser box carries an address: %q", bt)
	}
}

// When the browser can not be opened the app keeps running, the user is told
// once (a box, in the double-click build), and neither the box nor standard
// error carries the page address.
func TestBrowserFailureIsReportedWithoutTheKey(t *testing.T) {
	dir := t.TempDir()
	args := []string{"--config", dir, "--listen", "127.0.0.1:0", "--upstream", "http://127.0.0.1:1", "--no-mdns"}
	boxes := make(chan string, 4)
	var failedCalls int
	var mu sync.Mutex
	notify := notices{
		failed:        func(d, r string, running bool) { mu.Lock(); failedCalls++; mu.Unlock() },
		browserFailed: func(d string) { boxes <- browserFailureText(d) },
	}
	var out, errOut safeBuf
	done := make(chan int, 1)
	go func() {
		done <- runAppNotify(args, &out, &errOut, func(string) error { return errors.New("no browser") }, notify)
	}()
	select {
	case txt := <-boxes:
		if !strings.Contains(txt, "ブラウザを開けませんでした") {
			t.Errorf("box: %q", txt)
		}
	case code := <-done:
		t.Fatalf("exited early (%d): %s", code, errOut.String())
	case <-time.After(15 * time.Second):
		t.Fatal("no box")
	}
	in, err := appui.ReadInstance(dir)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(errOut.String(), in.Key) || !strings.Contains(errOut.String(), "cannot open the browser") {
		t.Errorf("stderr: %q", errOut.String())
	}
	if !strings.Contains(out.String(), in.Key) { // the address is on standard output, for a console
		t.Errorf("stdout lacks the address: %q", out.String())
	}
	// a second start (the user starts the icon again): the page can not be opened either; told once, ends at once
	var out2, err2 safeBuf
	if code := runAppNotify(args, &out2, &err2, func(string) error { return errors.New("no browser") }, notify); code != 0 {
		t.Fatalf("second start: %d %s", code, err2.String())
	}
	select {
	case <-boxes:
	default:
		t.Error("the second start did not tell the user")
	}
	c := pageClient{t: t, base: "http://127.0.0.1:" + itoa(in.Port), k: in.Key}
	if c.post("/api/stop") != 200 {
		t.Fatal("stop refused")
	}
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("exit code %d", code)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the app did not stop")
	}
	mu.Lock()
	defer mu.Unlock()
	if failedCalls != 0 {
		t.Errorf("a browser that did not open was reported as a failure of the app (%d)", failedCalls)
	}
	log, _ := os.ReadFile(filepath.Join(dir, LogFileName))
	if strings.Contains(string(log), in.Key) {
		t.Error("the log carries the page key")
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, os.ErrInvalid }
