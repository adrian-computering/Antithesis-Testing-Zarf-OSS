package main

import (
	"time"
)

// failSlack is how long after a failed request the registry may still apply
// it: the registry may have received the final manifest PUT before the
// client gave up.
const failSlack = 5 * time.Second

// write is one attempt to point a tag at a package: a publish, or a copy
// from another registry. Cands holds the uids it may have written: one for a
// publish, every uid the source tag could hold for a copy.
type write struct {
	Cands []int
	Src   string // for a copy: the source tag; its candidates are resolved from the source's history
	Sent  time.Time
	End   time.Time // zero while in flight
	OK    bool
}

// effEnd is the latest time the write can take effect.
func (w *write) effEnd() time.Time {
	if w.End.IsZero() {
		return time.Time{}
	}
	if w.OK {
		return w.End
	}
	return w.End.Add(failSlack)
}

// history is every write to one tag that a read could still observe.
type history struct {
	Writes []*write
}

// overwritten reports whether w was certainly replaced before t: some write
// sent after w could last take effect was acknowledged before t.
func (h *history) overwritten(w *write, t time.Time) bool {
	we := w.effEnd()
	if we.IsZero() {
		return false
	}
	for _, w2 := range h.Writes {
		if w2 == w || !w2.OK || w2.End.IsZero() {
			continue
		}
		if w2.Sent.After(we) && w2.End.Before(t) {
			return true
		}
	}
	return false
}

// visible returns the writes a read that started at rs and ended at re may
// observe: every write sent before re that wasn't overwritten before rs.
func (h *history) visible(rs, re time.Time) []*write {
	var out []*write
	for _, w := range h.Writes {
		if w.Sent.Before(re) && !h.overwritten(w, rs) {
			out = append(out, w)
		}
	}
	return out
}

// overlapping reports whether some write to this tag was in flight during
// [rs, re].
func (h *history) overlapping(rs, re time.Time) bool {
	for _, w := range h.Writes {
		if w.Sent.Before(re) && (w.End.IsZero() || w.End.After(rs)) {
			return true
		}
	}
	return false
}

// hasAcked reports whether any write to this tag was acknowledged.
func (h *history) hasAcked() bool {
	for _, w := range h.Writes {
		if w.OK {
			return true
		}
	}
	return false
}

// prune drops writes no read still in flight can observe. horizon is the
// start time of the oldest read that may still be running.
func (h *history) prune(horizon time.Time) {
	var kept []*write
	for _, w := range h.Writes {
		if !h.overwritten(w, horizon) {
			kept = append(kept, w)
		}
	}
	h.Writes = kept
}
