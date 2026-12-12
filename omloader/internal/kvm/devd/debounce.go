package devd

import "time"

// Debouncer coalesces a burst of uevents into one rescan after a quiet period.
type Debouncer struct {
	Quiet   time.Duration
	last    time.Time
	pending bool
}

// Event records an event at now.
func (d *Debouncer) Event(now time.Time) { d.last, d.pending = now, true }

// Due reports (and clears) whether a rescan is due at now.
func (d *Debouncer) Due(now time.Time) bool {
	if d.pending && now.Sub(d.last) >= d.Quiet {
		d.pending = false
		return true
	}
	return false
}

// Pending says an event is waiting for its quiet period.
func (d *Debouncer) Pending() bool { return d.pending }
