package mockace

import (
	"math"
	"time"
)

// pendingEvent is a scheduled event: it is emitted when the song's simulated
// time reaches at.
type pendingEvent struct {
	at float64
	ev map[string]any
}

type session struct {
	id        string
	opts      map[string]any
	caption   string
	title     string
	duration  float64
	seed      int64
	workspace string
	rating    int
	upload    bool
	forkOf    string
	index     int
	clock     func() time.Time

	created time.Time
	updated time.Time

	status   string
	elapsed  float64 // simulated seconds of generation
	pending  []pendingEvent
	events   []map[string]any
	audioEnd int64 // samples that can be fetched
	samples  int64 // final length, set on completion
}

func (se *session) emit(ev map[string]any) {
	ev["seq"] = len(se.events) + 1
	ev["id"] = se.id
	if se.clock != nil {
		se.updated = se.clock()
	}
	se.events = append(se.events, ev)
}

// setStatus changes the status and writes a status event.
func (se *session) setStatus(status string, extra map[string]any) {
	se.status = status
	ev := map[string]any{"event": "status", "status": status, "elapsed": round3(se.elapsed)}
	for k, v := range extra {
		ev[k] = v
	}
	se.emit(ev)
}

func round3(f float64) float64 { return math.Round(f*1000) / 1000 }

func (se *session) cover() string {
	v := "draft"
	if se.status == "complete" || se.status == "stopped" {
		v = "final"
	}
	return "/api/sessions/" + se.id + "/cover?v=" + v
}

// obj is the song object of API.md: id, status, options, song.
func (se *session) obj() map[string]any {
	return map[string]any{
		"id": se.id, "status": se.status, "options": se.opts,
		"song": map[string]any{"title": se.title, "rating": se.rating, "workspace": se.workspace, "cover": se.cover()},
	}
}

// row is a library list entry.
func (se *session) row() map[string]any {
	secs := float64(se.audioEnd) / SampleRate
	updated := se.updated
	if updated.IsZero() {
		updated = se.created
	}
	return map[string]any{
		"id": se.id, "title": se.title, "caption": se.caption, "status": se.status,
		"seconds": secs, "seed": se.seed, "rating": se.rating, "workspace": se.workspace,
		"updated": float64(updated.UnixNano()) / 1e9, "cover": se.cover(),
	}
}

// Timeline of one generation, in simulated seconds (see schedule).
const (
	tPlanEnd    = 0.15
	tMusicEnd   = 0.35
	tFirstStart = 0.4
	ditSeconds  = 0.5 // length of one DiT window
	ditSteps    = 8
	musicTokens = 128
	framesPerS  = 25 // dit events count frames, 25 per second
)

// ditStart is when the DiT pass of window k (1-based) begins.
func ditStart(k int) float64 {
	if k == 1 {
		return tFirstStart
	}
	return float64(k) - 0.6
}

// ditEnd is when the DiT pass of window k is through (just before its audio).
func ditEnd(k int) float64 { return float64(k) - 0.1 }

// progress is the "progress" snapshot: null unless the song is running and
// inside a stage (first_window = DiT pass of the first window, music = the
// full-song tokens, dit = a later window).
func (se *session) progress() any {
	if se.status != "running" {
		return nil
	}
	t := se.elapsed
	if t >= tPlanEnd && t < tMusicEnd {
		cur := int((t - tPlanEnd) / (tMusicEnd - tPlanEnd) * musicTokens)
		return map[string]any{"stage": "music", "current": cur, "total": musicTokens}
	}
	for k := 1; k <= stepCount(se.duration); k++ {
		if t >= ditStart(k) && t < ditEnd(k) {
			stage := "dit"
			if k == 1 {
				stage = "first_window"
			}
			cur := int((t - ditStart(k)) / (ditEnd(k) - ditStart(k)) * ditSteps)
			return map[string]any{"stage": stage, "current": cur, "total": ditSteps}
		}
	}
	return nil
}

// stepCount is the number of audio events: audio grows 2 s per simulated second.
func stepCount(duration float64) int {
	n := int(math.Ceil(duration / 2))
	if n < 1 {
		n = 1
	}
	return n
}

const audioStepSamples = 2 * SampleRate

// schedule lists the events of one generation in order.
func (se *session) schedule() []pendingEvent {
	total := int64(math.Round(se.duration * SampleRate))
	n := stepCount(se.duration)
	var p []pendingEvent
	add := func(at float64, ev map[string]any) { p = append(p, pendingEvent{at: at, ev: ev}) }

	bpm, keyscale, timesig := 120, "C major", 4
	score, _ := se.opts["score"].(string)
	if score != "" {
		bpm, keyscale, timesig = abcMeta(score)
	}
	add(0, map[string]any{"event": "metadata", "metadata": map[string]any{
		"bpm": bpm, "keyscale": keyscale, "timesignature": timesig,
		"duration": se.duration, "language": "en", "caption": se.caption,
	}})
	if se.forkOf != "" {
		add(0, map[string]any{"event": "fork", "source": se.forkOf, "seed": se.seed})
	}
	add(0.1, map[string]any{"event": "lm_progress", "stage": "plan", "tokens": 64, "seconds": 0.1})
	add(tPlanEnd, map[string]any{"event": "stage_end", "stage": "plan", "reason": "eos", "seconds": tPlanEnd, "tokens": 64})
	if useABC, _ := se.opts["abc"].(bool); useABC && score == "" {
		add(0.2, map[string]any{"event": "abc", "text": mockABCPartial})
		add(0.25, map[string]any{"event": "abc_final", "text": mockABC})
	}
	add(0.3, map[string]any{"event": "lm_progress", "stage": "music", "tokens": musicTokens, "seconds": 0.2})
	add(tMusicEnd, map[string]any{"event": "stage_end", "stage": "music", "reason": "eos", "seconds": round3(tMusicEnd - tPlanEnd), "tokens": musicTokens})
	var prev int64
	for k := 1; k <= n; k++ {
		end := int64(k) * audioStepSamples
		if end > total {
			end = total
		}
		add(ditEnd(k), map[string]any{"event": "dit", "start": prev * framesPerS / SampleRate, "end": end * framesPerS / SampleRate, "seconds": round3(ditEnd(k) - ditStart(k))})
		add(float64(k), map[string]any{"event": "audio", "start": prev, "end": end, "sample_rate": SampleRate})
		if k == 1 {
			add(float64(k), map[string]any{"event": "first_pcm", "samples": end})
		}
		prev = end
	}
	add(float64(n), map[string]any{"event": "status", "status": "complete", "samples": total})
	return p
}

// startLocked makes a session running from simulated time 0.
func (s *Server) startLocked(se *session) {
	se.elapsed = 0
	se.setStatus("running", map[string]any{"seed": se.seed})
	se.pending = se.schedule()
	s.drainLocked(se)
}

// drainLocked emits every scheduled event that is due.
func (s *Server) drainLocked(se *session) {
	for len(se.pending) > 0 && se.status == "running" && se.pending[0].at <= se.elapsed+1e-9 {
		p := se.pending[0]
		se.pending = se.pending[1:]
		ev := p.ev
		ev["elapsed"] = round3(p.at)
		switch ev["event"] {
		case "audio":
			se.audioEnd = ev["end"].(int64)
		case "status":
			se.status = ev["status"].(string)
			se.samples = ev["samples"].(int64)
		}
		se.emit(ev)
	}
}

// tickLocked moves simulated time forward for every running song and starts
// the next queued one when nothing is running.
func (s *Server) tickLocked() {
	now := s.opt.Clock()
	dt := now.Sub(s.last).Seconds()
	s.last = now
	if dt < 0 {
		dt = 0
	}
	sim := dt * s.opt.Speed
	for _, id := range s.order {
		se := s.sessions[id]
		if se.status == "running" {
			se.elapsed += sim
			s.drainLocked(se)
		}
	}
	s.promoteLocked()
}

func (s *Server) promoteLocked() {
	for {
		for _, se := range s.sessions {
			if se.status == "running" {
				return
			}
		}
		var next *session
		for _, id := range s.order {
			if se := s.sessions[id]; se.status == "queued" {
				next = se
				break
			}
		}
		if next == nil {
			return
		}
		s.startLocked(next)
	}
}
