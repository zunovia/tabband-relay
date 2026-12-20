package pairing

import (
	"encoding/json"
	"os"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newClock() *fakeClock { return &fakeClock{t: time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)} }

func TestCodeFormat(t *testing.T) {
	a, _ := NewCode()
	b, _ := NewCode()
	if !codeRe.MatchString(a) || a == b {
		t.Errorf("codes: %q %q", a, b)
	}
}

func TestRedeemOnce(t *testing.T) {
	m := NewManager(newClock().Now)
	if err := m.Redeem("x"); err != ErrClosed {
		t.Errorf("closed manager: %v", err)
	}
	code, _, _ := m.Open()
	if err := m.Redeem(code); err != nil {
		t.Fatal(err)
	}
	if err := m.Redeem(code); err != ErrClosed {
		t.Errorf("second use: %v, want ErrClosed", err)
	}
}

func TestExpires(t *testing.T) {
	clk := newClock()
	m := NewManager(clk.Now)
	code, _, _ := m.Open()
	clk.Add(WindowTTL - time.Second)
	if !m.IsOpen() {
		t.Fatal("should still be open")
	}
	clk.Add(2 * time.Second)
	if m.IsOpen() {
		t.Fatal("should have expired")
	}
	if err := m.Redeem(code); err != ErrClosed {
		t.Errorf("expired: %v", err)
	}
}

func TestFiveWrongTriesClose(t *testing.T) {
	m := NewManager(newClock().Now)
	code, _, _ := m.Open()
	for i := 0; i < MaxAttempts-1; i++ {
		if err := m.Redeem("wrong"); err != ErrInvalid {
			t.Fatalf("try %d: %v", i, err)
		}
	}
	// The window is still open: the fifth try (right code) would succeed.
	if !m.IsOpen() {
		t.Fatal("closed too early")
	}
	if err := m.Redeem("wrong"); err != ErrInvalid {
		t.Fatal(err)
	}
	if err := m.Redeem(code); err != ErrClosed {
		t.Errorf("after 5 failures the right code must not work: %v", err)
	}
}

func TestReopenReplacesCode(t *testing.T) {
	m := NewManager(newClock().Now)
	c1, _, _ := m.Open()
	c2, _, _ := m.Open()
	if err := m.Redeem(c1); err != ErrInvalid {
		t.Errorf("old code: %v", err)
	}
	if err := m.Redeem(c2); err != nil {
		t.Errorf("new code: %v", err)
	}
}

func TestConcurrentRedeemSingleWinner(t *testing.T) {
	for round := 0; round < 50; round++ {
		m := NewManager(nil)
		code, _, _ := m.Open()
		var wins int32
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if m.Redeem(code) == nil {
					atomic.AddInt32(&wins, 1)
				}
			}()
		}
		close(start)
		wg.Wait()
		if wins != 1 {
			t.Fatalf("round %d: %d winners", round, wins)
		}
	}
}

func TestURIRoundTrip(t *testing.T) {
	u := URI{
		Version: 1,
		Hosts:   []string{"192.168.1.20", "fd00::1"},
		Port:    23800,
		Code:    "0123456789abcdefghijkl",
		Pin:     "0123456789abcdefghijklmnopqrstuvwxyzABCDEFG",
		Name:    "仕事 PC&=?",
	}
	got, err := ParseURI(u.String())
	if err != nil {
		t.Fatalf("%v (%s)", err, u.String())
	}
	if !reflect.DeepEqual(got, u) {
		t.Errorf("round trip:\n got %+v\nwant %+v", got, u)
	}
}

type vectors struct {
	Valid []struct {
		Name     string `json:"name"`
		URI      string `json:"uri"`
		Expected struct {
			V     int      `json:"v"`
			Hosts []string `json:"hosts"`
			Port  int      `json:"port"`
			Code  string   `json:"code"`
			Pin   string   `json:"pin"`
			Name  string   `json:"name"`
		} `json:"expected"`
	} `json:"valid"`
	Invalid []struct {
		URI    string `json:"uri"`
		Reason string `json:"reason"`
	} `json:"invalid"`
}

func TestVectors(t *testing.T) {
	data, err := os.ReadFile("../../../testvectors/pairing_uris.json")
	if err != nil {
		t.Fatal(err)
	}
	var v vectors
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Valid) < 3 || len(v.Invalid) < 8 {
		t.Fatalf("too few vectors: %d valid, %d invalid", len(v.Valid), len(v.Invalid))
	}
	for _, c := range v.Valid {
		u, err := ParseURI(c.URI)
		if err != nil {
			t.Errorf("%s: %v", c.Name, err)
			continue
		}
		want := URI{Version: c.Expected.V, Hosts: c.Expected.Hosts, Port: c.Expected.Port, Code: c.Expected.Code, Pin: c.Expected.Pin, Name: c.Expected.Name}
		if !reflect.DeepEqual(u, want) {
			t.Errorf("%s:\n got %+v\nwant %+v", c.Name, u, want)
		}
	}
	for _, c := range v.Invalid {
		if _, err := ParseURI(c.URI); err == nil {
			t.Errorf("accepted (%s): %s", c.Reason, c.URI)
		}
	}
}
