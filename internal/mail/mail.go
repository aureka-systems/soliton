// Package mail baut und versendet einfache Textnachrichten.
package mail

import (
	"bytes"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type Message struct {
	FromName string `json:"fromName"`
	To       string `json:"to"`
	ReplyTo  string `json:"replyTo,omitempty"`
	Subject  string `json:"subject"`
	Text     string `json:"text"`
	ICS      []byte `json:"ics,omitempty"`
}

type Sender interface{ Send(*Message) error }

func Build(m *Message, from string) ([]byte, error) {
	to, err := mail.ParseAddress(m.To)
	if err != nil {
		return nil, err
	}
	id := make([]byte, 16)
	rand.Read(id)
	oneLine := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	var b bytes.Buffer
	h := func(k, v string) { fmt.Fprintf(&b, "%s: %s\r\n", k, v) }
	h("From", (&mail.Address{Name: oneLine(m.FromName), Address: from}).String())
	h("To", to.String())
	if m.ReplyTo != "" {
		r, err := mail.ParseAddress(m.ReplyTo)
		if err != nil {
			return nil, err
		}
		h("Reply-To", r.String())
	}
	h("Subject", mime.QEncoding.Encode("utf-8", oneLine(m.Subject)))
	h("Date", time.Now().Format(time.RFC1123Z))
	h("Message-ID", "<"+hex.EncodeToString(id)+"@"+from[strings.LastIndex(from, "@")+1:]+">")
	h("Auto-Submitted", "auto-generated")
	h("MIME-Version", "1.0")
	text := func() error {
		b.WriteString("Content-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")
		w := quotedprintable.NewWriter(&b)
		if _, err := w.Write([]byte(strings.ReplaceAll(strings.ReplaceAll(m.Text, "\r\n", "\n"), "\n", "\r\n"))); err != nil {
			return err
		}
		return w.Close()
	}
	if m.ICS == nil {
		err := text()
		return b.Bytes(), err
	}
	boundary := "soliton" + hex.EncodeToString(id)
	h("Content-Type", `multipart/mixed; boundary="`+boundary+`"`)
	b.WriteString("\r\n--" + boundary + "\r\n")
	if err := text(); err != nil {
		return nil, err
	}
	b.WriteString("\r\n--" + boundary + "\r\nContent-Type: text/calendar; charset=utf-8; name=\"termin.ics\"\r\nContent-Disposition: attachment; filename=\"termin.ics\"\r\nContent-Transfer-Encoding: base64\r\n\r\n")
	enc := base64.StdEncoding.EncodeToString(m.ICS)
	for len(enc) > 76 {
		b.WriteString(enc[:76] + "\r\n")
		enc = enc[76:]
	}
	b.WriteString(enc + "\r\n--" + boundary + "--\r\n")
	return b.Bytes(), nil
}

// SMTP versendet nur verschlüsselt: Port 465 mit TLS, sonst STARTTLS.
type SMTP struct{ Host, Port, User, Password, From string }

func (s *SMTP) Send(m *Message) error {
	raw, err := Build(m, s.From)
	if err != nil {
		return err
	}
	conf := &tls.Config{ServerName: s.Host, MinVersion: tls.VersionTLS12}
	addr := net.JoinHostPort(s.Host, s.Port)
	d := &net.Dialer{Timeout: 15 * time.Second}
	var conn net.Conn
	if s.Port == "465" {
		conn, err = tls.DialWithDialer(d, "tcp", addr, conf)
	} else {
		conn, err = d.Dial("tcp", addr)
	}
	if err != nil {
		return err
	}
	conn.SetDeadline(time.Now().Add(time.Minute))
	c, err := smtp.NewClient(conn, s.Host)
	if err != nil {
		conn.Close()
		return err
	}
	defer c.Close()
	if s.Port != "465" {
		if err := c.StartTLS(conf); err != nil {
			return err
		}
	}
	if s.User != "" {
		if err := c.Auth(smtp.PlainAuth("", s.User, s.Password, s.Host)); err != nil {
			return err
		}
	}
	if err := errors.Join(c.Mail(s.From), c.Rcpt(m.To)); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(raw); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	c.Quit() // Die Nachricht ist angenommen; ein Fehler hier darf nicht doppelt senden.
	return nil
}

// Folder legt Nachrichten als .eml ab. Nur für die lokale Entwicklung.
type Folder string

func (f Folder) Send(m *Message) error {
	raw, err := Build(m, "soliton@localhost")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(string(f), 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(string(f), time.Now().Format("20060102-150405.000000")+".eml"), raw, 0o600)
}
