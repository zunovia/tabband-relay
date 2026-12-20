package server

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"studiorelay/internal/auth"
)

func pairWithOld(code, device, old string) []byte {
	b, _ := json.Marshal(map[string]string{"code": code, "device": device, "replace_token": old})
	return b
}

type pairReply struct {
	Token    string `json:"token"`
	DeviceID string `json:"device_id"`
	Replaced bool   `json:"replaced"`
}

func decodePair(t *testing.T, rec *httptest.ResponseRecorder) pairReply {
	t.Helper()
	if rec.Code != 200 {
		t.Fatalf("pair: %d %s", rec.Code, rec.Body)
	}
	var r pairReply
	if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

// Same phone, new code, its current token: one device, old token dead, new token works.
func TestRepairWithTheCurrentTokenReplacesTheDevice(t *testing.T) {
	f := newFixture(t)
	before := f.store.List()[0]
	c, _, _ := f.pm.Open()
	r := decodePair(t, f.do("POST", "/relay/v1/pair", "", phoneAddr, pairWithOld(c, "phone", f.token)))
	if !r.Replaced || r.DeviceID != before.ID {
		t.Fatalf("reply %+v, want replaced device %s", r, before.ID)
	}
	if f.store.Count() != 1 {
		t.Fatalf("devices = %d, want 1", f.store.Count())
	}
	if rec := f.do("GET", "/api/info", f.token, phoneAddr, nil); rec.Code != 401 {
		t.Errorf("old token: %d, want 401", rec.Code)
	}
	if rec := f.do("GET", "/api/info", r.Token, phoneAddr, nil); rec.Code != 200 {
		t.Errorf("new token: %d, want 200", rec.Code)
	}
}

// A token that is not registered is not an error: the phone is added like a new one.
func TestRepairWithAnUnregisteredOldTokenAddsANewDevice(t *testing.T) {
	f := newFixture(t)
	c, _, _ := f.pm.Open()
	r := decodePair(t, f.do("POST", "/relay/v1/pair", "", phoneAddr, pairWithOld(c, "phone", "some-token-the-relay-never-issued")))
	if r.Replaced {
		t.Error("must not claim a replacement")
	}
	if f.store.Count() != 2 {
		t.Fatalf("devices = %d, want 2", f.store.Count())
	}
	if rec := f.do("GET", "/api/info", f.token, phoneAddr, nil); rec.Code != 200 {
		t.Errorf("the existing phone must keep working: %d", rec.Code)
	}
}

// A wrong code changes nothing, even with a valid old token (no way to swap a token without the code).
func TestRepairWithAWrongCodeChangesNothing(t *testing.T) {
	f := newFixture(t)
	f.pm.Open()
	rec := f.do("POST", "/relay/v1/pair", "", phoneAddr, pairWithOld("not-the-code", "phone", f.token))
	if rec.Code != 403 {
		t.Fatalf("wrong code: %d %s", rec.Code, rec.Body)
	}
	if f.store.Count() != 1 {
		t.Errorf("devices = %d", f.store.Count())
	}
	if rec := f.do("GET", "/api/info", f.token, phoneAddr, nil); rec.Code != 200 {
		t.Errorf("old token must still work: %d", rec.Code)
	}
	// and with the pairing window closed
	f.pm.Close()
	if rec := f.do("POST", "/relay/v1/pair", "", phoneAddr, pairWithOld("anything", "phone", f.token)); rec.Code != 403 {
		t.Errorf("closed window: %d", rec.Code)
	}
	if h := auth.HashToken(f.token); func() bool { _, ok := f.store.Find(h); return !ok }() {
		t.Error("old token lost")
	}
}

// A device revoked by another process is not brought back through its old token.
func TestRepairWithARevokedTokenDoesNotBringItBack(t *testing.T) {
	f := newFixture(t)
	old := f.store.List()[0]
	if ok, err := f.store.Remove(old.ID); err != nil || !ok {
		t.Fatal(ok, err)
	}
	c, _, _ := f.pm.Open()
	r := decodePair(t, f.do("POST", "/relay/v1/pair", "", phoneAddr, pairWithOld(c, "phone", f.token)))
	if r.Replaced || r.DeviceID == old.ID {
		t.Errorf("reply %+v", r)
	}
	if rec := f.do("GET", "/api/info", f.token, phoneAddr, nil); rec.Code != 401 {
		t.Errorf("revoked token: %d, want 401", rec.Code)
	}
}

// L6: format characters are dropped from a device name. The characters are
// built from code points so that the source file holds no invisible ones.
func TestCleanNameDropsFormatCharacters(t *testing.T) {
	r := func(cp ...rune) string { return string(cp) }
	const (
		rlo  = 0x202E // right-to-left override
		zwsp = 0x200B // zero-width space
		fsi  = 0x2066 // isolate
		bom  = 0xFEFF
		zwj  = 0x200D
	)
	cases := []struct{ in, want string }{
		{"a" + r(rlo) + "b", "ab"},
		{r(zwsp) + "phone" + r(fsi), "phone"},
		{r(bom) + "Pixel" + r(zwj) + " 6", "Pixel 6"},
		{r(rlo, zwsp), "device"},
		{"田中のスマホ", "田中のスマホ"},
	}
	for _, c := range cases {
		if got := cleanName(c.in); got != c.want {
			t.Errorf("cleanName(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// The code is right but the device cannot be saved: the code is used up, so the reply
// must tell the phone's user to show a new QR code (not just "could not save").
func TestPairSaveFailureTellsToShowANewQR(t *testing.T) {
	f := newFixture(t)
	c, _, _ := f.pm.Open()
	if err := os.RemoveAll(f.dir); err != nil { // the config folder vanished: nothing can be saved
		t.Fatal(err)
	}
	rec := f.do("POST", "/relay/v1/pair", "", phoneAddr, pairWithOld(c, "phone", ""))
	if rec.Code != 500 {
		t.Fatalf("save failure: %d %s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "new QR code") {
		t.Errorf("the reply must say to show a new QR code: %s", rec.Body)
	}
	if rec2 := f.do("POST", "/relay/v1/pair", "", phoneAddr, pairWithOld(c, "phone", "")); rec2.Code != 403 {
		t.Errorf("the code is used up: %d", rec2.Code)
	}
}
