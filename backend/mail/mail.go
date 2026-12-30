// Package mail renders the plan's emails: an HTML body with a plain-text
// alternative, assembled into a MIME message ready for smtp.SendMail.
package mail

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"embed"
	"encoding/hex"
	"fmt"
	htmltemplate "html/template"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/smtp"
	"net/textproto"
	"net/url"
	"regexp"
	"strings"
	texttemplate "text/template"

	"git.jordanbonecutter.com/bibleplan/backend/calendar"
)

const PlanDays = len(calendar.MCheyne)

//go:embed templates
var templateFS embed.FS

var (
	htmlTemplates = htmltemplate.Must(htmltemplate.ParseFS(templateFS, "templates/*.html"))
	textTemplates = texttemplate.Must(texttemplate.ParseFS(templateFS, "templates/*.txt"))
)

// Message is a rendered email, before addressing.
type Message struct {
	Subject string
	Text    string
	HTML    string
	// Unsubscribe, if set, is a link that cancels the reader's plan when a
	// mail client POSTs to it. It becomes the List-Unsubscribe header, which
	// mail clients show as their own unsubscribe button.
	Unsubscribe string
}

type site struct {
	Link string // full URL, used for hrefs
	Name string // what the link reads as, e.g. the bare hostname
}

type data struct {
	Subject   string
	Preheader string
	Day       int
	Total     int
	Percent   int // of the plan completed, for the progress rule
	Remainder int
	Passages  []string
	Site      site
	// CancelLink opens the site's cancel page for this reader; may be empty.
	CancelLink string
	// ConfirmLink finishes a sign-up; set only on the confirmation email.
	ConfirmLink string
}

// SMTP is the account the emails are sent from.
type SMTP struct {
	User, Password, Addr, Host string
}

// Send delivers m to one reader.
func (s SMTP) Send(to string, m Message) error {
	data, err := m.Bytes(s.User, to)
	if err != nil {
		return err
	}
	return smtp.SendMail(s.Addr, smtp.PlainAuth("", s.User, s.Password, s.Host), s.User, []string{to}, data)
}

// Session is one signed-in connection that any number of messages can be
// sent over. Mail providers limit how often an account may sign in, so a
// batch of emails should share a session.
type Session struct {
	from   string
	client *smtp.Client
}

// Dial connects and signs in.
func (s SMTP) Dial() (*Session, error) {
	client, err := smtp.Dial(s.Addr)
	if err != nil {
		return nil, err
	}
	if ok, _ := client.Extension("STARTTLS"); ok {
		if err := client.StartTLS(&tls.Config{ServerName: s.Host}); err != nil {
			client.Close()
			return nil, err
		}
	}
	if err := client.Auth(smtp.PlainAuth("", s.User, s.Password, s.Host)); err != nil {
		client.Close()
		return nil, err
	}
	return &Session{from: s.User, client: client}, nil
}

// Send delivers m to one reader. After an error the session can still be
// used for the next message, unless the connection itself has gone.
func (s *Session) Send(to string, m Message) error {
	data, err := m.Bytes(s.from, to)
	if err != nil {
		return err
	}
	if err := s.send(to, data); err != nil {
		s.client.Reset()
		return err
	}
	return nil
}

func (s *Session) send(to string, data []byte) error {
	if err := s.client.Mail(s.from); err != nil {
		return err
	}
	if err := s.client.Rcpt(to); err != nil {
		return err
	}
	w, err := s.client.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(data); err != nil {
		return err
	}
	return w.Close()
}

// Close signs out.
func (s *Session) Close() error {
	return s.client.Quit()
}

// UnsubscribeToken proves an unsubscribe link was made by us for this reader.
func UnsubscribeToken(secret, email string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(email))
	return hex.EncodeToString(mac.Sum(nil))[:32]
}

// ValidUnsubscribeToken reports whether token is the one for email.
func ValidUnsubscribeToken(secret, email, token string) bool {
	return secret != "" && hmac.Equal([]byte(token), []byte(UnsubscribeToken(secret, email)))
}

// UnsubscribeLink is the API address that cancels one reader's plan, for
// Message.Unsubscribe. It is empty without a site link or a secret.
func UnsubscribeLink(siteLink, secret, email string) string {
	u, err := url.Parse(siteLink)
	if err != nil || u.Host == "" || secret == "" || email == "" {
		return ""
	}
	u = u.JoinPath("api/v1/unsubscribe")
	u.RawQuery = url.Values{"email": {email}, "token": {UnsubscribeToken(secret, email)}}.Encode()
	return u.String()
}

// Daily renders the readings for the given day of the plan (1-based).
// siteLink is where the reader signed up; it may be empty. to is the reader's
// address, used for the link that cancels their plan.
func Daily(day int, passages [4]calendar.Passage, siteLink, to string) (Message, error) {
	pretty := make([]string, len(passages))
	for i, p := range passages {
		pretty[i] = prettyPassage(p)
	}

	var preheader string
	switch left := PlanDays - day; {
	case left <= 0:
		preheader = "The last day of the plan."
	case left == 1:
		preheader = "One day to go."
	default:
		preheader = fmt.Sprintf("%d days to go.", left)
	}

	d := newData(day, siteLink)
	d.Subject = fmt.Sprintf("Day %d: %s", day, strings.Join(pretty, " · "))
	d.Preheader = preheader
	d.Passages = pretty
	d.CancelLink = cancelLink(siteLink, to)
	return render("daily", d)
}

// Congrats renders the email sent once a reader has finished the plan.
// renewLink is where they can sign up for another year; it may be empty.
func Congrats(renewLink string) (Message, error) {
	d := newData(PlanDays, renewLink)
	d.Subject = "You’ve finished your Bible reading plan"
	d.Preheader = "The whole Bible, read through in a year."
	return render("congrats", d)
}

// Confirm renders the email that asks a new reader to confirm their address.
// Nothing else is sent to them until they open the link, which carries token
// to the site's confirm page.
func Confirm(siteLink, token string) (Message, error) {
	u, err := url.Parse(siteLink)
	if err != nil || u.Host == "" {
		return Message{}, fmt.Errorf("mail: confirmation needs a site link, got %q", siteLink)
	}
	q := u.Query()
	q.Set("confirm", token)
	u.RawQuery = q.Encode()

	d := newData(1, siteLink)
	d.Subject = "Confirm your Bible reading plan"
	d.Preheader = "One click and your daily readings begin."
	d.ConfirmLink = u.String()
	return render("confirm", d)
}

// Bytes assembles the message as multipart/alternative, plain text first so
// that clients prefer the HTML part.
func (m Message) Bytes(from, to string) ([]byte, error) {
	var buf bytes.Buffer
	parts := multipart.NewWriter(&buf)

	fmt.Fprintf(&buf, "From: %s\r\n", from)
	fmt.Fprintf(&buf, "To: %s\r\n", to)
	fmt.Fprintf(&buf, "Subject: %s\r\n", mime.QEncoding.Encode("utf-8", m.Subject))
	if m.Unsubscribe != "" {
		fmt.Fprintf(&buf, "List-Unsubscribe: <%s>\r\n", m.Unsubscribe)
		fmt.Fprintf(&buf, "List-Unsubscribe-Post: List-Unsubscribe=One-Click\r\n")
	}
	fmt.Fprintf(&buf, "MIME-Version: 1.0\r\n")
	fmt.Fprintf(&buf, "Content-Type: multipart/alternative; boundary=%q\r\n\r\n", parts.Boundary())

	for _, part := range []struct{ contentType, body string }{
		{"text/plain; charset=utf-8", m.Text},
		{"text/html; charset=utf-8", m.HTML},
	} {
		w, err := parts.CreatePart(textproto.MIMEHeader{
			"Content-Type":              {part.contentType},
			"Content-Transfer-Encoding": {"quoted-printable"},
		})
		if err != nil {
			return nil, err
		}
		qp := quotedprintable.NewWriter(w)
		if _, err := qp.Write([]byte(part.body)); err != nil {
			return nil, err
		}
		if err := qp.Close(); err != nil {
			return nil, err
		}
	}

	if err := parts.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// cancelLink points at the site's cancel page for one reader, which asks them
// to confirm before anything is deleted.
func cancelLink(siteLink, to string) string {
	u, err := url.Parse(siteLink)
	if err != nil || u.Host == "" || to == "" {
		return ""
	}
	q := u.Query()
	q.Set("cancel", to)
	u.RawQuery = q.Encode()
	return u.String()
}

func newData(day int, siteLink string) data {
	day = min(max(day, 1), PlanDays)
	// Round up so the rule shows a sliver on day one, but only fills on the last.
	percent := (day*100 + PlanDays - 1) / PlanDays
	if day < PlanDays {
		percent = min(percent, 99)
	}

	d := data{
		Day:       day,
		Total:     PlanDays,
		Percent:   percent,
		Remainder: 100 - percent,
		Site:      site{Link: siteLink, Name: siteLink},
	}
	if u, err := url.Parse(siteLink); err == nil && u.Host != "" {
		d.Site.Name = u.Host
	}
	return d
}

func render(name string, d data) (Message, error) {
	var html, text bytes.Buffer
	if err := htmlTemplates.ExecuteTemplate(&html, name+".html", d); err != nil {
		return Message{}, err
	}
	if err := textTemplates.ExecuteTemplate(&text, name+".txt", d); err != nil {
		return Message{}, err
	}
	return Message{Subject: d.Subject, Text: text.String(), HTML: html.String()}, nil
}

// The calendar separates chapters as both "1,2" and "1 &2".
var chapterSeparator = regexp.MustCompile(`\s*[,&]\s*`)

// prettyPassage turns "Isaiah 9:7-21,10:1-4" into "Isaiah 9:7–21, 10:1–4"
// and "Psalms 1 &2" into "Psalms 1, 2".
func prettyPassage(p calendar.Passage) string {
	s := chapterSeparator.ReplaceAllString(string(p), ", ")
	return strings.ReplaceAll(s, "-", "–")
}
