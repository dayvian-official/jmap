package main

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dayvian-official/jmap"
	"github.com/dayvian-official/jmap/contacts"
	"github.com/dayvian-official/jmap/jmaptest"
)

type client struct {
	t    *testing.T
	srv  *jmap.Server
	user string
}

func start(t *testing.T) (alice, bob client) {
	srv, _ := newServer("http://localhost:8080")
	return client{t, srv, "alice@example.com"}, client{t, srv, "bob@example.com"}
}

func (c client) post(path, contentType, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Content-Type", contentType)
	r.SetBasicAuth(c.user, "demo")
	w := httptest.NewRecorder()
	c.srv.ServeHTTP(w, r)
	return w
}

// call sends method calls and checks that all answers together contain the
// texts, or do not contain them after a "!".
func (c client) call(calls string, want ...string) string {
	c.t.Helper()
	w := c.post("/jmap/api", "application/json", `{"using": ["urn:ietf:params:jmap:core", "urn:ietf:params:jmap:contacts"], "methodCalls": [`+calls+`]}`)
	v := jsontext.Value(w.Body.Bytes())
	if err := v.Canonicalize(); err != nil || w.Code != 200 {
		c.t.Fatalf("%d %s", w.Code, w.Body)
	}
	for _, text := range want {
		if no, not := strings.CutPrefix(text, "!"); not == strings.Contains(string(v), no) {
			c.t.Fatalf("want %s in\n%s", text, v)
		}
	}
	return string(v)
}

// set creates or changes cards in the account alice.
func (c client) set(args string, want ...string) string {
	c.t.Helper()
	return c.call(`["ContactCard/set", {"accountId": "alice", `+args+`}, "s"]`, want...)
}

func (c client) upload(account, content string) string {
	c.t.Helper()
	w := c.post("/jmap/upload/"+account, "application/octet-stream", content)
	var out struct {
		BlobID string `json:"blobId"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 200 {
		c.t.Fatalf("%d %s", w.Code, w.Body)
	}
	return out.BlobID
}

const png = "\x89PNG\r\n\x1a\n and more"

func TestStorage(t *testing.T) {
	ctx := jmap.WithUser(t.Context(), users["alice@example.com"])
	s := newStore("alice")
	jmaptest.Storage(t, jmaptest.Config[contacts.AddressBook]{
		Store: books{s}, Account: "alice", Context: ctx,
		New:    func(n int) contacts.AddressBook { return contacts.AddressBook{Name: fmt.Sprint("book ", n)} },
		Change: func(b *contacts.AddressBook) { b.Name += "!" },
	})
	jmaptest.Storage(t, jmaptest.Config[contacts.Card]{
		Store: cards{s}, Account: "alice", Context: ctx,
		New: func(n int) contacts.Card {
			return contacts.Card{UID: fmt.Sprint(n), AddressBookIDs: jmap.SetOf[jmap.ID]("b1")}
		},
		Change:  func(c *contacts.Card) { c.Language += "x" },
		Refused: &contacts.Card{UID: "a", AddressBookIDs: jmap.SetOf[jmap.ID]("nowhere")},
	})
}

func TestSession(t *testing.T) {
	alice, _ := start(t)
	r := httptest.NewRequest("GET", "/.well-known/jmap", nil)
	r.SetBasicAuth(alice.user, "demo")
	w := httptest.NewRecorder()
	alice.srv.ServeHTTP(w, r)
	if !strings.Contains(w.Body.String(), `"urn:ietf:params:jmap:contacts":{"maxAddressBooksPerCard":null,"mayCreateAddressBook":true}`) {
		t.Fatal(w.Body)
	}
}

func TestAddressBooks(t *testing.T) {
	alice, bob := start(t)
	alice.call(`["AddressBook/get", {"accountId": "alice"}, "0"]`,
		`"list":[{"description":null,"id":"b1","isDefault":true,"isSubscribed":true,"myRights":{"mayDelete":true,"mayRead":true,"mayShare":true,"mayWrite":true},"name":"Contacts","shareWith":null,"sortOrder":0}]`)
	alice.call(`["AddressBook/set", {"accountId": "alice", "create": {"a": {"name": ""}, "b": {"name": "x", "sortOrder": -1}, "c": {"name": "x", "isDefault": true}}}, "0"]`,
		`"a":{"properties":["name"]`, `"b":{"properties":["sortOrder"]`, `"c":{"properties":["isDefault"]`)

	// A new one becomes the default, and the old one is not it any more.
	alice.call(`["AddressBook/set", {"accountId": "alice", "create": {"w": {"name": "Work"}}, "onSuccessSetIsDefault": "#w"}, "0"], ["AddressBook/get", {"accountId": "alice", "properties": ["isDefault"]}, "1"]`,
		`"created":{"w":{`, `"isDefault":true,"isSubscribed":true`, `"updated":{"b1":{"isDefault":false}}`, `[{"id":"b1","isDefault":false},{"id":"b2","isDefault":true}]`)
	alice.call(`["AddressBook/set", {"accountId": "alice", "onSuccessSetIsDefault": "b1"}, "0"]`,
		`"updated":{"b1":{"isDefault":true},"b2":{"isDefault":false}}`, `"newState":"6","notCreated":null`, `"oldState":"4"`)
	// It is ignored when it is not there, or when something else failed.
	alice.call(`["AddressBook/set", {"accountId": "alice", "onSuccessSetIsDefault": "b9"}, "0"]`, `"newState":"6"`, `"updated":null`)
	alice.call(`["AddressBook/set", {"accountId": "alice", "onSuccessSetIsDefault": "b2", "destroy": ["b9"]}, "0"]`, `"newState":"6"`, `"updated":null`)

	alice.set(`"create": {"one": {"addressBookIds": {"b2": true}}, "both": {"addressBookIds": {"b1": true, "b2": true}}}`, `"notCreated":null`)
	alice.call(`["AddressBook/set", {"accountId": "alice", "destroy": ["b2"]}, "0"]`, `"b2":{"type":"addressBookHasContents"}`)
	alice.call(`["AddressBook/set", {"accountId": "alice", "destroy": ["b2"], "onDestroyRemoveContents": true}, "0"], ["ContactCard/get", {"accountId": "alice", "properties": ["addressBookIds"]}, "1"]`,
		`"destroyed":["b2"]`, `"list":[{"addressBookIds":{"b1":true},"id":"c`)

	// Subscribing is for each person.
	alice.call(`["AddressBook/set", {"accountId": "team", "update": {"b1": {"isSubscribed": false}}}, "0"], ["AddressBook/get", {"accountId": "team"}, "1"]`, `"isSubscribed":false`)
	bob.call(`["AddressBook/get", {"accountId": "team"}, "1"]`, `"isSubscribed":true`)
	bob.call(`["AddressBook/get", {"accountId": "alice"}, "1"]`, `accountNotFound`)
}

func TestCards(t *testing.T) {
	alice, bob := start(t)
	// The example of RFC 9610, section 4.1, which has no uid.
	alice.set(`"create": {"joe": {"addressBookIds": {"b1": true}, "name": {"components": [{"kind": "given", "value": "Joe"}, {"kind": "surname", "value": "Bloggs"}], "isOrdered": true},
		"emails": {"0": {"contexts": {"private": true}, "address": "joe.bloggs@example.com"}}, "example.com:color": {"r": 1}, "newProperty": [1]}}`,
		`"created":{"joe":{"@type":"Card","created":"`, `"uid":"urn:uuid:`, `"version":"1.0"`, `"updated":"`, `!color`)
	alice.call(`["ContactCard/get", {"accountId": "alice", "ids": ["c1"], "properties": ["name", "emails", "example.com:color", "newProperty", "notThere"]}, "0"]`,
		`"list":[{"emails":{"0":{"address":"joe.bloggs@example.com","contexts":{"private":true}}},"example.com:color":{"r":1},"id":"c1","name":{"components":[{"kind":"given","value":"Joe"},{"kind":"surname","value":"Bloggs"}],"isOrdered":true},"newProperty":[1]}]`)

	alice.set(`"update": {"c1": {"emails/0/label": "home", "emails/1": {"address": "joe@work.example"}, "example.com:color/g": 2, "newProperty": null, "updated": "2020-01-01T00:00:00Z"}}`, `"notUpdated":null`, `"updated":{"c1":null}`)
	alice.call(`["ContactCard/get", {"accountId": "alice", "ids": ["c1"]}, "0"]`, `"label":"home"`, `"1":{"address":"joe@work.example"}`, `"example.com:color":{"g":2,"r":1}`, `!newProperty`)
	alice.set(`"update": {"c1": {"language": "en"}}`, `"updated":{"c1":{"updated":"2`) // the server sets it
	alice.set(`"update": {"c1": {"emails/0/address": "nothing"}, "c9": {}}`, `"notUpdated":{"c1":{"description":"emails/0/address is not an email address","properties":["emails"],"type":"invalidProperties"},"c9":{"type":"notFound"}}`)
	alice.set(`"update": {"c1": {"addressBookIds/b1": null}}`, `"properties":["addressBookIds"]`)
	alice.set(`"create": {"x": {"uid": "u"}, "y": {"addressBookIds": {"b7": true}}, "z": {"addressBookIds": {"b1": false}}}`, `!"created":{`, `"x":{`, `"y":{`, `"z":{`)
	alice.set(`"create": {"x": {"uid": "u", "addressBookIds": {"b1": true}}, "y": {"uid": "u", "addressBookIds": {"b1": true}}}`, `"y":{"description":"A contact with this uid exists already.","existingId":"c2","type":"alreadyExists"}`)
	bob.set(`"destroy": ["c1"]`, `accountNotFound`)
	alice.set(`"destroy": ["c1"]`, `"destroyed":["c1"]`)
}

func TestPhotos(t *testing.T) {
	alice, bob := start(t)
	photo, text := alice.upload("alice", png), alice.upload("alice", "<html>")
	card := func(media string) string {
		return `"create": {"x": {"addressBookIds": {"b1": true}, "media": {"m": ` + media + `}}}`
	}
	alice.set(card(`{"kind": "photo", "blobId": "`+text+`"}`), `a photo or logo must be an image`)
	alice.set(card(`{"kind": "photo", "blobId": "nothing"}`), `the file in media does not exist`)
	alice.set(card(`{"kind": "photo", "blobId": "`+photo+`", "uri": "https://example.com/a.png"}`), `not both`)
	alice.set(card(`{"kind": "sound", "blobId": "`+text+`", "mediaType": "audio/ogg"}`), `"notCreated":null`)
	// What the file is counts, and not what the client says.
	alice.set(card(`{"kind": "photo", "blobId": "`+photo+`", "mediaType": "text/html"}`), `"media":{"m":{"blobId":"f1","kind":"photo","mediaType":"image/png"}}`)
	// A sound does not become a photo, and the type of a photo stays.
	alice.set(`"update": {"c1": {"media/m/kind": "photo"}, "c2": {"media/m/mediaType": "text/html"}}`, `"notUpdated":{"c1":{`, `"mediaType":"image/png"`)
	alice.set(`"update": {"c2": {"media/m/label": "me", "media/n": {"kind": "logo", "blobId": "`+photo+`"}}}`, `"notUpdated":null`)

	// Another account gets its own file.
	copied := alice.call(`["ContactCard/copy", {"fromAccountId": "alice", "accountId": "team", "create": {"k": {"id": "c2", "addressBookIds": {"b1": true}}, "l": {"id": "c7"}}, "onSuccessDestroyOriginal": true}, "0"], ["ContactCard/get", {"accountId": "team"}, "1"]`,
		`["ContactCard/copy",{"accountId":"team","created":{"k":{"id":"c1","media":{"m":{"blobId":"f3"`, `"n":{"blobId":"f3"`, `"notCreated":{"l":{"type":"notFound"}}`,
		`["ContactCard/set",{"accountId":"alice","created":null,"destroyed":["c2"]`, `"label":"me"`)
	if strings.Contains(copied, `"blobId":"f1"`) {
		t.Fatal(copied)
	}
	r := httptest.NewRequest("GET", "/jmap/download/team/f3/photo.png?type=image/png", nil)
	r.SetBasicAuth(bob.user, "demo")
	w := httptest.NewRecorder()
	bob.srv.ServeHTTP(w, r)
	if w.Code != 200 || w.Body.String() != png {
		t.Fatalf("%d %q", w.Code, w.Body)
	}
}

func TestCopy(t *testing.T) {
	alice, _ := start(t)
	alice.set(`"create": {"x": {"uid": "u", "addressBookIds": {"b1": true}, "keywords": {"a": true}, "created": "2020-01-01T00:00:00Z"}}`, `"notCreated":null`)
	copyTo := func(account, args string, want ...string) {
		t.Helper()
		alice.call(`["ContactCard/copy", {"fromAccountId": "alice", "accountId": "`+account+`", `+args+`}, "0"]`, want...)
	}
	copyTo("alice", `"create": {}`, `the accounts must be different`)
	copyTo("team", `"create": {"k": {"id": "c1"}}, "ifFromInState": "9"`, `stateMismatch`)
	copyTo("team", `"create": {"k": {"id": "c1"}}, "ifInState": "9"`, `stateMismatch`)
	copyTo("team", `"create": {"k": {"addressBookIds": {"b1": true}}, "l": {"id": "c1", "keywords": 3}}`, `"k":{"description":"the ID of the original is required"`, `"properties":["keywords"]`, `"created":null`)
	copyTo("team", `"create": {"k": {"id": "c1", "keywords": {"b": true}, "language": null}}, "ifInState": "0"`, `"created":{"k":{"id":"c1"}}`, `"newState":"1"`, `"oldState":"0"`)
	copyTo("team", `"create": {"k": {"id": "c1"}}`, `"k":{"description":"A contact with this uid exists already.","existingId":"c1","type":"alreadyExists"}`)
	alice.call(`["ContactCard/get", {"accountId": "team"}, "1"]`, `"created":"2020-01-01T00:00:00Z"`, `"keywords":{"b":true}`)
	alice.call(`["ContactCard/copy", {"fromAccountId": "bob", "accountId": "alice", "create": {}}, "0"]`, `fromAccountNotFound`)
}

func TestSearch(t *testing.T) {
	alice, _ := start(t)
	alice.set(`"create": {
		"a": {"uid": "1", "addressBookIds": {"b1": true}, "name": {"full": "Zoë de Vries", "components": [{"kind": "given", "value": "Zoë"}, {"kind": "surname", "value": "de Vries"}]}, "phones": {"p": {"number": "+1 555", "label": "Boat"}}},
		"b": {"uid": "2", "addressBookIds": {"b1": true}, "name": {"components": [{"kind": "given", "value": "Ángel"}, {"kind": "surname", "value": "Ruiz"}]}, "notes": {"n": {"note": "met Zoe"}}},
		"c": {"uid": "3", "addressBookIds": {"b1": true}, "kind": "group", "members": {"1": true}, "name": {"full": "Crew"}}}`, `"notCreated":null`)
	for query, want := range map[string]string{
		`"filter": {"text": "ZOE"}`:                                      `["c1","c2"]`,
		`"filter": {"name": "'zoë de'"}`:                                 `["c1"]`,
		`"filter": {"name/given": "vries"}`:                              `[]`,
		`"filter": {"name/surname": "vries", "phone": "555 boa"}`:        `["c1"]`,
		`"filter": {"hasMember": "1"}`:                                   `["c3"]`,
		`"filter": {"kind": "individual"}`:                               `["c1","c2"]`,
		`"filter": {"uid": "2"}`:                                         `["c2"]`,
		`"filter": {"inAddressBook": "b2"}`:                              `[]`,
		`"filter": {"createdAfter": "2100-01-01T00:00:00Z"}`:             `[]`,
		`"filter": {"operator": "NOT", "conditions": [{"note": "met"}]}`: `["c1","c3"]`,
		`"sort": [{"property": "name/given"}]`:                           `["c3","c2","c1"]`,
		`"sort": [{"property": "name/surname", "isAscending": false}]`:   `["c2","c1","c3"]`,
	} {
		alice.call(`["ContactCard/query", {"accountId": "alice", `+query+`}, "0"]`, `"ids":`+want)
	}
	alice.call(`["ContactCard/query", {"accountId": "alice", "sort": [{"property": "note"}]}, "0"]`, `unsupportedSort`)
	alice.call(`["ContactCard/query", {"accountId": "alice", "filter": {"text": "`+strings.Repeat("a ", 101)+`"}}, "0"]`, `unsupportedFilter`)
	alice.set(`"update": {"c2": {"notes": null}}, "destroy": ["c1"]`)
	alice.call(`["ContactCard/queryChanges", {"accountId": "alice", "filter": {"text": "zoe"}, "sinceQueryState": "3"}, "0"]`, `"added":[]`, `"removed":["c2","c1"]`)
}
