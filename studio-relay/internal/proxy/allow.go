package proxy

import (
	"net/http"
	"net/url"
	"path"
	"regexp"
)

// Kind says how a request is handled once it is allowed.
type Kind int

const (
	// KindRead is a GET passed through.
	KindRead Kind = iota + 1
	// KindJSON is a POST with a small JSON body (64 KiB at most).
	KindJSON
	// KindScore is a POST that may take minutes (SheetSage2 transcription).
	KindScore
	// KindUpload is a POST whose body is a file (300 MB at most), streamed.
	KindUpload
	// KindExport is a GET of a whole song as a file (/wav, /mp3, /flac). ACE
	// Music writes the file before it answers; MP3 took 8.3 s for a 91 s song
	// on the development PC, so a 300 s song can pass the short limit.
	KindExport
)

const idPattern = `[0-9a-f]{32}`

type rule struct {
	method string
	re     *regexp.Regexp
	kind   Kind
}

// The allow table. A request is relayed only when its method and its path match
// a line here exactly; everything else is refused (an allow list, not a deny list).
var rules = []rule{
	{http.MethodGet, regexp.MustCompile(`^/api/(identity|info|sessions|library|cover)$`), KindRead},
	{http.MethodGet, regexp.MustCompile(`^/examples\.json$`), KindRead},
	{http.MethodGet, regexp.MustCompile(`^/api/sessions/` + idPattern + `(/(events|pcm|cover))?$`), KindRead},
	{http.MethodGet, regexp.MustCompile(`^/api/sessions/` + idPattern + `/(flac|mp3|wav)$`), KindExport},
	{http.MethodPost, regexp.MustCompile(`^/api/sessions$`), KindJSON},
	{http.MethodPost, regexp.MustCompile(`^/api/sessions/` + idPattern + `/(pause|resume|stop|retake|song)$`), KindJSON},
	{http.MethodPost, regexp.MustCompile(`^/api/sessions/` + idPattern + `/score$`), KindScore},
	{http.MethodPost, regexp.MustCompile(`^/api/library/upload$`), KindUpload},
}

// IsRelayPath reports whether a path belongs to the upstream part of the URL
// space at all (as opposed to /relay/v1/...), for routing.
func IsRelayPath(p string) bool {
	return len(p) >= 10 && p[:10] == "/relay/v1/"
}

// Match decides whether a request may be relayed.
//
// The path must already be in its cleanest form (path.Clean changes nothing,
// which refuses "..", "//", "." and a trailing slash), and the URL must not
// carry a different raw encoding (RawPath is set when the request wrote %2F,
// %2e and the like, which could be read differently by another server).
func Match(method string, u *url.URL) (Kind, bool) {
	p := u.Path
	if p == "" || p[0] != '/' || u.RawPath != "" || u.Opaque != "" {
		return 0, false
	}
	if path.Clean(p) != p {
		return 0, false
	}
	for _, r := range rules {
		if r.method == method && r.re.MatchString(p) {
			return r.kind, true
		}
	}
	return 0, false
}
