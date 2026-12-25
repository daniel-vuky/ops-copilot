package jobs

import "time"

// minEvery is the shortest period of a recurring kind (ADR 0006 §5).
const minEvery = time.Minute

// day is the length of a daily period.
const day = 24 * time.Hour

// periodStart returns the start of the period that holds now: periods are
// every long, shifted by offset from the Unix epoch, in Unix milliseconds
// (ADR 0006 §5). The result is in UTC and never after now. every must be
// positive and offset in [0, every).
func periodStart(now time.Time, every, offset time.Duration) time.Time {
	e := every.Milliseconds()
	o := offset.Milliseconds()
	d := now.UnixMilli() - o
	n := d / e
	if d%e < 0 { // floor, not truncation, before the epoch
		n--
	}
	return time.UnixMilli(n*e + o).UTC()
}

// DailyOffset returns the offset from the Unix epoch, in [0, 24h), of a 24 h
// period that starts at start after midnight in loc, with loc's UTC offset
// at now (ADR 0006 §5). For Asia/Ho_Chi_Minh a start of 3 h gives 20 h and
// one of 6 h gives 23 h; for UTC the offset is start itself. loc must not be
// nil.
func DailyOffset(now time.Time, loc *time.Location, start time.Duration) time.Duration {
	_, secs := now.In(loc).Zone()
	off := (start - time.Duration(secs)*time.Second) % day
	if off < 0 {
		off += day
	}
	return off
}

// NextRun returns the start of the next period of a recurring kind,
// strictly after now. ok is false when the kind is not registered or not
// recurring.
func (s *Scheduler) NextRun(kind string, now time.Time) (next time.Time, ok bool) {
	s.mu.Lock()
	ks, found := s.kinds[kind]
	s.mu.Unlock()
	if !found || ks.kind.Every <= 0 {
		return time.Time{}, false
	}
	every := ks.kind.Every
	return periodStart(now, every, ks.kind.Offset).Add(every), true
}
