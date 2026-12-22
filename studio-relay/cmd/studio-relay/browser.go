package main

import (
	"errors"
	"net/url"
	"strconv"
	"strings"

	"studiorelay/internal/appui"
)

// checkLocalURL accepts only the relay's own page: http://127.0.0.1:<23810-23819>/?k=<32 hex>.
// Whatever the platform opens, it is never anything else.
func checkLocalURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.User != nil || u.Fragment != "" {
		return errors.New("not the relay's own page")
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port < appui.FirstPort || port > appui.LastPort {
		return errors.New("not the relay's own page")
	}
	if !(appui.Instance{Port: port, Key: u.Query().Get("k")}).Valid() || strings.Count(raw, "?") != 1 {
		return errors.New("not the relay's own page")
	}
	return nil
}
