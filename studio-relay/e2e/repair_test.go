package e2e

import (
	"bytes"
	"encoding/json"
	"testing"

	"studiorelay/internal/config"
)

// The phone's address changed, so it pairs again with a new QR code, showing its
// current token: one device, old token dead, new token alive, and a revoke from
// another process (a second Store on the same folder) still takes effect.
func TestRepairSameDeviceOverRealTLS(t *testing.T) {
	e := newEnv(t)
	oldToken, id := e.pair("Pixel 6a")

	uri, _, err := e.rl.OpenPairing()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]string{"code": uri.Code, "device": "Pixel 6a", "replace_token": oldToken})
	code, resp := e.do(e.hc, "POST", "/relay/v1/pair", "", bytes.NewReader(b), nil)
	if code != 200 {
		t.Fatalf("re-pair: %d %s", code, resp)
	}
	var out struct {
		Token    string `json:"token"`
		DeviceID string `json:"device_id"`
		Replaced bool   `json:"replaced"`
	}
	_ = json.Unmarshal(resp, &out)
	if !out.Replaced || out.DeviceID != id || out.Token == "" || out.Token == oldToken {
		t.Fatalf("reply %s", resp)
	}
	if n := e.rl.Store.Count(); n != 1 {
		t.Fatalf("devices = %d, want 1", n)
	}
	e.token = oldToken
	if c, _ := e.api("GET", "/api/info", nil); c != 401 {
		t.Errorf("old token: %d, want 401", c)
	}
	e.token = out.Token
	if c, _ := e.api("GET", "/api/info", nil); c != 200 {
		t.Errorf("new token: %d, want 200", c)
	}

	// "studio-relay revoke" runs as another process: a second Store on the same folder.
	cli, err := config.Open(e.rl.Dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := cli.Remove(id); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if c, _ := e.api("GET", "/api/info", nil); c != 401 {
		t.Errorf("after revoke: %d, want 401", c)
	}
}

// A new code but no (or a foreign) token: the phone is added as another device.
func TestRepairWithoutTheOldTokenAddsADevice(t *testing.T) {
	e := newEnv(t)
	_, _ = e.pair("first")
	for i, old := range []string{"", "not-a-token-of-this-relay"} {
		uri, _, _ := e.rl.OpenPairing()
		b, _ := json.Marshal(map[string]string{"code": uri.Code, "device": "second", "replace_token": old})
		if code, resp := e.do(e.hc, "POST", "/relay/v1/pair", "", bytes.NewReader(b), nil); code != 200 {
			t.Fatalf("case %d: %d %s", i, code, resp)
		}
	}
	if n := e.rl.Store.Count(); n != 3 {
		t.Errorf("devices = %d, want 3", n)
	}
}
