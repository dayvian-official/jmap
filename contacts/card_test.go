package contacts

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"strings"
	"testing"

	"github.com/dayvian-official/jmap"
)

func parse(t *testing.T, members string) *Card {
	t.Helper()
	c := &Card{}
	c.SetDefaults()
	if err := json.Unmarshal([]byte(`{"uid":"u",`+members+`}`), c, json.RejectUnknownMembers(true)); err != nil {
		t.Fatalf("%s: %v", members, err)
	}
	return c
}

// valid has examples in the style of RFC 9553, sections 2.1 to 2.8.
var valid = []string{
	`"kind":"group","members":{"urn:uuid:03a0e51f-d1aa-4385-8a53-e29025acd8af":true}`,
	`"kind":"example.com:robot","language":"de-AT","prodId":"x"`,
	`"relatedTo":{"8cacdfb7d1ffdb59@example.com":{"relation":{}},"x":{"relation":{"friend":true}}}`,
	`"name":{"components":[{"kind":"given","value":"Ann"},{"kind":"separator","value":""},{"kind":"surname","value":"Lee"}],"isOrdered":true,"defaultSeparator":"","sortAs":{"surname":"Lee"}}`,
	`"name":{"components":[{"kind":"given","value":"John","phonetic":"/ˈdʒɑːn/"}],"phoneticSystem":"ipa"}`,
	`"organizations":{"o1":{"name":"ABC","units":[{"name":"Marketing"}],"sortAs":"ABC"}}`,
	`"speakToAs":{"grammaticalGender":"neuter","pronouns":{"k":{"pronouns":"they/them","pref":2}}}`,
	`"titles":{"k2":{"kind":"role","name":"Lead","organizationId":"o2"}}`,
	`"onlineServices":{"x1":{"uri":"xmpp:alice@example.com"},"x2":{"service":"Mastodon","user":"@a@example.com"}}`,
	`"phones":{"t":{"@type":"Phone","contexts":{"private":true},"features":{"voice":true,"main-number":true},"number":"tel:+1-555-555-5555;ext=5555","pref":1}}`,
	`"calendars":{"a":{"kind":"freeBusy","uri":"https://calendar.example.com/busy"}}`,
	`"addresses":{"k":{"components":[{"kind":"number","value":"1"},{"kind":"name","value":"Oak St"}],"countryCode":"US","defaultSeparator":", ","isOrdered":true},"l":{"coordinates":"geo:52.3,4.8","timeZone":"Europe/Amsterdam","contexts":{"billing":true}}}`,
	`"media":{"r":{"kind":"sound","uri":"CID:JOHNQ.part8.19960229T080000.xyzMail@example.com"},"s":{"kind":"photo","uri":"data:image/jpeg;base64,/9j/4AAQ"}}`,
	`"anniversaries":{"k8":{"kind":"birth","date":{"month":2,"day":29}},"k9":{"kind":"death","date":{"@type":"Timestamp","utc":"2019-10-15T23:10:00Z"},"place":{"full":"x"}},"k1":{"kind":"wedding","date":{"year":2001}}}`,
	`"notes":{"n1":{"note":"x","created":"2022-11-23T15:01:32Z","author":{"name":"John"}}}`,
	`"personalInfo":{"p":{"kind":"hobby","value":"reading","level":"high","listAs":1}}`,
	`"titles":{"t1":{"name":"novelist"}},"localizations":{"es":{"titles/t1/name":"escritor"},"uk-Cyrl":{"name":{"full":"Іван"}}}`,
	`"name":{"components":[{"kind":"given","value":"a"}]},"localizations":{"jp":{"name/components/0/value":"b"}}`,
	`"somethingNew":[1],"example.com:foo":{"bar/~":"baz"},"emails":{"e":{"address":"a@b.example","somethingNew":{"x":1}}}`,
}

func TestValid(t *testing.T) {
	for _, text := range valid {
		c := parse(t, text)
		if err := c.Check(); err != nil {
			t.Errorf("%s: %v", text, err)
		}
		// Nothing is lost.
		raw, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		want := jsontext.Value(`{"@type":"Card","version":"1.0","id":"","addressBookIds":{},"uid":"u",` + text + `}`)
		got := jsontext.Value(raw)
		if err := errors.Join(want.Canonicalize(), got.Canonicalize()); err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
}

func TestInvalid(t *testing.T) {
	for text, want := range map[string]string{
		`"@type":"card"`:                              "@type",
		`"version":"2.0"`:                             "version",
		`"kind":"robot"`:                              "kind",
		`"kind":"Group"`:                              "kind",
		`"members":{"a":true}`:                        "members",
		`"language":"not a language"`:                 "language",
		`"extra":1`:                                   "extra",
		`"Emails":{}`:                                 "Emails",
		`"bad name":1`:                                "bad name",
		`"-x.com:y":1`:                                "-x.com:y",
		`"emails":{"e":{"Address":"a@b"}}`:            "emails",
		`"emails":{"e":{"address":"x"}}`:              "emails",
		`"emails":{"e":{"address":"a@b","pref":101}}`: "emails",
		`"emails":{"e":{"address":"a@b","contexts":{"home":true}}}`: "emails",
		`"emails":{"e":{"@type":"Email","address":"a@b"}}`:          "emails",
		`"name":{}`:                "name",
		`"name":{"components":[]}`: "name",
		`"name":{"components":[{"kind":"separator","value":"-"}]}`:            "name",
		`"name":{"components":[{"value":"x"}]}`:                               "name",
		`"name":{"full":"x","defaultSeparator":" "}`:                          "name",
		`"name":{"full":"x","sortAs":{"given":"x"}}`:                          "name",
		`"name":{"components":[{"kind":"given","value":"x","phonetic":"y"}]}`: "name",
		`"name":{"isOrdered":true,"components":[{"kind":"given","value":"x"},{"kind":"separator","value":"-"},{"kind":"separator","value":"-"}]}`: "name",
		`"organizations":{"o":{}}`:                                                       "organizations",
		`"speakToAs":{}`:                                                                 "speakToAs",
		`"onlineServices":{"o":{"service":"x"}}`:                                         "onlineServices",
		`"calendars":{"c":{"uri":"https://example.com"}}`:                                "calendars",
		`"links":{"l":{"uri":"example.com/no scheme"}}`:                                  "links",
		`"addresses":{"a":{}}`:                                                           "addresses",
		`"addresses":{"a":{"countryCode":"NLD"}}`:                                        "addresses",
		`"addresses":{"a":{"coordinates":"https://example.com"}}`:                        "addresses",
		`"media":{"m":{"kind":"photo"}}`:                                                 "media",
		`"anniversaries":{"a":{"kind":"birth"}}`:                                         "anniversaries",
		`"anniversaries":{"a":{"kind":"birth","date":{"day":3}}}`:                        "anniversaries",
		`"anniversaries":{"a":{"kind":"birth","date":{"month":3}}}`:                      "anniversaries",
		`"anniversaries":{"a":{"kind":"birth","date":{"year":2025,"month":2,"day":29}}}`: "anniversaries",
		`"anniversaries":{"a":{"kind":"birth","date":{"utc":"2019-10-15T23:10:00Z"}}}`:   "anniversaries",
		`"notes":{"n":{"note":"x","author":{}}}`:                                         "notes",
		`"localizations":{"es":{"titles/t1/name":"x"}}`:                                  "localizations",
		`"localizations":{"es":{"localizations/nl":{}}}`:                                 "localizations",
		`"localizations":{"es":{"name":{"full":"x"},"name/full":"y"}}`:                   "localizations",
		`"localizations":{"es":{"kind":"robot"}}`:                                        "localizations",
		`"localizations":{"no language":{}}`:                                             "localizations",
	} {
		e, ok := errors.AsType[*jmap.Error](parse(t, text).Check())
		if !ok || len(e.Properties) != 1 || e.Properties[0] != want {
			t.Errorf("%s: got %v", text, e)
		}
	}
}

func TestLocalize(t *testing.T) {
	c := parse(t, `"name":{"full":"Gabriel"},"titles":{"t1":{"name":"novelist"}},"localizations":{"es":{"titles/t1/name":"escritor","name/full":null}}`)
	es, err := c.Localize("es")
	if err != nil || es.Titles["t1"].Name != "escritor" || es.Name.Full != "" || es.Language != "es" || c.Titles["t1"].Name != "novelist" {
		t.Fatalf("%+v %v", es, err)
	}
	if nl, err := c.Localize("nl"); nl != c || err != nil {
		t.Fatal(nl, err)
	}
}

// A card from elsewhere may have mistakes, and people can still change it.
func TestOldMistakes(t *testing.T) {
	m := &server{Config: Config{Limits: Limits{CardSize: 1000}}}
	old := parse(t, `"addressBookIds":{"b":true},"phones":{"p":{"number":""}}`)
	now := *old
	now.Language = "nl"
	if err := m.checkCard(context.Background(), "a", old, &now); err != nil {
		t.Fatal(err)
	}
	if now.Updated == nil {
		t.Fatal("updated is not set")
	}
	now.Kind = "robot"
	if e, _ := errors.AsType[*jmap.Error](m.checkCard(context.Background(), "a", old, &now)); e == nil || strings.Join(e.Properties, " ") != "kind" {
		t.Fatal(e)
	}
	now.Kind, now.ProdID = "", strings.Repeat("x", 1000)
	if err := m.checkCard(context.Background(), "a", old, &now); !errors.Is(err, jmap.ErrTooLarge) {
		t.Fatal(err)
	}
}

func TestSharing(t *testing.T) {
	read, write := Rights{MayRead: true}, Rights{MayRead: true, MayWrite: true}
	mine := Rights{MayRead: true, MayShare: true}
	for _, x := range []struct {
		mine          Rights
		before, after jmap.Shares[Rights]
		ok            bool
	}{
		{read, jmap.Shares[Rights]{"p": write}, jmap.Shares[Rights]{"p": write}, true}, // no change
		{read, nil, jmap.Shares[Rights]{"p": read}, false},
		{read, jmap.Shares[Rights]{"p": read}, nil, false},
		{mine, nil, jmap.Shares[Rights]{"p": read}, true},
		{mine, nil, jmap.Shares[Rights]{"p": write}, false},
		{mine, jmap.Shares[Rights]{"p": {MayWrite: true}}, jmap.Shares[Rights]{"p": write}, true}, // had it already
		{mine, jmap.Shares[Rights]{"p": write}, nil, true},
	} {
		before := AddressBook{Name: "x", MyRights: x.mine, ShareWith: x.before}
		after := before
		after.ShareWith = x.after
		if err := (&server{}).checkBook(t.Context(), "a", &before, &after); (err == nil) != x.ok {
			t.Errorf("%+v: %v", x, err)
		}
	}
}

func FuzzCard(f *testing.F) {
	for _, text := range valid {
		f.Add(`{` + text + `}`)
	}
	f.Fuzz(func(t *testing.T, text string) {
		c := &Card{}
		if json.Unmarshal([]byte(text), c) != nil {
			return
		}
		_ = c.Check()
		s, err := NewSearch(&jmap.Filter[Filter]{Condition: Filter{Text: "a"}}, []jmap.Sort{{Property: "name/given"}})
		if err != nil {
			t.Fatal(err)
		}
		s.Add(c)
	})
}
