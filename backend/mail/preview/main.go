// Command preview writes sample emails to disk so the templates can be
// checked in a browser without sending anything:
//
//	go run ./backend/mail/preview [-day 131] [-site https://...] [dir]
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"git.jordanbonecutter.com/bibleplan/backend/calendar"
	"git.jordanbonecutter.com/bibleplan/backend/mail"
)

func main() {
	day := flag.Int("day", 131, "day of the plan to render (1-365)")
	site := flag.String("site", "https://bibleplan.jordanbonecutter.com", "sign-up link shown in the emails")
	flag.Parse()

	dir := flag.Arg(0)
	if dir == "" {
		dir = "."
	}
	if *day < 1 || *day > mail.PlanDays {
		log.Fatalf("day must be between 1 and %d", mail.PlanDays)
	}

	daily, err := mail.Daily(*day, calendar.MCheyne[*day-1], *site, "reader@example.com")
	if err != nil {
		log.Fatal(err)
	}
	congrats, err := mail.Congrats(*site)
	if err != nil {
		log.Fatal(err)
	}

	confirm, err := mail.Confirm(*site, "0123456789abcdef0123456789abcdef")
	if err != nil {
		log.Fatal(err)
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		log.Fatal(err)
	}
	for name, msg := range map[string]mail.Message{"daily": daily, "congrats": congrats, "confirm": confirm} {
		for ext, body := range map[string]string{".html": msg.HTML, ".txt": msg.Text} {
			path := filepath.Join(dir, name+ext)
			if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
				log.Fatal(err)
			}
			fmt.Println(path)
		}
		fmt.Printf("  Subject: %s\n", msg.Subject)
	}
}
