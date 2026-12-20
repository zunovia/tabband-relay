package mockace

import (
	"strconv"
	"strings"
)

// Fixed scores for the abc events of a song made with "abc": true and no score.
const (
	mockABCPartial = "X:1\nM:4/4\nL:1/8\nK:C\nCDEF|"
	mockABC        = "X:1\nM:4/4\nL:1/8\nK:C\nCDEF GABc|"
	// mockTranscribed is what "SheetSage2" writes for an uploaded song: a
	// melody and a bass voice with chord names, four bars.
	mockTranscribed = "X:1\nT:Transcribed\nM:4/4\nL:1/8\nQ:1/4=96\nK:G\n" +
		"V:1 name=\"Melody\"\n\"G\"B2 d2 g2 d2|\"C\"e2 c2 e2 g2|\"D\"f2 a2 d2 f2|\"G\"g8|\n" +
		"V:2 clef=bass name=\"Bass\"\n\"G\"G,4 D,4|\"C\"C,4 G,4|\"D\"D,4 A,4|\"G\"G,8|\n"
)

// lastABC is the text of the last abc or abc_final event (the real service's
// POST …/score reads these first).
func (se *session) lastABC() (string, bool) {
	text, found := "", false
	for _, ev := range se.events {
		if name, _ := ev["event"].(string); name == "abc" || name == "abc_final" {
			if t, ok := ev["text"].(string); ok {
				text, found = t, true
			}
		}
	}
	return text, found
}

// abcMeta reads the tempo, key and metre from the header of an ABC score:
// Q:1/4=N or Q:N (bpm), K: (key) and M: (numerator of the metre). A missing or
// unreadable field falls back to 120, "C major" and 4. Only the header (up to
// the first K: line) is read.
func abcMeta(score string) (bpm int, keyscale string, timesig int) {
	bpm, keyscale, timesig = 120, "C major", 4
	for _, line := range strings.Split(strings.ReplaceAll(score, "\r\n", "\n"), "\n") {
		if len(line) < 2 || line[1] != ':' {
			continue
		}
		val := strings.TrimSpace(line[2:])
		switch line[0] {
		case 'Q':
			if i := strings.LastIndex(val, "="); i >= 0 {
				val = val[i+1:]
			}
			if n, err := strconv.Atoi(strings.Trim(strings.TrimSpace(val), `"`)); err == nil && n > 0 {
				bpm = n
			}
		case 'M':
			switch {
			case strings.HasPrefix(val, "C"):
				timesig = 4
			default:
				num, _, _ := strings.Cut(val, "/")
				if n, err := strconv.Atoi(strings.TrimSpace(num)); err == nil && n > 0 {
					timesig = n
				}
			}
		case 'K':
			if k := parseKey(val); k != "" {
				keyscale = k
			}
			return bpm, keyscale, timesig // the header ends at K:
		}
	}
	return bpm, keyscale, timesig
}

// parseKey turns an ABC key ("C", "Am", "F#m", "Bb", "D minor", "Gmaj") into
// "<tonic> major" or "<tonic> minor". It returns "" when it cannot.
func parseKey(v string) string {
	v = strings.TrimSpace(v)
	if v == "" || v[0] < 'A' || v[0] > 'G' {
		return ""
	}
	tonic := v[:1]
	rest := v[1:]
	if rest != "" && (rest[0] == '#' || rest[0] == 'b') {
		tonic += rest[:1]
		rest = rest[1:]
	}
	r := strings.ToLower(strings.TrimSpace(rest))
	switch {
	case r == "m" || strings.HasPrefix(r, "min"):
		return tonic + " minor"
	default:
		return tonic + " major"
	}
}
