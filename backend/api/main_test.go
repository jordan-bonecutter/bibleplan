package main

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"git.jordanbonecutter.com/bibleplan/backend/mail"
	. "github.com/workspace-9/erk"
)

type sent struct {
	to  string
	msg mail.Message
}

type fixture struct {
	t       *testing.T
	s       *server
	handler http.Handler
	now     time.Time
	outbox  []sent
	sendErr error
}

func newFixture(t *testing.T) *fixture {
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	setupDb(db)

	f := &fixture{t: t, now: time.Now()}
	f.s = &server{
		db:   db,
		site: "https://bibleplan.example.com/",
		send: func(to string, msg mail.Message) error {
			if f.sendErr != nil {
				return f.sendErr
			}
			f.outbox = append(f.outbox, sent{to, msg})
			return nil
		},
		now:     func() time.Time { return f.now },
		secret:  "s3cret",
		captcha: newCaptcha(),
	}
	f.handler = PanicHandler(f.s.routes())
	return f
}

func (f *fixture) do(method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
	return w
}

// signUp submits the form as a person would, with the code read correctly.
func (f *fixture) signUp(email string) *httptest.ResponseRecorder {
	token, code, err := f.s.captcha.issueCode(f.now)
	if err != nil {
		f.t.Fatal(err)
	}
	return f.signUpWith(email, token, code)
}

func (f *fixture) signUpWith(email, captcha, code string) *httptest.ResponseRecorder {
	return f.do("PUT", "/api/v1/plan", fmt.Sprintf(`{"email":%q,"startDay":%q,"elapsed":20000,"captcha":%q,"code":%q}`,
		email, f.now.Format(time.RFC3339), captcha, code))
}

func (f *fixture) confirm(token string) *httptest.ResponseRecorder {
	return f.do("POST", "/api/v1/plan/confirm", fmt.Sprintf(`{"token":%q}`, token))
}

var confirmLink = regexp.MustCompile(`https://\S+\?confirm=[0-9a-f]+`)

// lastToken pulls the token out of the newest confirmation email.
func (f *fixture) lastToken() string {
	f.t.Helper()
	if len(f.outbox) == 0 {
		f.t.Fatal("no email was sent")
	}
	u, err := url.Parse(confirmLink.FindString(f.outbox[len(f.outbox)-1].msg.Text))
	if err != nil || u.Query().Get("confirm") == "" {
		f.t.Fatalf("no confirmation link in the email: %v", err)
	}
	return u.Query().Get("confirm")
}

func (f *fixture) subscribers() int {
	f.t.Helper()
	var n int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM subscribers`).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func TestSignUpNeedsConfirmation(t *testing.T) {
	f := newFixture(t)

	if w := f.signUp("reader@example.com"); w.Code != http.StatusOK {
		t.Fatalf("sign-up: %d %s", w.Code, w.Body)
	}
	if n := f.subscribers(); n != 0 {
		t.Fatalf("%d subscribers before confirming, want 0", n)
	}
	if len(f.outbox) != 1 || f.outbox[0].to != "reader@example.com" {
		t.Fatalf("outbox = %+v, want one email to the reader", f.outbox)
	}

	token := f.lastToken()
	w := f.confirm(token)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"email":"reader@example.com"`) {
		t.Fatalf("confirm: %d %s", w.Code, w.Body)
	}
	if n := f.subscribers(); n != 1 {
		t.Fatalf("%d subscribers after confirming, want 1", n)
	}
	if w := f.confirm(token); w.Code != http.StatusBadRequest {
		t.Errorf("reusing a link: %d, want 400", w.Code)
	}
}

func TestConfirmRejectsUnknownAndExpiredLinks(t *testing.T) {
	f := newFixture(t)

	if w := f.confirm("nope"); w.Code != http.StatusBadRequest {
		t.Errorf("unknown token: %d, want 400", w.Code)
	}

	f.signUp("reader@example.com")
	token := f.lastToken()
	f.now = f.now.Add(confirmWindow + time.Minute)
	if w := f.confirm(token); w.Code != http.StatusBadRequest {
		t.Errorf("expired token: %d, want 400", w.Code)
	}
	if n := f.subscribers(); n != 0 {
		t.Errorf("%d subscribers, want 0", n)
	}
}

func TestOneConfirmationPerAddressPerCooldown(t *testing.T) {
	f := newFixture(t)

	f.signUp("reader@example.com")
	if w := f.signUp("reader@example.com"); w.Code != http.StatusTooManyRequests {
		t.Errorf("second sign-up: %d, want 429", w.Code)
	}
	if len(f.outbox) != 1 {
		t.Errorf("%d emails sent, want 1", len(f.outbox))
	}

	f.now = f.now.Add(confirmCooldown + time.Minute)
	if w := f.signUp("reader@example.com"); w.Code != http.StatusOK {
		t.Errorf("sign-up after the cooldown: %d %s", w.Code, w.Body)
	}
	if len(f.outbox) != 2 {
		t.Errorf("%d emails sent, want 2", len(f.outbox))
	}
}

func TestPendingSignUpsAreCapped(t *testing.T) {
	f := newFixture(t)

	for i := range maxPending {
		if w := f.signUp(fmt.Sprintf("reader%d@example.com", i)); w.Code != http.StatusOK {
			t.Fatalf("sign-up %d: %d %s", i, w.Code, w.Body)
		}
	}
	if w := f.signUp("onemore@example.com"); w.Code != http.StatusTooManyRequests {
		t.Errorf("sign-up over the cap: %d, want 429", w.Code)
	}
	if len(f.outbox) != maxPending {
		t.Errorf("%d emails sent, want %d", len(f.outbox), maxPending)
	}

	// Confirming one frees a place, and so does a day passing.
	f.confirm(f.lastToken())
	if w := f.signUp("onemore@example.com"); w.Code != http.StatusOK {
		t.Errorf("sign-up after a confirmation: %d %s", w.Code, w.Body)
	}
	f.now = f.now.Add(confirmWindow + time.Minute)
	if w := f.signUp("later@example.com"); w.Code != http.StatusOK {
		t.Errorf("sign-up a day later: %d %s", w.Code, w.Body)
	}
}

func TestSignUpRejectsBadAddresses(t *testing.T) {
	f := newFixture(t)

	for _, email := range []string{"", "nope", "Reader <reader@example.com>", "a@example.com\r\nBcc: b@example.com", "a@example.com, b@example.com"} {
		if w := f.signUp(email); w.Code != http.StatusBadRequest {
			t.Errorf("%q: %d, want 400", email, w.Code)
		}
	}
	if len(f.outbox) != 0 {
		t.Errorf("%d emails sent, want 0", len(f.outbox))
	}
}

func TestFailedSendCanBeRetried(t *testing.T) {
	f := newFixture(t)

	f.sendErr = errors.New("smtp is down")
	if w := f.signUp("reader@example.com"); w.Code != http.StatusBadGateway {
		t.Errorf("sign-up with mail down: %d, want 502", w.Code)
	}
	f.sendErr = nil
	if w := f.signUp("reader@example.com"); w.Code != http.StatusOK {
		t.Errorf("retry: %d %s", w.Code, w.Body)
	}
}

func TestBotsAreDroppedQuietly(t *testing.T) {
	f := newFixture(t)
	start := f.now.Format(time.RFC3339)

	for name, body := range map[string]string{
		"filled the hidden field": fmt.Sprintf(`{"email":"a@example.com","startDay":%q,"elapsed":20000,"website":"http://spam.example"}`, start),
		"submitted in a second":   fmt.Sprintf(`{"email":"a@example.com","startDay":%q,"elapsed":1300}`, start),
		"skipped the form":        fmt.Sprintf(`{"email":"a@example.com","startDay":%q}`, start),
	} {
		if w := f.do("PUT", "/api/v1/plan", body); w.Code != http.StatusOK {
			t.Errorf("%s: %d, want 200", name, w.Code)
		}
	}
	if len(f.outbox) != 0 {
		t.Errorf("%d emails sent to bots, want 0", len(f.outbox))
	}
}

func TestSignUpNeedsTheCode(t *testing.T) {
	f := newFixture(t)
	token, code, err := f.s.captcha.issueCode(f.now)
	if err != nil {
		t.Fatal(err)
	}
	wrong := "00000"
	if code == wrong {
		wrong = "11111"
	}

	if w := f.signUpWith("a@example.com", "", ""); w.Code != http.StatusForbidden {
		t.Errorf("no code: %d, want 403", w.Code)
	}
	if w := f.signUpWith("a@example.com", "1.2.3.4", code); w.Code != http.StatusForbidden {
		t.Errorf("made-up token: %d, want 403", w.Code)
	}
	if w := f.signUpWith("a@example.com", token, wrong); w.Code != http.StatusForbidden {
		t.Errorf("wrong code: %d, want 403", w.Code)
	}
	// A wrong guess uses the code up, so the right answer no longer works.
	if w := f.signUpWith("a@example.com", token, code); w.Code != http.StatusForbidden {
		t.Errorf("right code after a wrong guess: %d, want 403", w.Code)
	}

	token, code, _ = f.s.captcha.issueCode(f.now)
	if w := f.signUpWith("a@example.com", token, " "+code[:2]+" "+code[2:]); w.Code != http.StatusOK {
		t.Errorf("right code: %d %s", w.Code, w.Body)
	}
	if w := f.signUpWith("b@example.com", token, code); w.Code != http.StatusForbidden {
		t.Errorf("code used twice: %d, want 403", w.Code)
	}

	token, code, _ = f.s.captcha.issueCode(f.now)
	f.now = f.now.Add(captchaLife + time.Minute)
	if w := f.signUpWith("c@example.com", token, code); w.Code != http.StatusForbidden {
		t.Errorf("expired code: %d, want 403", w.Code)
	}
	if len(f.outbox) != 1 {
		t.Errorf("%d emails sent, want 1", len(f.outbox))
	}
}

func TestCaptchaEndpointDrawsACode(t *testing.T) {
	f := newFixture(t)
	w := f.do("GET", "/api/v1/captcha", "")
	var got struct{ Token, Image string }
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	data, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(got.Image, "data:image/png;base64,"))
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() < 200 || b.Dy() < 60 {
		t.Errorf("picture is %dx%d", b.Dx(), b.Dy())
	}
	if len(strings.Split(got.Token, ".")) != 4 {
		t.Errorf("token = %q", got.Token)
	}
}

func TestUnsubscribe(t *testing.T) {
	f := newFixture(t)
	f.signUp("reader@example.com")
	f.confirm(f.lastToken())

	link := func(email, token string) string {
		return "/api/v1/unsubscribe?" + url.Values{"email": {email}, "token": {token}}.Encode()
	}
	if w := f.do("POST", link("reader@example.com", "wrong"), ""); w.Code != http.StatusForbidden || f.subscribers() != 1 {
		t.Errorf("bad token: %d, %d subscribers", w.Code, f.subscribers())
	}

	u, err := url.Parse(mail.UnsubscribeLink(f.s.site, "s3cret", "reader@example.com"))
	if err != nil {
		t.Fatal(err)
	}
	if w := f.do("GET", u.RequestURI(), ""); w.Code != http.StatusSeeOther || f.subscribers() != 1 ||
		w.Header().Get("Location") != "https://bibleplan.example.com/?cancel=reader%40example.com" {
		t.Errorf("opening the link: %d to %q, %d subscribers", w.Code, w.Header().Get("Location"), f.subscribers())
	}
	if w := f.do("POST", u.RequestURI(), "List-Unsubscribe=One-Click"); w.Code != http.StatusOK || f.subscribers() != 0 {
		t.Errorf("one-click: %d, %d subscribers", w.Code, f.subscribers())
	}
}
