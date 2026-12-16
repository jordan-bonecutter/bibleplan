package main

import (
	"database/sql"
	_ "embed"
	"log"
	"math"
	"net/smtp"
	"sync"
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
  Email struct {
    User, Password, Addr, Host string
  }
  RenewLink string
}

func main() {
  db := Try(sql.Open("sqlite3", "bibleplan.db"))
  now := float64(time.Now().UnixMilli())/1000.
  Must(loadConfig())

  wg := sync.WaitGroup{}

  deleteMu := sync.Mutex{}
  toDelete := make([]string, 0)
  for scan := range Sql(Try(db.Query(`
    SELECT email, start_time FROM subscribers;
  `))) {
    var email string
    var startTime float64
    Must(scan(&email, &startTime))

	wg.Go(func() {
		doSubscriber(email, startTime, now, func() {
			deleteMu.Lock()
			defer deleteMu.Unlock()
		    toDelete = append(toDelete, email)
		})
	})
  }

  wg.Wait()

  for _, delEmail := range toDelete {
    Try(db.Exec(`
      DELETE FROM subscribers WHERE email = $1;
    `, delEmail))
  }
}

func doSubscriber(
	email string,
	startTime float64,
	now float64,
	onDelete func(),
) error {
    // Floor, not truncate: a plan starting later today must not count as day 0 yet.
    daysSinceSubscription := int(math.Floor((now - startTime)/(3600*24)))
    log.Println(email, daysSinceSubscription)
    if daysSinceSubscription < 0 {
	  return nil
    }

	var emailAction func() error
    if daysSinceSubscription >= 365 {
	  onDelete()
	  emailAction = func() error {
		return sendCongratsEmail(email)
	  }
    } else {
	  emailAction = func() error {
		  return sendDailyEmail(email, daysSinceSubscription+1, calendar.MCheyne[daysSinceSubscription])
	  }
    }

	var err error
	for range EmailRetries {
		if err = emailAction(); err == nil {
			return nil
		}
		log.Printf("failed sending email: %s\nRetrying in %v", err, EmailRetryDur)

		time.Sleep(EmailRetryDur)
	}

	return err
}

func sendCongratsEmail(to string) error {
	msg, err := mail.Congrats(config.RenewLink)
	if err != nil {
		return err
	}
	return send(to, msg)
}

// day is the reader's day of the plan, counting from 1.
func sendDailyEmail(to string, day int, plan [4]calendar.Passage) error {
	msg, err := mail.Daily(day, plan, config.RenewLink, to)
	if err != nil {
		return err
	}
	return send(to, msg)
}

func send(to string, msg mail.Message) error {
	data, err := msg.Bytes(config.Email.User, to)
	if err != nil {
		return err
	}
	return smtp.SendMail(
		config.Email.Addr,
		smtp.PlainAuth("", config.Email.User, config.Email.Password, config.Email.Host),
		config.Email.User, []string{to}, data)
}

func loadConfig() error {
  _, err := toml.Decode(configData, &config)
  return err
}
