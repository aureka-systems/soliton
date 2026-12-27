// Package store hält Buchungen, Nachrichten und ausstehende Zustellungen.
// Jede Site hat ihre eigene Datei. Export, Backup und Löschung eines Kunden
// betreffen dadurch nie die Daten eines anderen.
package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/aureka-systems/soliton/internal/booking"
)

const (
	Pending   = "pending"
	Confirmed = "confirmed"
	Declined  = "declined"
	Cancelled = "cancelled"
)

var (
	ErrTaken    = errors.New("Termin ist nicht mehr frei")
	ErrTooMany  = errors.New("zu viele offene Termine")
	ErrNotFound = errors.New("Termin nicht gefunden")
	ErrState    = errors.New("Statuswechsel ist nicht möglich")
)

type Store struct{ db *sql.DB }

type Booking struct {
	ID       string
	Service  string
	Title    string
	Start    time.Time
	End      time.Time
	BlockEnd time.Time
	Status   string
	Name     string
	Email    string
	Phone    string
	Note     string
	Created  time.Time
	Updated  time.Time
	Sequence int
}

func (b *Booking) Active() bool { return b.Status == Pending || b.Status == Confirmed }

type Message struct {
	ID, Name, Email, Phone, Text string
	Created                      time.Time
}

type Job struct {
	ID       int64
	Kind     string
	Payload  []byte
	Attempts int
}

func NewID() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=secure_delete(1)&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`
CREATE TABLE IF NOT EXISTS bookings(
  id TEXT PRIMARY KEY, service TEXT NOT NULL, title TEXT NOT NULL,
  start INTEGER NOT NULL, end INTEGER NOT NULL, block_end INTEGER NOT NULL, status TEXT NOT NULL,
  name TEXT NOT NULL, email TEXT NOT NULL, phone TEXT NOT NULL, note TEXT NOT NULL,
  created INTEGER NOT NULL, updated INTEGER NOT NULL, sequence INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS bookings_time ON bookings(start, block_end);
CREATE TABLE IF NOT EXISTS messages(
  id TEXT PRIMARY KEY, name TEXT NOT NULL, email TEXT NOT NULL, phone TEXT NOT NULL,
  text TEXT NOT NULL, created INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS jobs(
  id INTEGER PRIMARY KEY, kind TEXT NOT NULL, payload BLOB NOT NULL, attempts INTEGER NOT NULL DEFAULT 0,
  next INTEGER NOT NULL, created INTEGER NOT NULL, failed INTEGER NOT NULL DEFAULT 0, error TEXT NOT NULL DEFAULT '');`)
	if err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db}, nil
}

func (s *Store) Close() error { return s.db.Close() }
func (s *Store) Ping() error  { return s.db.Ping() }

const cols = `id,service,title,start,end,block_end,status,name,email,phone,note,created,updated,sequence`

func scan(r interface{ Scan(...any) error }) (*Booking, error) {
	var b Booking
	var st, en, bl, cr, up int64
	err := r.Scan(&b.ID, &b.Service, &b.Title, &st, &en, &bl, &b.Status, &b.Name, &b.Email, &b.Phone, &b.Note, &cr, &up, &b.Sequence)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	b.Start, b.End, b.BlockEnd = time.Unix(st, 0).UTC(), time.Unix(en, 0).UTC(), time.Unix(bl, 0).UTC()
	b.Created, b.Updated = time.Unix(cr, 0).UTC(), time.Unix(up, 0).UTC()
	return &b, err
}

// NewJob beschreibt eine Zustellung, die in derselben Transaktion entsteht.
type NewJob struct {
	Kind    string
	Payload any
}

func addJobs(tx *sql.Tx, now time.Time, jobs []NewJob) error {
	for _, j := range jobs {
		p, err := json.Marshal(j.Payload)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO jobs(kind,payload,next,created) VALUES(?,?,?,?)`, j.Kind, p, now.Unix(), now.Unix()); err != nil {
			return err
		}
	}
	return nil
}

// Create legt einen Termin an, sofern die Zeit noch frei ist. Prüfung und
// Eintrag laufen in einer Transaktion, zwei gleichzeitige Buchungen können
// denselben Platz daher nicht beide bekommen.
func (s *Store) Create(b *Booking, maxOpen int, jobs []NewJob) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRow(`SELECT count(*) FROM bookings WHERE status IN('pending','confirmed') AND start < ? AND block_end > ?`,
		b.BlockEnd.Unix(), b.Start.Unix()).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return ErrTaken
	}
	if err := tx.QueryRow(`SELECT count(*) FROM bookings WHERE status IN('pending','confirmed') AND start > ? AND lower(email)=?`,
		b.Created.Unix(), strings.ToLower(b.Email)).Scan(&n); err != nil {
		return err
	}
	if n >= maxOpen {
		return ErrTooMany
	}
	if _, err := tx.Exec(`INSERT INTO bookings(`+cols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,0)`,
		b.ID, b.Service, b.Title, b.Start.Unix(), b.End.Unix(), b.BlockEnd.Unix(), b.Status, b.Name, b.Email, b.Phone, b.Note,
		b.Created.Unix(), b.Created.Unix()); err != nil {
		return err
	}
	if err := addJobs(tx, b.Created, jobs); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) Get(id string) (*Booking, error) {
	return scan(s.db.QueryRow(`SELECT `+cols+` FROM bookings WHERE id=?`, id))
}

// SetStatus wechselt den Status und legt die Folgezustellungen an.
func (s *Store) SetStatus(id, status string, now time.Time, jobs func(*Booking) []NewJob) (*Booking, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	b, err := scan(tx.QueryRow(`SELECT `+cols+` FROM bookings WHERE id=?`, id))
	if err != nil {
		return nil, err
	}
	ok := b.Status == Pending && (status == Confirmed || status == Declined || status == Cancelled) ||
		b.Status == Confirmed && status == Cancelled
	if !ok || !b.Start.After(now) {
		return b, ErrState
	}
	b.Status, b.Updated, b.Sequence = status, now, b.Sequence+1
	if _, err := tx.Exec(`UPDATE bookings SET status=?, updated=?, sequence=? WHERE id=?`, status, now.Unix(), b.Sequence, id); err != nil {
		return nil, err
	}
	if err := addJobs(tx, now, jobs(b)); err != nil {
		return nil, err
	}
	return b, tx.Commit()
}

func (s *Store) List(from, to time.Time) ([]*Booking, error) {
	rows, err := s.db.Query(`SELECT `+cols+` FROM bookings WHERE start < ? AND block_end > ? ORDER BY start LIMIT 5000`, to.Unix(), from.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Booking{}
	for rows.Next() {
		b, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *Store) Busy(from, to time.Time) ([]booking.Interval, error) {
	l, err := s.List(from, to)
	if err != nil {
		return nil, err
	}
	var out []booking.Interval
	for _, b := range l {
		if b.Active() {
			out = append(out, booking.Interval{Start: b.Start, End: b.BlockEnd})
		}
	}
	return out, nil
}

func (s *Store) AddMessage(m *Message, jobs []NewJob) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO messages VALUES(?,?,?,?,?,?)`, m.ID, m.Name, m.Email, m.Phone, m.Text, m.Created.Unix()); err != nil {
		return err
	}
	if err := addJobs(tx, m.Created, jobs); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) DueJobs(now time.Time) ([]Job, error) {
	rows, err := s.db.Query(`SELECT id,kind,payload,attempts FROM jobs WHERE failed=0 AND next<=? ORDER BY id LIMIT 20`, now.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		var j Job
		if err := rows.Scan(&j.ID, &j.Kind, &j.Payload, &j.Attempts); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// JobDone löscht eine erledigte Zustellung samt der darin enthaltenen Daten.
func (s *Store) JobDone(id int64) error {
	_, err := s.db.Exec(`DELETE FROM jobs WHERE id=?`, id)
	return err
}

const maxAttempts = 12

// JobFailed plant den nächsten Versuch mit wachsendem Abstand (1 min bis 6 h).
func (s *Store) JobFailed(j Job, now time.Time, cause error) (gaveUp bool, err error) {
	wait := min(time.Minute<<min(j.Attempts, 10), 6*time.Hour)
	gaveUp = j.Attempts+1 >= maxAttempts
	_, err = s.db.Exec(`UPDATE jobs SET attempts=attempts+1, next=?, failed=?, error=? WHERE id=?`, now.Add(wait).Unix(), gaveUp, cause.Error(), j.ID)
	return gaveUp, err
}

func (s *Store) FailedJobs() (n int, err error) {
	err = s.db.QueryRow(`SELECT count(*) FROM jobs WHERE failed=1`).Scan(&n)
	return
}

// RetryFailed stellt endgültig gescheiterte Zustellungen erneut an.
func (s *Store) RetryFailed(now time.Time) (int64, error) {
	r, err := s.db.Exec(`UPDATE jobs SET failed=0, attempts=0, next=? WHERE failed=1`, now.Unix())
	if err != nil {
		return 0, err
	}
	return r.RowsAffected()
}

// Purge setzt die Löschfristen durch.
func (s *Store) Purge(now time.Time, messageDays, bookingDays int) error {
	msg, bk := now.AddDate(0, 0, -messageDays).Unix(), now.AddDate(0, 0, -bookingDays).Unix()
	_, err1 := s.db.Exec(`DELETE FROM messages WHERE created < ?`, msg)
	_, err2 := s.db.Exec(`DELETE FROM bookings WHERE end < ?`, bk)
	_, err3 := s.db.Exec(`DELETE FROM jobs WHERE failed=1 AND created < ?`, now.AddDate(0, 0, -min(messageDays, bookingDays)).Unix())
	return errors.Join(err1, err2, err3)
}
