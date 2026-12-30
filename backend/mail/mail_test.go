package mail

import (
	"bytes"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	stdmail "net/mail"
	"strings"
	"testing"

	"git.jordanbonecutter.com/bibleplan/backend/calendar"
)

const testSite = "https://bibleplan.example.com"

func TestDailyRendersEveryDay(t *testing.T) {
	for i, passages := range calendar.MCheyne {
		msg, err := Daily(i+1, passages, testSite, "reader@example.com")
		if err != nil {
			t.Fatalf("day %d: %v", i+1, err)
		}
		for _, p := range passages {
			want := prettyPassage(p)
			if !strings.Contains(msg.HTML, want) || !strings.Contains(msg.Text, want) {
				t.Errorf("day %d: %q missing from the email", i+1, want)
			}
		}
	}
}

func TestDailyContent(t *testing.T) {
	msg, err := Daily(131, calendar.MCheyne[130], testSite, "a+b@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if want := "Day 131: Numbers 20 · Psalms 58, 59 · Isaiah 9:7–21, 10:1–4 · James 3"; msg.Subject != want {
		t.Errorf("subject = %q, want %q", msg.Subject, want)
	}
	for _, want := range []string{"Day&nbsp;131", "of 365", "234 days to go", `href="` + testSite + `"`, "bibleplan.example.com</a>", `href="` + testSite + `?cancel=a%2Bb%40example.com"`} {
		if !strings.Contains(msg.HTML, want) {
			t.Errorf("HTML is missing %q", want)
		}
	}
}

func TestConfirmContent(t *testing.T) {
	msg, err := Confirm(testSite, "abc123")
	if err != nil {
		t.Fatal(err)
	}
	link := testSite + "?confirm=abc123"
	if !strings.Contains(msg.HTML, `href="`+link+`"`) || !strings.Contains(msg.Text, link) {
		t.Errorf("confirmation link %q missing from the email", link)
	}
	for _, body := range []string{msg.HTML, msg.Text} {
		if strings.Contains(body, "cancel your plan") || strings.Contains(body, "receiving this because") {
			t.Error("confirmation email has the subscriber footer")
		}
	}
	if _, err := Confirm("", "abc123"); err == nil {
		t.Error("Confirm without a site link should fail")
	}
}

func TestUnsubscribeHeader(t *testing.T) {
	link := UnsubscribeLink(testSite+"/", "s3cret", "a+b@example.com")
	want := testSite + "/api/v1/unsubscribe?email=a%2Bb%40example.com&token=" + UnsubscribeToken("s3cret", "a+b@example.com")
	if link != want {
		t.Fatalf("link = %q, want %q", link, want)
	}
	if !ValidUnsubscribeToken("s3cret", "a+b@example.com", UnsubscribeToken("s3cret", "a+b@example.com")) {
		t.Error("the reader's own token was rejected")
	}
	if ValidUnsubscribeToken("s3cret", "other@example.com", UnsubscribeToken("s3cret", "a+b@example.com")) ||
		ValidUnsubscribeToken("", "a+b@example.com", UnsubscribeToken("", "a+b@example.com")) {
		t.Error("a token was accepted for the wrong reader, or with no secret")
	}
	if UnsubscribeLink(testSite, "", "a+b@example.com") != "" {
		t.Error("a link was made without a secret")
	}

	msg, err := Daily(1, calendar.MCheyne[0], testSite, "a+b@example.com")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := msg.Bytes("plan@example.com", "a+b@example.com")
	if strings.Contains(string(raw), "List-Unsubscribe") {
		t.Error("header present without a link")
	}
	msg.Unsubscribe = link
	raw, _ = msg.Bytes("plan@example.com", "a+b@example.com")
	parsed, err := stdmail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if got := parsed.Header.Get("List-Unsubscribe"); got != "<"+link+">" {
		t.Errorf("List-Unsubscribe = %q", got)
	}
	if got := parsed.Header.Get("List-Unsubscribe-Post"); got != "List-Unsubscribe=One-Click" {
		t.Errorf("List-Unsubscribe-Post = %q", got)
	}
}

func TestProgressNeverOverflows(t *testing.T) {
	for day := 1; day <= PlanDays; day++ {
		d := newData(day, "")
		if d.Percent < 1 || d.Percent+d.Remainder != 100 {
			t.Fatalf("day %d: percent %d, remainder %d", day, d.Percent, d.Remainder)
		}
		if full := d.Percent == 100; full != (day == PlanDays) {
			t.Fatalf("day %d: percent %d", day, d.Percent)
		}
	}
}

func TestBytesIsAMultipartMessage(t *testing.T) {
	for name, build := range map[string]func() (Message, error){
		"daily":    func() (Message, error) { return Daily(1, calendar.MCheyne[0], testSite, "reader@example.com") },
		"congrats": func() (Message, error) { return Congrats(testSite) },
		"confirm":  func() (Message, error) { return Confirm(testSite, "abc123") },
	} {
		msg, err := build()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		raw, err := msg.Bytes("plan@example.com", "reader@example.com")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}

		parsed, err := stdmail.ReadMessage(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		subject, err := new(mime.WordDecoder).DecodeHeader(parsed.Header.Get("Subject"))
		if err != nil || subject != msg.Subject {
			t.Errorf("%s: subject = %q (%v), want %q", name, subject, err, msg.Subject)
		}

		mediaType, params, err := mime.ParseMediaType(parsed.Header.Get("Content-Type"))
		if err != nil || mediaType != "multipart/alternative" {
			t.Fatalf("%s: content type %q (%v)", name, mediaType, err)
		}
		parts := multipart.NewReader(parsed.Body, params["boundary"])
		for _, want := range []struct{ contentType, body string }{
			{"text/plain; charset=utf-8", msg.Text},
			{"text/html; charset=utf-8", msg.HTML},
		} {
			part, err := parts.NextRawPart()
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if got := part.Header.Get("Content-Type"); got != want.contentType {
				t.Errorf("%s: part type %q, want %q", name, got, want.contentType)
			}
			body, err := io.ReadAll(quotedprintable.NewReader(part))
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if got := strings.ReplaceAll(string(body), "\r\n", "\n"); got != want.body {
				t.Errorf("%s: %s body did not survive encoding", name, want.contentType)
			}
		}
	}
}
