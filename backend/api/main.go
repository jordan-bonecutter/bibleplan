package main

import (
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	stdmail "net/mail"
	"net/url"
	"time"

	"git.jordanbonecutter.com/bibleplan/backend/calendar"
	"git.jordanbonecutter.com/bibleplan/backend/mail"
	"github.com/BurntSushi/toml"
	_ "github.com/mattn/go-sqlite3"
	. "github.com/workspace-9/erk"
)

const (
	// How long a confirmation link works for.
	confirmWindow = 24 * time.Hour
	// One address is sent at most one confirmation email in this long.
	confirmCooldown = time.Hour
	// At most this many confirmation emails may be waiting on a click at
	// once. It bounds how much mail a bot filling in the form can cause.
	maxPending = 40
	// Nobody picks a date and types an address this quickly; the bots that
	// found the form submit it a second or two after the page loads.
	minFormTime = 4 * time.Second
)

// The same file the mailer is built with.
type config struct {
	Email     mail.SMTP
	RenewLink string
	// Secret signs the unsubscribe links in the daily emails.
	Secret string
}

type server struct {
	db *sql.DB
	// site is the address of the sign-up page, which confirmation links open.
	site string
	send func(to string, msg mail.Message) error
	now  func() time.Time
	// secret signs unsubscribe links; without it they are all refused.
	secret string
	// captcha is the code a visitor types in before a sign-up is accepted.
	captcha captcha
}

func main() {
	configPath := flag.String("config", "../cron/config.toml", "file with the email account and site link")
	flag.Parse()

	var cfg config
	_, err := toml.DecodeFile(*configPath, &cfg)
	Must(err)
	if cfg.RenewLink == "" || cfg.Email.Addr == "" {
		log.Fatalf("%s must set RenewLink and the Email account", *configPath)
	}

	db := Try(sql.Open("sqlite3", "bibleplan.db"))
	setupDb(db)

	s := &server{db: db, site: cfg.RenewLink, send: cfg.Email.Send, now: time.Now, secret: cfg.Secret, captcha: newCaptcha()}

	mux := &http.ServeMux{}
	mux.Handle("/", http.FileServer(http.Dir("./static/")))
	mux.Handle("/api/v1/", s.routes())
	Must(http.ListenAndServe(":7771", PanicHandler(cors{mux})))
}

func (s *server) routes() http.Handler {
	api := &http.ServeMux{}
	api.HandleFunc("PUT /api/v1/plan", s.requestPlan)
	api.HandleFunc("POST /api/v1/plan/confirm", s.confirmPlan)
	api.HandleFunc("DELETE /api/v1/plan", s.cancelPlan)
	api.HandleFunc("GET /api/v1/reading", s.reading)
	api.HandleFunc("GET /api/v1/captcha", s.newCaptcha)
	api.HandleFunc("POST /api/v1/unsubscribe", s.unsubscribe)
	api.HandleFunc("GET /api/v1/unsubscribe", s.unsubscribePage)
	return api
}

// requestPlan records a sign-up as pending and emails its address a link.
// Nobody is subscribed until that link is confirmed.
func (s *server) requestPlan(w http.ResponseWriter, r *http.Request) {
	var request struct {
		StartDay time.Time `json:"startDay"`
		Email    string    `json:"email"`
		// Website is a field people never see, so only a bot fills it in.
		Website string `json:"website"`
		// Elapsed is how long the form was open, in milliseconds.
		Elapsed float64 `json:"elapsed"`
		// Captcha is the token that came with the picture of a code, and
		// Code is what the visitor typed after reading it.
		Captcha string `json:"captcha"`
		Code    string `json:"code"`
	}

	Must(BadRequest(json.NewDecoder(r.Body).Decode(&request)))
	if request.Email == "" {
		panic(BadRequest(fmt.Errorf("Email was empty")))
	}
	// The address goes into a mail header, so it must be a bare address.
	if addr, err := stdmail.ParseAddress(request.Email); err != nil || addr.Address != request.Email || len(request.Email) > 255 {
		panic(BadRequest(fmt.Errorf("Enter a valid email address")))
	}
	start := float64(request.StartDay.UnixMilli()) / 1000
	if _, ok := readingFor(request.StartDay); !ok {
		panic(BadRequest(fmt.Errorf("Enter a day within a year of today")))
	}

	// Answer a bot as if it had worked, so it has nothing to adapt to.
	if request.Website != "" || request.Elapsed < float64(minFormTime.Milliseconds()) {
		log.Printf("sign-up dropped as a bot: %s (form open %.1fs)", request.Email, request.Elapsed/1000)
		return
	}

	now := s.now()
	if !s.passedCaptcha(request.Captcha, request.Code, now) {
		log.Printf("sign-up refused, wrong code: %s", request.Email)
		http.Error(w, "Those weren't the numbers shown. Try again with the new ones.", http.StatusForbidden)
		return
	}

	Try(s.db.Exec(`DELETE FROM pending WHERE created < $1;`, unix(now.Add(-confirmWindow))))

	var recent, waiting int
	Must(s.db.QueryRow(`
		SELECT COUNT(*) FILTER (WHERE email = $1 AND created > $2), COUNT(*) FROM pending;
	`, request.Email, unix(now.Add(-confirmCooldown))).Scan(&recent, &waiting))
	if recent > 0 {
		http.Error(w, "A confirmation email was already sent to this address. Check your inbox, or try again in an hour.", http.StatusTooManyRequests)
		return
	}
	if waiting >= maxPending {
		log.Printf("sign-up refused: %d confirmations already waiting", waiting)
		http.Error(w, "Too many sign-ups are waiting to be confirmed. Try again later.", http.StatusTooManyRequests)
		return
	}

	token := newToken()
	msg := Try(mail.Confirm(s.site, token))
	Try(s.db.Exec(`
		INSERT INTO pending(token, email, start_time, created) VALUES ($1, $2, $3, $4);
	`, token, request.Email, start, unix(now)))
	if err := s.send(request.Email, msg); err != nil {
		log.Printf("failed sending confirmation to %s: %s", request.Email, err)
		Try(s.db.Exec(`DELETE FROM pending WHERE token = $1;`, token))
		http.Error(w, "The confirmation email couldn't be sent. Try again in a few minutes.", http.StatusBadGateway)
		return
	}
	log.Printf("confirmation sent to %s", request.Email)
}

// confirmPlan turns a pending sign-up into a subscription.
func (s *server) confirmPlan(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Token string `json:"token"`
	}
	Must(BadRequest(json.NewDecoder(r.Body).Decode(&request)))

	var email string
	var start float64
	err := s.db.QueryRow(`
		SELECT email, start_time FROM pending WHERE token = $1 AND created >= $2;
	`, request.Token, unix(s.now().Add(-confirmWindow))).Scan(&email, &start)
	if errors.Is(err, sql.ErrNoRows) {
		panic(BadRequest(fmt.Errorf("This link has expired or was already used. Sign up again to get a new one.")))
	}
	Must(err)

	Try(s.db.Exec(`
		INSERT INTO subscribers(
			email, start_time
		) VALUES ($1, $2) ON CONFLICT(email) DO UPDATE SET start_time = $3;
	`, email, start, start))
	Try(s.db.Exec(`DELETE FROM pending WHERE email = $1;`, email))
	log.Printf("confirmed %s", email)

	Must(json.NewEncoder(w).Encode(struct {
		Email    string    `json:"email"`
		StartDay time.Time `json:"startDay"`
	}{email, time.UnixMilli(int64(start * 1000)).UTC()}))
}

func (s *server) cancelPlan(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Email string `json:"email"`
	}

	Must(BadRequest(json.NewDecoder(r.Body).Decode(&request)))
	Try(s.db.Exec(`
		DELETE FROM subscribers WHERE email = $1;
	`, request.Email))
}

// newCaptcha hands the sign-up form a picture of a code to type in.
func (s *server) newCaptcha(w http.ResponseWriter, r *http.Request) {
	token, picture, err := s.captcha.issue(s.now())
	Must(err)
	w.Header().Set("Cache-Control", "no-store")
	Must(json.NewEncoder(w).Encode(struct {
		Token string `json:"token"`
		Image string `json:"image"`
	}{token, "data:image/png;base64," + base64.StdEncoding.EncodeToString(picture)}))
}

// passedCaptcha checks a typed code. Each code gets one attempt, right or
// wrong, so it can be neither guessed at nor used twice.
func (s *server) passedCaptcha(token, code string, now time.Time) bool {
	id, expires, ok := s.captcha.check(token, code, now)
	if id == "" {
		return false
	}
	Try(s.db.Exec(`DELETE FROM spent_captchas WHERE expires < $1;`, unix(now)))
	result := Try(s.db.Exec(`
		INSERT INTO spent_captchas(id, expires) VALUES ($1, $2) ON CONFLICT(id) DO NOTHING;
	`, id, unix(expires)))
	return ok && Try(result.RowsAffected()) == 1
}

// unsubscribe is what a mail client's own unsubscribe button calls, using
// the List-Unsubscribe link from a daily email.
func (s *server) unsubscribe(w http.ResponseWriter, r *http.Request) {
	email := r.URL.Query().Get("email")
	if !mail.ValidUnsubscribeToken(s.secret, email, r.URL.Query().Get("token")) {
		panic(Forbidden(fmt.Errorf("This unsubscribe link isn't valid")))
	}
	Try(s.db.Exec(`
		DELETE FROM subscribers WHERE email = $1;
	`, email))
	log.Printf("unsubscribed %s", email)
}

// unsubscribePage handles the same link being opened in a browser, by
// sending the reader to the site's cancel page.
func (s *server) unsubscribePage(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, s.site+"?cancel="+url.QueryEscape(r.URL.Query().Get("email")), http.StatusSeeOther)
}

func (s *server) reading(w http.ResponseWriter, r *http.Request) {
	startDayStr := r.URL.Query().Get("start")
	log.Println(startDayStr)
	var startDay time.Time
	Must(BadRequest(json.Unmarshal([]byte(`"`+startDayStr+`"`), &startDay)))
	p, ok := readingFor(startDay)
	if !ok {
		panic(BadRequest(fmt.Errorf("Enter a day within a year of today")))
	}
	Must(json.NewEncoder(w).Encode(p))
}

func newToken() string {
	b := make([]byte, 16)
	Try(rand.Read(b))
	return hex.EncodeToString(b)
}

func unix(t time.Time) float64 {
	return float64(t.UnixMilli()) / 1000
}

// readingFor gives today's reading for a plan started at start. A plan that
// starts up to a year from now is allowed, and previews its first day.
func readingFor(start time.Time) (passages [4]calendar.Passage, ok bool) {
	now := time.Now()
	if start.After(now) {
		if start.After(now.AddDate(1, 0, 1)) {
			return passages, false
		}
		return calendar.MCheyne[0], true
	}
	return calendar.MCheyne.On(start)
}

type cors struct {
	inner http.Handler
}

func (c cors) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Add("Access-Control-Allow-Origin", "*")
	w.Header().Add("Access-Control-Allow-Headers", "*")
	w.Header().Add("Access-Control-Allow-Methods", "OPTIONS")
	w.Header().Add("Access-Control-Allow-Methods", "GET")
	w.Header().Add("Access-Control-Allow-Methods", "PUT")
	w.Header().Add("Access-Control-Allow-Methods", "POST")
	w.Header().Add("Access-Control-Allow-Methods", "DELETE")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	c.inner.ServeHTTP(w, r)
}

func setupDb(db *sql.DB) {
	Try(db.Exec(`
		CREATE TABLE IF NOT EXISTS subscribers(
			email varchar(255) unique primary key,
			start_time real
		);
	`))
	// Sign-ups waiting for their address to be confirmed.
	Try(db.Exec(`
		CREATE TABLE IF NOT EXISTS pending(
			token text primary key,
			email varchar(255),
			start_time real,
			created real
		);
	`))
	// Codes from the sign-up form that have had their one attempt.
	Try(db.Exec(`
		CREATE TABLE IF NOT EXISTS spent_captchas(
			id text primary key,
			expires real
		);
	`))
}
