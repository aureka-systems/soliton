package booking

import (
	"time"
)

type Interval struct{ Start, End time.Time }

func (i Interval) Overlaps(o Interval) bool { return i.Start.Before(o.End) && o.Start.Before(i.End) }

// windows liefert die Öffnungsfenster eines Kalendertags in Ortszeit.
func (c *Config) windows(y int, m time.Month, d int, loc *time.Location) []Interval {
	day := time.Date(y, m, d, 12, 0, 0, 0, time.UTC)
	key := day.Format(time.DateOnly)
	var hours [][2]string
	for name, wd := range weekdays {
		if wd == day.Weekday() {
			hours = c.Hours[name]
		}
	}
	for _, x := range c.Closed {
		if key >= x.From && key <= x.To {
			hours = nil
		}
	}
	// Ein Sondertermin gilt auch innerhalb einer Schließzeit.
	for _, x := range c.Extra {
		if x.Date == key {
			hours = x.Hours
		}
	}
	var out []Interval
	for _, h := range hours {
		a, _ := clock(h[0])
		b, _ := clock(h[1])
		out = append(out, Interval{time.Date(y, m, d, 0, a, 0, 0, loc), time.Date(y, m, d, 0, b, 0, 0, loc)})
	}
	return out
}

// Block ist die Zeit, die ein Termin samt Puffer belegt.
func (s *Service) Block(start time.Time) Interval {
	return Interval{start, start.Add(time.Duration(s.Minutes+s.BufferMinutes) * time.Minute)}
}

// DaySlots berechnet die freien Startzeiten eines Tages.
func (c *Config) DaySlots(s *Service, date time.Time, loc *time.Location, now time.Time, busy []Interval) []time.Time {
	out := []time.Time{}
	y, m, d := date.Date()
	n := now.In(loc)
	earliest := now.Add(time.Duration(c.MinNoticeHours) * time.Hour)
	horizon := time.Date(n.Year(), n.Month(), n.Day()+c.MaxDaysAhead+1, 0, 0, 0, 0, loc)
	length := time.Duration(s.Minutes) * time.Minute
	for _, w := range c.windows(y, m, d, loc) {
	next:
		for t := w.Start; !t.Add(length).After(w.End); t = t.Add(time.Duration(c.StepMinutes) * time.Minute) {
			if !t.After(now) || t.Before(earliest) || !t.Before(horizon) {
				continue
			}
			for _, b := range busy {
				if s.Block(t).Overlaps(b) {
					continue next
				}
			}
			out = append(out, t)
		}
	}
	return out
}

// Offers prüft, ob ein Start genau einem angebotenen freien Termin entspricht.
func (c *Config) Offers(s *Service, start time.Time, loc *time.Location, now time.Time, busy []Interval) bool {
	for _, t := range c.DaySlots(s, start.In(loc), loc, now, busy) {
		if t.Equal(start) {
			return true
		}
	}
	return false
}
