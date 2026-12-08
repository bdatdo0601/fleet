package node

import (
	"slices"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
)

const (
	progressFlushInterval = 3 * time.Second
	maxProgressFiles      = 15
	maxProgressCommands   = 8
	maxProgressLinks      = 8
	maxProgressSteps      = 12
)

type progressDelta struct {
	ResetTurn      bool
	Phase          string
	Steps          []agents.ProgressStep
	RecentText     string
	FilesTouched   []string
	CommandsRun    []string
	Links          []string
	LastError      string
	Title          string
	ImmediatePush  bool
	ClearError     bool
	TurnCompleted  bool
	TurnStopReason string
	FinalAssistant string
	Timestamp      time.Time
}

type progressTracker struct {
	progress      agents.LiveProgress
	dirty         bool
	immediate     bool
	explicitPhase bool
	lastFlushed   time.Time

	tailPath   string
	tailOffset int64
	seenFiles  map[string]bool
	seenCmds   map[string]bool
	seenLinks  map[string]bool
}

func newProgressTracker() *progressTracker {
	return &progressTracker{
		seenFiles: map[string]bool{},
		seenCmds:  map[string]bool{},
		seenLinks: map[string]bool{},
	}
}

func (ts *trackedSession) ensureProgressLocked() *progressTracker {
	if ts.progress == nil {
		ts.progress = newProgressTracker()
	}
	return ts.progress
}

func (ts *trackedSession) resetProgressLocked() {
	pt := ts.ensureProgressLocked()
	pt.progress = agents.LiveProgress{}
	pt.seenFiles = map[string]bool{}
	pt.seenCmds = map[string]bool{}
	pt.seenLinks = map[string]bool{}
	pt.dirty = false
	pt.immediate = false
	pt.explicitPhase = false
}

func (ts *trackedSession) snapshotLiveProgressLocked() *agents.LiveProgress {
	if ts.progress == nil {
		return nil
	}
	lp := ts.progress.progress
	if lp.Phase == "" && len(lp.Steps) == 0 && lp.RecentText == "" &&
		len(lp.FilesTouched) == 0 && len(lp.CommandsRun) == 0 &&
		len(lp.Links) == 0 && lp.LastError == "" {
		return nil
	}
	lp.Steps = slices.Clone(lp.Steps)
	lp.FilesTouched = slices.Clone(lp.FilesTouched)
	lp.CommandsRun = slices.Clone(lp.CommandsRun)
	lp.Links = slices.Clone(lp.Links)
	return &lp
}

func appendBoundedUnique(dst []string, seen map[string]bool, items []string, limit, maxRunes int) ([]string, bool) {
	changed := false
	for _, raw := range items {
		val := agents.TruncateRunes(strings.TrimSpace(raw), maxRunes)
		if val == "" || seen[val] {
			continue
		}
		if limit > 0 && len(dst) >= limit {
			evicted := dst[0]
			dst = dst[1:]
			delete(seen, evicted)
		}
		seen[val] = true
		dst = append(dst, val)
		changed = true
	}
	return dst, changed
}

func stepsEqual(a, b []agents.ProgressStep) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (pt *progressTracker) applyDelta(delta progressDelta, now time.Time) {
	if delta.ResetTurn {
		pt.progress = agents.LiveProgress{}
		pt.seenFiles = map[string]bool{}
		pt.seenCmds = map[string]bool{}
		pt.seenLinks = map[string]bool{}
		pt.explicitPhase = false
	}
	changed := delta.ResetTurn
	immediate := delta.ImmediatePush

	if phase := agents.TruncateRunes(strings.TrimSpace(delta.Phase), 140); phase != "" {
		pt.explicitPhase = true
		if phase != pt.progress.Phase {
			pt.progress.Phase = phase
			changed = true
			immediate = true
		}
	}
	if len(delta.Steps) > 0 {
		steps := delta.Steps
		if len(steps) > maxProgressSteps {
			steps = steps[:maxProgressSteps]
		}
		if !stepsEqual(pt.progress.Steps, steps) {
			pt.progress.Steps = slices.Clone(steps)
			changed = true
			immediate = true
		}
	}
	if txt := agents.TruncateRunes(strings.TrimSpace(delta.RecentText), 1000); txt != "" && txt != pt.progress.RecentText {
		pt.progress.RecentText = txt
		if !pt.explicitPhase {
			firstLine, _, _ := strings.Cut(txt, "\n")
			pt.progress.Phase = agents.TruncateRunes(strings.TrimSpace(firstLine), 120)
		}
		changed = true
	}
	var added bool
	pt.progress.FilesTouched, added = appendBoundedUnique(pt.progress.FilesTouched, pt.seenFiles, delta.FilesTouched, maxProgressFiles, 180)
	changed = changed || added
	pt.progress.CommandsRun, added = appendBoundedUnique(pt.progress.CommandsRun, pt.seenCmds, delta.CommandsRun, maxProgressCommands, 200)
	changed = changed || added
	pt.progress.Links, added = appendBoundedUnique(pt.progress.Links, pt.seenLinks, delta.Links, maxProgressLinks, 300)
	if added {
		changed = true
		immediate = true
	}
	if errTxt := agents.TruncateRunes(strings.TrimSpace(delta.LastError), 300); errTxt != "" {
		if errTxt != pt.progress.LastError {
			pt.progress.LastError = errTxt
			changed = true
			immediate = true
		}
	} else if delta.ClearError && pt.progress.LastError != "" {
		pt.progress.LastError = ""
		changed = true
	}
	if changed {
		pt.progress.UpdatedAt = now.UTC().Format(time.RFC3339)
		pt.dirty = true
		if immediate {
			pt.immediate = true
		}
	}
}

func (pt *progressTracker) shouldFlush(now time.Time) bool {
	if !pt.dirty {
		return false
	}
	if pt.immediate {
		return true
	}
	return pt.lastFlushed.IsZero() || now.Sub(pt.lastFlushed) >= progressFlushInterval
}

func (pt *progressTracker) markFlushed(now time.Time) {
	pt.dirty = false
	pt.immediate = false
	pt.lastFlushed = now
}
