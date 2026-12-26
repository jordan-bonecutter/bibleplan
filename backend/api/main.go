package main

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	stdmail "net/mail"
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
)

// The same file the mailer is built with.
type config struct {
	Email     mail.SMTP
	RenewLink string
}

type server struct {
	db *sql.DB
	// site is the address of the sign-up page, which confirmation links open.
	site string
	send func(to string, msg mail.Message) error
	now  func() time.Time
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

	s := &server{db: db, site: cfg.RenewLink, send: cfg.Email.Send, now: time.Now}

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
	return api
}

// requestPlan records a sign-up as pending and emails its address a link.
// Nobody is subscribed until that link is confirmed.
func (s *server) requestPlan(w http.ResponseWriter, r *http.Request) {
	var request struct {
		StartDay time.Time `json:"startDay"`
		Email    string    `json:"email"`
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

	now := s.now()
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
}
