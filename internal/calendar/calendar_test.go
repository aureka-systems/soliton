package calendar

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	_ "time/tzdata"
)

func ics(events ...string) string {
	return "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:x\r\n" + strings.Join(events, "") + "END:VCALENDAR\r\n"
}

func ev(lines ...string) string {
	return "BEGIN:VEVENT\r\nDTSTAMP:20270101T000000Z\r\n" + strings.Join(lines, "\r\n") + "\r\nEND:VEVENT\r\n"
}

func TestParseBusy(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Vienna")
	from, to := time.Date(2027, 1, 1, 0, 0, 0, 0, loc), time.Date(2027, 2, 1, 0, 0, 0, 0, loc)
	for name, c := range map[string]struct {
		in   string
		want string
	}{
		"utc":        {ics(ev("UID:1", "DTSTART:20270104T080000Z", "DTEND:20270104T090000Z")), "04 09:00-10:00"},
		"outlook":    {ics(ev("UID:1", "DTSTART;TZID=W. Europe Standard Time:20270104T080000", "DTEND;TZID=W. Europe Standard Time:20270104T090000")), "04 08:00-09:00"},
		"unbekannt":  {ics(ev("UID:1", "DTSTART;TZID=Büro:20270104T080000", "DTEND;TZID=Büro:20270104T090000")), "04 08:00-09:00"},
		"ganztägig":  {ics(ev("UID:1", "DTSTART;VALUE=DATE:20270104", "DTEND;VALUE=DATE:20270106")), "04 00:00-00:00"},
		"dauer":      {ics(ev("UID:1", "DTSTART:20270104T080000Z", "DURATION:PT30M")), "04 09:00-09:30"},
		"frei":       {ics(ev("UID:1", "DTSTART:20270104T080000Z", "DTEND:20270104T090000Z", "TRANSP:TRANSPARENT")), ""},
		"abgesagt":   {ics(ev("UID:1", "DTSTART:20270104T080000Z", "DTEND:20270104T090000Z", "STATUS:CANCELLED")), ""},
		"eigener":    {ics(ev("UID:1@soliton", "DTSTART:20270104T080000Z", "DTEND:20270104T090000Z")), ""},
		"serie":      {ics(ev("UID:1", "DTSTART;TZID=Europe/Vienna:20261207T100000", "DTEND;TZID=Europe/Vienna:20261207T110000", "RRULE:FREQ=WEEKLY;UNTIL=20270119T000000Z", "EXDATE;TZID=Europe/Vienna:20261214T100000,20270111T100000")), "04 10:00-11:00 18 10:00-11:00"},
		"verschoben": {ics(ev("UID:1", "DTSTART:20270104T090000Z", "DTEND:20270104T100000Z", "RRULE:FREQ=WEEKLY;COUNT=2"), ev("UID:1", "RECURRENCE-ID:20270111T090000Z", "DTSTART:20270112T120000Z", "DTEND:20270112T130000Z")), "04 10:00-11:00 12 13:00-14:00"},
		"leer":       {"BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:x\r\nEND:VCALENDAR\r\n", ""},
	} {
		t.Run(name, func(t *testing.T) {
			l, err := ParseBusy(strings.NewReader(c.in), loc, from, to)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, i := range l {
				got = append(got, i.Start.In(loc).Format("02 15:04")+"-"+i.End.In(loc).Format("15:04"))
			}
			if g := strings.Join(got, " "); g != c.want {
				t.Errorf("got %q, want %q", g, c.want)
			}
		})
	}
}

func TestPrivateTargetsBlocked(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	if _, err := Client(false).Get(srv.URL); err == nil || !strings.Contains(err.Error(), "internen Netz") {
		t.Fatalf("internes Ziel wurde nicht gesperrt: %v", err)
	}
	if res, err := Client(true).Get(srv.URL); err != nil {
		t.Fatal(err)
	} else {
		res.Body.Close()
	}
}

func TestFeedKeepsLastStateAndTurnsStale(t *testing.T) {
	now, ok := time.Now(), true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !ok {
			w.WriteHeader(500)
			return
		}
		s := now.Add(48 * time.Hour).UTC()
		w.Write([]byte(ics(ev("UID:1", "DTSTART:"+s.Format("20060102T150405Z"), "DTEND:"+s.Add(time.Hour).Format("20060102T150405Z")))))
	}))
	defer srv.Close()
	f := NewFeeds([]string{srv.URL}, time.UTC, Client(true))
	if _, fresh := f.Busy(now); fresh {
		t.Fatal("ungelesener Kalender gilt als aktuell")
	}
	if err := f.Refresh(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	ok = false
	if err := f.Refresh(context.Background(), now); err == nil || strings.Contains(err.Error(), srv.URL) {
		t.Fatalf("Fehler fehlt oder verrät die Adresse: %v", err)
	}
	if l, fresh := f.Busy(now); len(l) != 1 || !fresh {
		t.Fatal("letzter Stand ging verloren")
	}
	if l, fresh := f.Busy(now.Add(3 * time.Hour)); len(l) != 1 || fresh {
		t.Fatal("veralteter Kalender gilt als aktuell")
	}
}
