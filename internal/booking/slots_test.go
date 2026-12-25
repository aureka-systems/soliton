package booking

import (
	"testing"
	"time"
	_ "time/tzdata"
)

var vienna, _ = time.LoadLocation("Europe/Vienna")

func at(v string) time.Time {
	t, err := time.ParseInLocation("2006-01-02 15:04", v, vienna)
	if err != nil {
		panic(err)
	}
	return t
}

func cfg(t *testing.T, c *Config) *Config {
	t.Helper()
	if c.Services == nil {
		c.Services = []Service{{ID: "a", Title: "A", Minutes: 60, BufferMinutes: 15}}
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	return c
}

func times(c *Config, day string, now time.Time, busy ...Interval) (out []string) {
	for _, s := range c.DaySlots(&c.Services[0], at(day+" 00:00"), vienna, now, busy) {
		out = append(out, s.In(vienna).Format("15:04"))
	}
	return
}

func equal(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestSlots(t *testing.T) {
	now := at("2027-01-01 08:00")
	c := cfg(t, &Config{Hours: map[string][][2]string{"mon": {{"09:00", "12:00"}}},
		Closed: []Closed{{From: "2027-01-11", To: "2027-01-18"}},
		Extra:  []Extra{{Date: "2027-01-18", Hours: [][2]string{{"15:00", "16:00"}}}}})
	equal(t, times(c, "2027-01-04", now), "09:00", "09:30", "10:00", "10:30", "11:00")
	equal(t, times(c, "2027-01-05", now))
	equal(t, times(c, "2027-01-11", now))
	equal(t, times(c, "2027-01-18", now), "15:00")
	// Puffer zählt vor und nach dem belegten Termin.
	equal(t, times(c, "2027-01-04", now, Interval{at("2027-01-04 10:00"), at("2027-01-04 11:15")}))
	equal(t, times(c, "2027-01-04", now, Interval{at("2027-01-04 10:00"), at("2027-01-04 11:00")}), "11:00")
}

func TestNoticeAndHorizon(t *testing.T) {
	c := cfg(t, &Config{MinNoticeHours: 24, MaxDaysAhead: 7, Hours: map[string][][2]string{"mon": {{"09:00", "12:00"}}}})
	equal(t, times(c, "2027-01-04", at("2027-01-03 10:15")), "10:30", "11:00")
	equal(t, times(c, "2027-01-11", at("2027-01-03 10:15")))
	equal(t, times(c, "2027-01-11", at("2027-01-04 10:15")), "09:00", "09:30", "10:00", "10:30", "11:00")
}

func TestDaylightSaving(t *testing.T) {
	c := cfg(t, &Config{MaxDaysAhead: 366, Hours: map[string][][2]string{"sun": {{"01:00", "05:00"}}}, StepMinutes: 60})
	equal(t, times(c, "2027-03-28", at("2027-03-01 00:00")), "01:00", "03:00", "04:00")
	// Öffnungszeiten bleiben Ortszeit, vor wie nach der Umstellung.
	c = cfg(t, &Config{MaxDaysAhead: 366, Hours: map[string][][2]string{"mon": {{"09:00", "10:00"}}}})
	equal(t, times(c, "2027-03-22", at("2027-03-01 00:00")), "09:00")
	equal(t, times(c, "2027-03-29", at("2027-03-01 00:00")), "09:00")
}

func TestOffersRejectsInventedTimes(t *testing.T) {
	c := cfg(t, &Config{Hours: map[string][][2]string{"mon": {{"09:00", "12:00"}}}})
	now := at("2027-01-01 08:00")
	for v, want := range map[string]bool{"2027-01-04 09:30": true, "2027-01-04 09:10": false, "2027-01-04 11:30": false, "2027-01-05 09:00": false} {
		if got := c.Offers(&c.Services[0], at(v), vienna, now, nil); got != want {
			t.Errorf("%s: got %v", v, got)
		}
	}
}
