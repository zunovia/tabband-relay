package appui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"studiorelay/internal/config"
)

// InstanceFile is the name, inside the settings folder, of the file that tells a
// second start where the running page is.
const InstanceFile = "app.json"

// Instance is what InstanceFile holds: where the running page listens and its key.
// The file is readable only by this user (0600); the key is the page's password.
type Instance struct {
	Port int    `json:"port"`
	Key  string `json:"k"`
}

var keyRE = regexp.MustCompile(`^[0-9a-f]{32}$`)

// Valid says whether the values are ones this program could have written.
func (in Instance) Valid() bool {
	return in.Port >= FirstPort && in.Port <= LastPort && keyRE.MatchString(in.Key)
}

// WriteInstance writes the file atomically with mode 0600.
func WriteInstance(dir string, in Instance) error {
	if !in.Valid() {
		return errors.New("appui: invalid instance")
	}
	data, err := json.Marshal(in)
	if err != nil {
		return err
	}
	return config.WriteFileAtomic(filepath.Join(dir, InstanceFile), append(data, '\n'), 0o600)
}

// ReadInstance reads the file. A missing, unreadable or unexpected file is an error.
func ReadInstance(dir string) (Instance, error) {
	data, err := os.ReadFile(filepath.Join(dir, InstanceFile))
	if err != nil {
		return Instance{}, err
	}
	if len(data) > 1024 {
		return Instance{}, errors.New("appui: app.json is too large")
	}
	var in Instance
	if err := json.Unmarshal(data, &in); err != nil {
		return Instance{}, err
	}
	if !in.Valid() {
		return Instance{}, errors.New("appui: app.json holds unexpected values")
	}
	return in, nil
}

// RemoveInstance deletes the file only if it still names mine (a newer start may
// have replaced it).
func RemoveInstance(dir string, mine Instance) {
	if cur, err := ReadInstance(dir); err == nil && cur == mine {
		_ = os.Remove(filepath.Join(dir, InstanceFile))
	}
}

// Alive asks the page the file points to whether it is really this program's page.
// Anything else (nothing listening, another program, a wrong key) is "not alive".
func Alive(in Instance, timeout time.Duration) bool {
	if !in.Valid() {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/api/ping?k=%s", in.Port, in.Key), nil)
	if err != nil {
		return false
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	var body struct {
		App string `json:"app"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1024)).Decode(&body); err != nil {
		return false
	}
	return body.App == AppName
}
