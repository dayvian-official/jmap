package mail_test

import (
	"fmt"
	"strings"

	"github.com/dayvian-official/jmap"
	"github.com/dayvian-official/jmap/mail"
)

func ExampleParse() {
	raw := strings.ReplaceAll(`From: =?utf-8?q?Zo=C3=AB?= <zoe@example.com>
To: ann@example.com
Subject: Lunch
Content-Type: multipart/mixed; boundary=x

--x
Content-Type: text/html

<p>Shall we <b>eat</b>?</p>
--x
Content-Type: application/pdf
Content-Disposition: attachment; filename=menu.pdf

...
--x--
`, "\n", "\r\n")
	m, err := mail.Parse([]byte(raw))
	if err != nil {
		fmt.Println(err)
		return
	}
	s := m.Summary() // store this with the message
	fmt.Println(*s.From[0].Name, s.From[0].Email)
	fmt.Println(*s.Subject)
	fmt.Println(s.Preview)
	fmt.Println(m.Attachments[0].Name, m.Attachments[0].Type)
	// Output:
	// Zoë zoe@example.com
	// Lunch
	// Shall we eat?
	// menu.pdf application/pdf
}

func ExampleBaseSubject() {
	fmt.Println(mail.BaseSubject("Re: [list] Fwd: Lunch (fwd)"))
	// Output: Lunch
}

func ExampleWords() {
	fmt.Printf("%q\n", mail.Words(`lunch "next week" isn't`))
	// Output: ["lunch" "next week" "isn't"]
}

func ExampleSetOf() {
	e := mail.Email{MailboxIDs: mail.SetOf[jmap.ID]("inbox"), Keywords: mail.SetOf("$seen")}
	fmt.Println(e.MailboxIDs["inbox"], e.Keywords["$seen"], e.Keywords["$draft"])
	// Output: true true false
}
