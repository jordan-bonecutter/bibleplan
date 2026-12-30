package main

import (
	"database/sql"
	_ "embed"
	"log"
	"math"
	"time"

	"git.jordanbonecutter.com/bibleplan/backend/calendar"
	"git.jordanbonecutter.com/bibleplan/backend/mail"
	"github.com/BurntSushi/toml"
	_ "github.com/mattn/go-sqlite3"
	. "github.com/workspace-9/erk"
	. "github.com/workspace-9/ik"
)

const EmailRetries = 5
const EmailRetryDur = time.Minute

//go:embed config.toml
var configData string

var config struct {
	Email     mail.SMTP
	RenewLink string
	// Secret signs the unsubscribe links; the API reads the same value.
	Secret string
}

// One email still to be sent.
type job struct {
	to  string
	msg mail.Message
	// finished marks the congratulations email, after which the reader is
	// taken off the list.
	finished bool
}

func main() {
	db := Try(sql.Open("sqlite3", "bibleplan.db"))
	now := float64(time.Now().UnixMilli()) / 1000.
	Must(loadConfig())

	jobs := make([]job, 0)
	for scan := range Sql(Try(db.Query(`
    SELECT email, start_time FROM subscribers;
  `))) {
		var email string
		var startTime float64
		Must(scan(&email, &startTime))

		if j, ok := jobFor(email, startTime, now); ok {
			jobs = append(jobs, j)
		}
	}

	for attempt := 1; len(jobs) > 0; attempt++ {
		jobs = sendAll(db, jobs)
		if len(jobs) == 0 || attempt == EmailRetries {
			break
		}
		log.Printf("%d emails failed. Retrying in %v", len(jobs), EmailRetryDur)
		time.Sleep(EmailRetryDur)
	}
	if len(jobs) > 0 {
		log.Fatalf("gave up on %d emails", len(jobs))
	}
}

// jobFor renders today's email for one subscriber, if they are due one.
func jobFor(email string, startTime, now float64) (job, bool) {
	// Floor, not truncate: a plan starting later today must not count as day 0 yet.
	daysSinceSubscription := int(math.Floor((now - startTime) / (3600 * 24)))
	log.Println(email, daysSinceSubscription)
	if daysSinceSubscription < 0 {
		return job{}, false
	}

	var msg mail.Message
	var err error
	finished := daysSinceSubscription >= 365
	if finished {
		msg, err = mail.Congrats(config.RenewLink)
	} else {
		// The reader's day of the plan counts from 1.
		msg, err = mail.Daily(daysSinceSubscription+1, calendar.MCheyne[daysSinceSubscription], config.RenewLink, email)
		msg.Unsubscribe = mail.UnsubscribeLink(config.RenewLink, config.Secret, email)
	}
	if err != nil {
		log.Printf("failed rendering email for %s: %s", email, err)
		return job{}, false
	}
	return job{to: email, msg: msg, finished: finished}, true
}

// sendAll sends every job over one signed-in connection and returns the ones
// that failed.
func sendAll(db *sql.DB, jobs []job) (failed []job) {
	session, err := config.Email.Dial()
	if err != nil {
		log.Printf("failed signing in to send email: %s", err)
		return jobs
	}
	defer session.Close()

	for _, j := range jobs {
		if err := session.Send(j.to, j.msg); err != nil {
			log.Printf("failed sending email to %s: %s", j.to, err)
			failed = append(failed, j)
			continue
		}
		log.Printf("sent to %s", j.to)
		if j.finished {
			Try(db.Exec(`
        DELETE FROM subscribers WHERE email = $1;
      `, j.to))
		}
	}
	return failed
}

func loadConfig() error {
	_, err := toml.Decode(configData, &config)
	return err
}
