// Package calendar verbindet Soliton mit fremden Kalendern: belegte Zeiten lesen
// (iCal), Termine ausgeben (iCal-Feed, Mailanhang) und eintragen (CalDAV).
package calendar

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"time"

	ical "github.com/emersion/go-ical"

	"github.com/aureka-systems/soliton/internal/booking"
)

const UIDSuffix = "@soliton"

type Event struct {
	ID, Summary, Description, Location string
	Start, End, Stamp                  time.Time
	Tentative, Cancelled               bool
	Sequence                           int
}

func Encode(name string, events []Event) ([]byte, error) {
	cal := ical.NewCalendar()
	cal.Props.SetText(ical.PropVersion, "2.0")
	cal.Props.SetText(ical.PropProductID, "-//Aureka//Soliton//DE")
	if name != "" {
		cal.Props.SetText("X-WR-CALNAME", name)
	}
	if len(events) == 0 {
		// go-ical lehnt leere Kalender ab, ein leerer Feed ist aber normal.
		return []byte("BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Aureka//Soliton//DE\r\nEND:VCALENDAR\r\n"), nil
	}
	for _, e := range events {
		ev := ical.NewEvent()
		ev.Props.SetText(ical.PropUID, e.ID+UIDSuffix)
		ev.Props.SetDateTime(ical.PropDateTimeStamp, e.Stamp.UTC())
		ev.Props.SetDateTime(ical.PropDateTimeStart, e.Start.UTC())
		ev.Props.SetDateTime(ical.PropDateTimeEnd, e.End.UTC())
		ev.Props.SetText(ical.PropSummary, e.Summary)
		seq := ical.NewProp(ical.PropSequence)
		seq.Value = fmt.Sprint(e.Sequence)
		ev.Props.Set(seq)
		if e.Description != "" {
			ev.Props.SetText(ical.PropDescription, e.Description)
		}
		if e.Location != "" {
			ev.Props.SetText(ical.PropLocation, e.Location)
		}
		switch {
		case e.Cancelled:
			ev.SetStatus(ical.EventCancelled)
		case e.Tentative:
			ev.SetStatus(ical.EventTentative)
		default:
			ev.SetStatus(ical.EventConfirmed)
		}
		cal.Children = append(cal.Children, ev.Component)
	}
	var b bytes.Buffer
	err := ical.NewEncoder(&b).Encode(cal)
	return b.Bytes(), err
}

// Outlook und Exchange schreiben Windows-Namen statt IANA-Zeitzonen.
var windowsZones = map[string]string{
	"W. Europe Standard Time": "Europe/Berlin", "Central Europe Standard Time": "Europe/Budapest",
	"Central European Standard Time": "Europe/Warsaw", "Romance Standard Time": "Europe/Paris",
	"GMT Standard Time": "Europe/London", "Greenwich Standard Time": "Atlantic/Reykjavik",
	"E. Europe Standard Time": "Europe/Chisinau", "GTB Standard Time": "Europe/Bucharest",
	"FLE Standard Time": "Europe/Kiev", "Turkey Standard Time": "Europe/Istanbul",
	"Eastern Standard Time": "America/New_York", "Central Standard Time": "America/Chicago",
	"Pacific Standard Time": "America/Los_Angeles", "UTC": "UTC",
}

// splitDates zerlegt "EXDATE:a,b" in einzelne Einträge, wie go-ical sie erwartet.
func splitDates(c *ical.Component) {
	for _, name := range []string{ical.PropExceptionDates, ical.PropRecurrenceDates} {
		var out []ical.Prop
		for _, p := range c.Props[name] {
			for _, v := range strings.Split(p.Value, ",") {
				q := p
				q.Value = v
				out = append(out, q)
			}
		}
		if out != nil {
			c.Props[name] = out
		}
	}
}

func fixZones(c *ical.Component, fallback string) {
	for _, props := range c.Props {
		for i := range props {
			tz := props[i].Params.Get("TZID")
			if tz == "" {
				continue
			}
			if w := windowsZones[tz]; w != "" {
				tz = w
			}
			if _, err := time.LoadLocation(tz); err != nil {
				tz = fallback
			}
			props[i].Params.Set("TZID", tz)
		}
	}
}

// ParseBusy liest belegte Zeiten zwischen from und to, inklusive Serienterminen,
// Ausnahmen und verschobenen Einzelterminen. Titel und Texte werden verworfen.
func ParseBusy(r io.Reader, loc *time.Location, from, to time.Time) ([]booking.Interval, error) {
	cal, err := ical.NewDecoder(r).Decode()
	if err != nil {
		return nil, err
	}
	moved := map[string]map[int64]bool{} // UID → Startzeiten, die ein Einzeltermin ersetzt
	events := cal.Events()
	for _, e := range events {
		fixZones(e.Component, loc.String())
		splitDates(e.Component)
		if e.Props.Get(ical.PropRecurrenceID) != nil {
			t, err := e.Props.DateTime(ical.PropRecurrenceID, loc)
			if err != nil {
				return nil, err
			}
			uid, _ := e.Props.Text(ical.PropUID)
			if moved[uid] == nil {
				moved[uid] = map[int64]bool{}
			}
			moved[uid][t.Unix()] = true
		}
	}
	var out []booking.Interval
	for _, e := range events {
		uid, _ := e.Props.Text(ical.PropUID)
		transp, _ := e.Props.Text(ical.PropTransparency)
		status, _ := e.Props.Text(ical.PropStatus)
		// Eigene Termine kennt Soliton schon; sie würden nach einer Absage nachhängen.
		if strings.HasSuffix(uid, UIDSuffix) || strings.EqualFold(transp, "TRANSPARENT") || strings.EqualFold(status, "CANCELLED") {
			continue
		}
		start, err := e.DateTimeStart(loc)
		if err != nil {
			return nil, fmt.Errorf("Termin %s: %w", uid, err)
		}
		end, err := e.DateTimeEnd(loc)
		if err != nil {
			return nil, fmt.Errorf("Termin %s: %w", uid, err)
		}
		dur := end.Sub(start)
		allDay := e.Props.Get(ical.PropDateTimeStart).ValueType() == ical.ValueDate
		days := int(end.Sub(start).Hours()/24 + 0.5)
		add := func(s time.Time) {
			en := s.Add(dur)
			if allDay { // Tage zählen, nicht Stunden: am Umstellungstag hat ein Tag 23 oder 25
				en = time.Date(s.Year(), s.Month(), s.Day()+max(1, days), 0, 0, 0, 0, loc)
			}
			if s.Before(to) && en.After(from) {
				out = append(out, booking.Interval{Start: s, End: en})
			}
		}
		isMoved := e.Props.Get(ical.PropRecurrenceID) != nil
		set, err := e.RecurrenceSet(loc)
		if err != nil {
			return nil, fmt.Errorf("Termin %s: %w", uid, err)
		}
		if set == nil || isMoved {
			add(start)
			continue
		}
		for _, s := range set.Between(from.Add(-dur-25*time.Hour), to, true) {
			if !moved[uid][s.Unix()] {
				add(s)
			}
		}
	}
	return out, nil
}
