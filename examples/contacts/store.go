package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"sync"

	"github.com/dayvian-official/jmap"
	"github.com/dayvian-official/jmap/contacts"
)

// store keeps all accounts in memory, behind one lock.
type store struct {
	mu       sync.Mutex
	accounts map[jmap.ID]*account
	files    map[jmap.ID]file
}

type file struct {
	account jmap.ID
	owner   string // who uploaded it
	content []byte
}

type account struct {
	books    table[contacts.AddressBook]
	cards    table[contacts.Card]
	standard jmap.ID // the default address book
	// hidden has the address books that someone does not subscribe to.
	hidden map[string]bool
}

func (a *account) clone() *account {
	return &account{a.books.clone(), a.cards.clone(), a.standard, maps.Clone(a.hidden)}
}

func newStore(ids ...jmap.ID) *store {
	s := &store{accounts: map[jmap.ID]*account{}, files: map[jmap.ID]file{}}
	for _, id := range ids {
		a := &account{books: newTable[contacts.AddressBook]("b"), cards: newTable[contacts.Card]("c"), hidden: map[string]bool{}}
		a.standard = a.books.next()
		a.books.put(a.standard, contacts.AddressBook{ID: a.standard, Name: "Contacts", IsSubscribed: true}, 'c')
		s.accounts[id] = a
	}
	return s
}

// write runs fn on a copy, which stays if fn succeeds.
func (s *store) write(id jmap.ID, fn func(*account) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.accounts[id].clone()
	if err := fn(a); err != nil {
		return err
	}
	s.accounts[id] = a
	return nil
}

func (s *store) read(id jmap.ID, fn func(*account)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(s.accounts[id])
}

// table has the objects of one type, and a log of their changes. The state is
// the length of the log.
type table[T any] struct {
	letter string
	last   int
	rows   map[jmap.ID]T
	log    []change
}

type change struct {
	id   jmap.ID
	kind byte // 'c'reated, 'u'pdated or 'd'estroyed
}

func newTable[T any](letter string) table[T] { return table[T]{letter: letter, rows: map[jmap.ID]T{}} }

func (t table[T]) clone() table[T] {
	t.rows, t.log = maps.Clone(t.rows), slices.Clone(t.log)
	return t
}

func (t *table[T]) next() jmap.ID { t.last++; return jmap.ID(t.letter + strconv.Itoa(t.last)) }

func (t *table[T]) put(id jmap.ID, v T, kind byte) {
	t.rows[id] = v
	t.log = append(t.log, change{id, kind})
}

func (t *table[T]) remove(id jmap.ID) {
	delete(t.rows, id)
	t.log = append(t.log, change{id, 'd'})
}

func (t *table[T]) state() jmap.State { return jmap.State(strconv.Itoa(len(t.log))) }

func (t *table[T]) get(ids []jmap.ID) (found []T) {
	if ids == nil {
		ids = slices.Sorted(maps.Keys(t.rows))
	}
	for _, id := range ids {
		if v, ok := t.rows[id]; ok {
			found = append(found, v)
		}
	}
	return found
}

func (t *table[T]) changes(since jmap.State, max int) (jmap.Changes, error) {
	from, err := strconv.Atoi(string(since))
	if err != nil || from < 0 || from > len(t.log) {
		return jmap.Changes{}, jmap.ErrCannotCalculateChanges
	}
	// One entry is about one object, so max entries never give too many IDs.
	to := min(len(t.log), from+max)
	first, last := map[jmap.ID]byte{}, map[jmap.ID]byte{}
	for _, c := range t.log[from:to] {
		if first[c.id] == 0 {
			first[c.id] = c.kind
		}
		last[c.id] = c.kind
	}
	out := jmap.Changes{New: jmap.State(strconv.Itoa(to)), More: to < len(t.log)}
	for _, id := range slices.Sorted(maps.Keys(first)) {
		switch {
		case first[id] == 'c' && last[id] == 'd': // came and went
		case first[id] == 'c':
			out.Created = append(out.Created, id)
		case last[id] == 'd':
			out.Destroyed = append(out.Destroyed, id)
		default:
			out.Updated = append(out.Updated, id)
		}
	}
	return out, nil
}

// books are the address books.
type books struct{ *store }

// show adds what is not in the row itself.
func (a *account) show(b contacts.AddressBook, user string) contacts.AddressBook {
	b.IsDefault = b.ID == a.standard
	b.IsSubscribed = !a.hidden[user+" "+string(b.ID)]
	b.MyRights = contacts.AllRights
	return b
}

func (s books) Get(ctx context.Context, id jmap.ID, ids []jmap.ID, _ []string) (out []contacts.AddressBook, state jmap.State, err error) {
	s.read(id, func(a *account) {
		for _, b := range a.books.get(ids) {
			out = append(out, a.show(b, jmap.UserFrom(ctx).Name))
		}
		state = a.books.state()
	})
	return out, state, nil
}

func (s books) Changes(_ context.Context, id jmap.ID, since jmap.State, max int) (out jmap.Changes, err error) {
	s.read(id, func(a *account) { out, err = a.books.changes(since, max) })
	return out, err
}

func (s books) Write(ctx context.Context, id jmap.ID, fn func(jmap.Tx[contacts.AddressBook]) error) error {
	return s.write(id, func(a *account) error { return fn(booksTx{ctx, a}) })
}

type booksTx struct {
	ctx context.Context
	*account
}

func (t booksTx) State() (jmap.State, error) { return t.books.state(), nil }

func (t booksTx) save(b *contacts.AddressBook, kind byte) {
	user := jmap.UserFrom(t.ctx).Name
	delete(t.hidden, user+" "+string(b.ID))
	if !b.IsSubscribed {
		t.hidden[user+" "+string(b.ID)] = true
	}
	t.books.put(b.ID, *b, kind)
	*b = t.show(*b, user)
}

func (t booksTx) Create(b *contacts.AddressBook) error {
	b.ID = t.books.next()
	t.save(b, 'c')
	return nil
}

func (t booksTx) Update(id jmap.ID, change func(*contacts.AddressBook) error) error {
	b, ok := t.books.rows[id]
	if !ok {
		return jmap.ErrNotFound
	}
	b = t.show(b, jmap.UserFrom(t.ctx).Name)
	if err := change(&b); err != nil {
		return err
	}
	t.save(&b, 'u')
	return nil
}

func (t booksTx) Destroy(id jmap.ID) error {
	if _, ok := t.books.rows[id]; !ok {
		return jmap.ErrNotFound
	}
	if id == t.standard {
		return &jmap.Error{Type: "forbidden", Description: "This is the default address book."}
	}
	var inside []contacts.Card
	for _, c := range t.cards.get(nil) {
		if c.AddressBookIDs[id] {
			inside = append(inside, c)
		}
	}
	if len(inside) > 0 && !contacts.RemoveContents(t.ctx) {
		return contacts.ErrHasContents
	}
	for _, c := range inside {
		if len(c.AddressBookIDs) == 1 {
			t.cards.remove(c.ID)
			continue
		}
		c.AddressBookIDs = maps.Clone(c.AddressBookIDs)
		delete(c.AddressBookIDs, id)
		t.cards.put(c.ID, c, 'u')
	}
	t.books.remove(id)
	return nil
}

// SetDefault implements [jmap.DefaultTx].
func (t booksTx) SetDefault(id jmap.ID) (jmap.ID, error) {
	before := t.standard
	b, ok := t.books.rows[id]
	if !ok {
		return "", jmap.ErrNotFound
	}
	if id != before {
		t.standard = id
		t.books.put(id, b, 'u')
		t.books.put(before, t.books.rows[before], 'u')
	}
	return before, nil
}

// cards are the contacts. The package does the searching.
type cards struct{ *store }

func (s cards) Get(_ context.Context, id jmap.ID, ids []jmap.ID, _ []string) (out []contacts.Card, state jmap.State, err error) {
	s.read(id, func(a *account) { out, state = a.cards.get(ids), a.cards.state() })
	return out, state, nil
}

func (s cards) Changes(_ context.Context, id jmap.ID, since jmap.State, max int) (out jmap.Changes, err error) {
	s.read(id, func(a *account) { out, err = a.cards.changes(since, max) })
	return out, err
}

func (s cards) Write(_ context.Context, id jmap.ID, fn func(jmap.Tx[contacts.Card]) error) error {
	return s.write(id, func(a *account) error { return fn(cardsTx{a}) })
}

type cardsTx struct{ *account }

func (t cardsTx) State() (jmap.State, error) { return t.cards.state(), nil }

func (t cardsTx) check(c *contacts.Card) error {
	for id := range c.AddressBookIDs {
		if _, ok := t.books.rows[id]; !ok {
			return jmap.Invalid("this address book does not exist", "addressBookIds")
		}
	}
	for id, one := range t.cards.rows {
		if id != c.ID && one.UID == c.UID {
			return contacts.ErrDuplicate(id)
		}
	}
	return nil
}

func (t cardsTx) Create(c *contacts.Card) error {
	if err := t.check(c); err != nil {
		return err
	}
	c.ID = t.cards.next()
	t.cards.put(c.ID, *c, 'c')
	return nil
}

func (t cardsTx) Update(id jmap.ID, change func(*contacts.Card) error) error {
	c, ok := t.cards.rows[id]
	if !ok {
		return jmap.ErrNotFound
	}
	if err := change(&c); err != nil {
		return err
	}
	if err := t.check(&c); err != nil {
		return err
	}
	t.cards.put(id, c, 'u')
	return nil
}

func (t cardsTx) Destroy(id jmap.ID) error {
	if _, ok := t.cards.rows[id]; !ok {
		return jmap.ErrNotFound
	}
	t.cards.remove(id)
	return nil
}

// files are the photos. This store never deletes one.
type files struct{ *store }

func (s files) Upload(ctx context.Context, id jmap.ID, _ string, content io.Reader) (jmap.ID, error) {
	raw, err := io.ReadAll(content)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	blob := jmap.ID(fmt.Sprintf("f%d", len(s.files)+1))
	s.files[blob] = file{id, jmap.UserFrom(ctx).Name, raw}
	return blob, nil
}

func (s files) Download(ctx context.Context, id, blob jmap.ID) (io.ReadCloser, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, ok := s.files[blob]
	if !ok || f.account != id {
		return nil, jmap.ErrNotFound
	}
	// Others can only read it when it is in a card.
	readable := f.owner == jmap.UserFrom(ctx).Name
	for _, c := range s.accounts[id].cards.rows {
		for _, m := range c.Media {
			readable = readable || m.BlobID == blob
		}
	}
	if !readable {
		return nil, jmap.ErrNotFound
	}
	return struct {
		io.ReadSeeker
		io.Closer
	}{bytes.NewReader(f.content), io.NopCloser(nil)}, nil
}
