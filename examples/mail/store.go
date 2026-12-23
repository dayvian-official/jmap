package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dayvian-official/jmap"
	"github.com/dayvian-official/jmap/mail"
)

const maxDepth = 10

// store keeps all accounts. A write changes a copy of one account, which then
// takes the place of the old one or is thrown away.
type store struct {
	mu       sync.Mutex
	accounts map[jmap.ID]*box
	changed  func(jmap.ID)
}

type box struct {
	mailboxes   map[jmap.ID]mail.Mailbox
	subscribed  map[string]bool // user and mailbox
	emails      map[jmap.ID]email
	identities  map[jmap.ID]mail.Identity
	submissions map[jmap.ID]mail.Submission
	vacation    mail.VacationResponse
	blobs       map[jmap.ID]blob
	last        int                // for new IDs
	logs        map[string][]entry // what changed, by type
}

type email struct {
	mail.Email
	headers []mail.Header
	text    string
}

type blob struct {
	content []byte
	owner   string // may read it before an email uses it
	used    bool
}

// entry is one change. The state of a type is the length of its log.
type entry struct {
	id     jmap.ID
	kind   byte // 'c'reated, 'u'pdated or 'd'estroyed
	counts bool // only the numbers of a mailbox changed
}

func newStore() *store {
	s := &store{accounts: map[jmap.ID]*box{}, changed: func(jmap.ID) {}}
	for id, address := range map[jmap.ID]string{"alice": "alice@example.com", "bob": "bob@example.com", "team": "team@example.com"} {
		a := &box{
			mailboxes: map[jmap.ID]mail.Mailbox{}, subscribed: map[string]bool{}, emails: map[jmap.ID]email{},
			identities: map[jmap.ID]mail.Identity{}, submissions: map[jmap.ID]mail.Submission{}, blobs: map[jmap.ID]blob{},
			vacation: mail.VacationResponse{ID: "singleton"}, logs: map[string][]entry{},
		}
		for i, name := range []string{"Inbox", "Drafts", "Sent", "Archive", "Junk", "Trash"} {
			id := a.next("m")
			a.mailboxes[id] = mail.Mailbox{ID: id, Name: name, Role: new(strings.ToLower(name)), SortOrder: int64(i)}
			for user := range users {
				a.subscribed[user+" "+string(id)] = true
			}
		}
		a.identities["i0"] = mail.Identity{ID: "i0", Name: address, Email: address}
		s.accounts[id] = a
	}
	return s
}

func (a *box) next(prefix string) jmap.ID {
	a.last++
	return jmap.ID(prefix + strconv.Itoa(a.last))
}

func (a *box) state(kind string) jmap.State { return jmap.State(strconv.Itoa(len(a.logs[kind]))) }

func (a *box) log(kind string, e entry) { a.logs[kind] = append(a.logs[kind], e) }

func (a *box) clone() *box {
	c := *a
	c.mailboxes, c.subscribed, c.emails = maps.Clone(a.mailboxes), maps.Clone(a.subscribed), maps.Clone(a.emails)
	c.identities, c.submissions, c.blobs = maps.Clone(a.identities), maps.Clone(a.submissions), maps.Clone(a.blobs)
	c.logs = map[string][]entry{}
	for kind, log := range a.logs {
		c.logs[kind] = slices.Clip(log) // so append makes a copy
	}
	return &c
}

func (s *store) read(id jmap.ID, fn func(*box) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.accounts[id]
	if !ok {
		return jmap.ErrNotFound
	}
	return fn(a)
}

func (s *store) write(id jmap.ID, fn func(*box) error) error {
	err := s.read(id, func(a *box) error {
		c := a.clone()
		err := fn(c)
		if err == nil {
			s.accounts[id] = c
		}
		return err
	})
	if err == nil {
		s.changed(id)
	}
	return err
}

func (s *store) changes(id jmap.ID, kind string, since jmap.State, max int) (out jmap.Changes, err error) {
	err = s.read(id, func(a *box) error {
		log := a.logs[kind]
		from, err := strconv.Atoi(string(since))
		if err != nil || from < 0 || from > len(log) {
			return jmap.ErrCannotCalculateChanges
		}
		// One entry is about one object, so max entries never give too many IDs.
		to := min(len(log), from+max)
		first, last := map[jmap.ID]byte{}, map[jmap.ID]byte{}
		counts := kind == "Mailbox" && to > from
		for _, e := range log[from:to] {
			if first[e.id] == 0 {
				first[e.id] = e.kind
			}
			last[e.id] = e.kind
			counts = counts && e.counts
		}
		out = jmap.Changes{New: jmap.State(strconv.Itoa(to)), More: to < len(log)}
		if counts {
			out.Only = mail.CountProperties
		}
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
		return nil
	})
	return out, err
}

// pick returns the objects with these IDs, or all of them.
func pick[T any](m map[jmap.ID]T, ids []jmap.ID) []T {
	if ids == nil {
		ids = slices.Sorted(maps.Keys(m))
	}
	var out []T
	for _, id := range ids {
		if v, ok := m[id]; ok {
			out = append(out, v)
		}
	}
	return out
}

// Files

type blobStore struct{ *store }

func (s blobStore) Upload(ctx context.Context, account jmap.ID, _ string, content io.Reader) (jmap.ID, error) {
	b, err := io.ReadAll(content)
	if err != nil {
		return "", err
	}
	var id jmap.ID
	err = s.read(account, func(a *box) error {
		id = a.keep(b, jmap.UserFrom(ctx).Name)
		return nil
	})
	return id, err
}

func (a *box) keep(content []byte, owner string) jmap.ID {
	// The owner is part of the ID, or else an upload would tell whether
	// someone else has the same file.
	sum := sha256.Sum256(append([]byte(owner+"\x00"), content...))
	id := jmap.ID("b" + hex.EncodeToString(sum[:16]))
	if _, ok := a.blobs[id]; !ok {
		a.blobs[id] = blob{content: content, owner: owner, used: owner == ""}
	}
	return id
}

type download struct{ *bytes.Reader }

func (download) Close() error { return nil }

func (s blobStore) Download(ctx context.Context, account, id jmap.ID) (io.ReadCloser, error) {
	var out io.ReadCloser
	err := s.read(account, func(a *box) error {
		b, ok := a.blobs[id]
		if !ok || !b.used && b.owner != jmap.UserFrom(ctx).Name {
			return jmap.ErrNotFound
		}
		out = download{bytes.NewReader(b.content)}
		return nil
	})
	return out, err
}

// Mailboxes

type mailboxStore struct{ *store }

func (s mailboxStore) Get(ctx context.Context, account jmap.ID, ids []jmap.ID, _ []string) (out []mail.Mailbox, state jmap.State, err error) {
	err = s.read(account, func(a *box) error {
		out, state = pick(a.mailboxes, ids), a.state("Mailbox")
		for i := range out {
			a.count(&out[i], jmap.UserFrom(ctx).Name)
		}
		return nil
	})
	return out, state, err
}

func (s mailboxStore) Changes(_ context.Context, account jmap.ID, since jmap.State, max int) (jmap.Changes, error) {
	return s.changes(account, "Mailbox", since, max)
}

func (s mailboxStore) Write(ctx context.Context, account jmap.ID, fn func(jmap.Tx[mail.Mailbox]) error) error {
	return s.write(account, func(a *box) error {
		return fn(mailboxTx{a, jmap.UserFrom(ctx).Name, mail.RemoveEmails(ctx)})
	})
}

func unread(e email) bool { return !e.Keywords["$seen"] && !e.Keywords["$draft"] }

// count fills in what is not stored.
func (a *box) count(m *mail.Mailbox, user string) {
	m.MyRights = mail.AllRights
	m.MyRights.MayDelete = m.Role == nil
	m.IsSubscribed = a.subscribed[user+" "+string(m.ID)]
	var trash jmap.ID
	for _, b := range a.mailboxes {
		if b.Role != nil && *b.Role == "trash" {
			trash = b.ID
		}
	}
	// A message in the trash counts as a conversation of its own.
	unreadIn := map[jmap.ID]bool{}
	for _, e := range a.emails {
		inTrash := e.MailboxIDs[trash]
		if onlyTrash := inTrash && len(e.MailboxIDs) == 1; unread(e) && (m.ID == trash && inTrash || m.ID != trash && !onlyTrash) {
			unreadIn[e.ThreadID] = true
		}
	}
	threads := map[jmap.ID]bool{}
	m.TotalEmails, m.UnreadEmails, m.UnreadThreads = 0, 0, 0
	for _, e := range a.emails {
		if !e.MailboxIDs[m.ID] {
			continue
		}
		m.TotalEmails++
		if unread(e) {
			m.UnreadEmails++
		}
		if !threads[e.ThreadID] && unreadIn[e.ThreadID] {
			m.UnreadThreads++
		}
		threads[e.ThreadID] = true
	}
	m.TotalThreads = int64(len(threads))
}

type mailboxTx struct {
	a      *box
	user   string
	remove bool
}

func (t mailboxTx) State() (jmap.State, error) { return t.a.state("Mailbox"), nil }

func (t mailboxTx) save(m *mail.Mailbox, kind byte) error {
	depth := 1
	for up := m.ParentID; up != nil; depth++ {
		parent, ok := t.a.mailboxes[*up]
		if !ok || parent.ID == m.ID || depth >= maxDepth {
			return jmap.Invalid("the parent does not exist, is inside this mailbox, or is too deep", "parentId")
		}
		up = parent.ParentID
	}
	for _, b := range t.a.mailboxes {
		sameParent := b.ParentID == nil && m.ParentID == nil || b.ParentID != nil && m.ParentID != nil && *b.ParentID == *m.ParentID
		if b.ID != m.ID && (sameParent && b.Name == m.Name || b.Role != nil && m.Role != nil && *b.Role == *m.Role) {
			return jmap.ErrAlreadyExists
		}
	}
	if kind == 'c' {
		m.ID = t.a.next("m")
	}
	t.a.subscribed[t.user+" "+string(m.ID)] = m.IsSubscribed
	t.a.mailboxes[m.ID] = *m
	t.a.log("Mailbox", entry{id: m.ID, kind: kind})
	t.a.count(m, t.user)
	return nil
}

func (t mailboxTx) Create(m *mail.Mailbox) error { return t.save(m, 'c') }

func (t mailboxTx) Update(id jmap.ID, change func(*mail.Mailbox) error) error {
	m, ok := t.a.mailboxes[id]
	if !ok {
		return jmap.ErrNotFound
	}
	t.a.count(&m, t.user)
	if err := change(&m); err != nil {
		return err
	}
	return t.save(&m, 'u')
}

func (t mailboxTx) Destroy(id jmap.ID) error {
	m, ok := t.a.mailboxes[id]
	if !ok {
		return jmap.ErrNotFound
	}
	if m.Role != nil {
		return jmap.ErrForbidden
	}
	for _, b := range t.a.mailboxes {
		if b.ParentID != nil && *b.ParentID == id {
			return mail.ErrMailboxHasChild
		}
	}
	for _, e := range pick(t.a.emails, nil) {
		if !e.MailboxIDs[id] {
			continue
		}
		if !t.remove {
			return mail.ErrMailboxHasEmail
		}
		if len(e.MailboxIDs) == 1 {
			t.a.destroyEmail(e)
			continue
		}
		before := e
		e.MailboxIDs = maps.Clone(e.MailboxIDs)
		delete(e.MailboxIDs, id)
		t.a.saveEmail(&before, e)
	}
	delete(t.a.mailboxes, id)
	t.a.log("Mailbox", entry{id: id, kind: 'd'})
	return nil
}

// Emails and threads

type threadStore struct{ *store }

func (s threadStore) Get(_ context.Context, account jmap.ID, ids []jmap.ID, _ []string) (out []mail.Thread, state jmap.State, err error) {
	err = s.read(account, func(a *box) error {
		out, state = pick(a.threads(), ids), a.state("Thread")
		return nil
	})
	return out, state, err
}

func (s threadStore) Changes(_ context.Context, account jmap.ID, since jmap.State, max int) (jmap.Changes, error) {
	return s.changes(account, "Thread", since, max)
}

func (a *box) threads() map[jmap.ID]mail.Thread {
	out := map[jmap.ID]mail.Thread{}
	sorted := pick(a.emails, nil)
	slices.SortStableFunc(sorted, func(x, y email) int { return x.ReceivedAt.Compare(y.ReceivedAt.Time) })
	for _, e := range sorted {
		t := out[e.ThreadID]
		out[e.ThreadID] = mail.Thread{ID: e.ThreadID, EmailIDs: append(t.EmailIDs, e.ID)}
	}
	return out
}

// findThread returns the conversation that a message belongs to.
func (a *box) findThread(s *mail.Summary) jmap.ID {
	refs := func(s *mail.Summary) []string { return slices.Concat(s.MessageID, s.InReplyTo, s.References) }
	own := refs(s)
	for _, e := range pick(a.emails, nil) {
		if base(e.Summary) == base(s) && slices.ContainsFunc(refs(e.Summary), func(id string) bool { return slices.Contains(own, id) }) {
			return e.ThreadID
		}
	}
	return ""
}

func base(s *mail.Summary) string {
	if s.Subject == nil {
		return ""
	}
	return strings.ToLower(mail.BaseSubject(*s.Subject))
}

// saveEmail stores a message and writes down what else changed with it. Before
// is nil for a new one.
func (a *box) saveEmail(before *email, now email) {
	kind := byte('u')
	if before == nil {
		kind = 'c'
		_, known := a.threads()[now.ThreadID]
		a.log("Thread", entry{id: now.ThreadID, kind: map[bool]byte{true: 'u', false: 'c'}[known]})
		a.log("EmailDelivery", entry{id: now.ID, kind: 'c'})
	}
	a.emails[now.ID] = now
	a.log("Email", entry{id: now.ID, kind: kind})
	a.recount(before, now)
}

func (a *box) destroyEmail(e email) {
	delete(a.emails, e.ID)
	a.log("Email", entry{id: e.ID, kind: 'd'})
	_, left := a.threads()[e.ThreadID]
	a.log("Thread", entry{id: e.ThreadID, kind: map[bool]byte{true: 'u', false: 'd'}[left]})
	a.recount(&e, e)
}

// recount notes that the numbers of mailboxes changed, also of those with other
// messages in the conversation.
func (a *box) recount(before *email, now email) {
	touched := maps.Clone(now.MailboxIDs)
	if before != nil {
		maps.Copy(touched, before.MailboxIDs)
	}
	for _, e := range a.emails {
		if e.ThreadID == now.ThreadID {
			maps.Copy(touched, e.MailboxIDs)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(touched)) {
		a.log("Mailbox", entry{id: id, kind: 'u', counts: true})
	}
}

func (a *box) checkMailboxes(ids mail.Set[jmap.ID]) error {
	for id := range ids {
		if _, ok := a.mailboxes[id]; !ok {
			return jmap.Invalid("there is no such mailbox", "mailboxIds")
		}
	}
	return nil
}

func (a *box) add(e *mail.Email) error {
	if err := a.checkMailboxes(e.MailboxIDs); err != nil {
		return err
	}
	parsed, err := mail.Parse(e.Raw)
	if err != nil {
		return &jmap.Error{Type: "invalidEmail"}
	}
	e.ID, e.BlobID = a.next("e"), a.keep(e.Raw, "")
	if e.ThreadID = a.findThread(e.Summary); e.ThreadID == "" {
		e.ThreadID = a.next("t")
	}
	stored := email{*e, parsed.Headers, strings.ToLower(parsed.Text())}
	stored.Raw = nil
	a.saveEmail(nil, stored)
	return nil
}

type emailStore struct{ *store }

func (s emailStore) Get(_ context.Context, account jmap.ID, ids []jmap.ID, _ []string) (out []mail.Email, state jmap.State, err error) {
	err = s.read(account, func(a *box) error {
		for _, e := range pick(a.emails, ids) {
			out = append(out, e.Email)
		}
		state = a.state("Email")
		return nil
	})
	return out, state, err
}

func (s emailStore) Changes(_ context.Context, account jmap.ID, since jmap.State, max int) (jmap.Changes, error) {
	return s.changes(account, "Email", since, max)
}

func (s emailStore) Deliveries(_ context.Context, account jmap.ID) (state jmap.State, err error) {
	err = s.read(account, func(a *box) error {
		state = a.state("EmailDelivery")
		return nil
	})
	return state, err
}

func (s emailStore) Write(_ context.Context, account jmap.ID, fn func(jmap.Tx[mail.Email]) error) error {
	return s.write(account, func(a *box) error { return fn(emailTx{a}) })
}

type emailTx struct{ a *box }

func (t emailTx) State() (jmap.State, error) { return t.a.state("Email"), nil }
func (t emailTx) Create(e *mail.Email) error { return t.a.add(e) }

func (t emailTx) Update(id jmap.ID, change func(*mail.Email) error) error {
	e, ok := t.a.emails[id]
	if !ok {
		return jmap.ErrNotFound
	}
	before := e
	if err := change(&e.Email); err != nil {
		return err
	}
	if err := t.a.checkMailboxes(e.MailboxIDs); err != nil {
		return err
	}
	t.a.saveEmail(&before, e)
	return nil
}

func (t emailTx) Destroy(id jmap.ID) error {
	e, ok := t.a.emails[id]
	if !ok {
		return jmap.ErrNotFound
	}
	t.a.destroyEmail(e)
	return nil
}

// Identities, submissions and the vacation response

// table stores objects without rules of their own.
type table[T any] struct {
	a     *box
	kind  string
	items map[jmap.ID]T
	id    func(*T) *jmap.ID
}

func (t table[T]) State() (jmap.State, error) { return t.a.state(t.kind), nil }

func (t table[T]) Create(v *T) error {
	*t.id(v) = t.a.next(strings.ToLower(t.kind[:1]))
	t.items[*t.id(v)] = *v
	t.a.log(t.kind, entry{id: *t.id(v), kind: 'c'})
	return nil
}

func (t table[T]) Update(id jmap.ID, change func(*T) error) error {
	v, ok := t.items[id]
	if !ok {
		return jmap.ErrNotFound
	}
	if err := change(&v); err != nil {
		return err
	}
	t.items[id] = v
	t.a.log(t.kind, entry{id: id, kind: 'u'})
	return nil
}

func (t table[T]) Destroy(id jmap.ID) error {
	if _, ok := t.items[id]; !ok {
		return jmap.ErrNotFound
	}
	delete(t.items, id)
	t.a.log(t.kind, entry{id: id, kind: 'd'})
	return nil
}

type identityStore struct{ *store }

func (s identityStore) Get(_ context.Context, account jmap.ID, ids []jmap.ID, _ []string) (out []mail.Identity, state jmap.State, err error) {
	err = s.read(account, func(a *box) error {
		out, state = pick(a.identities, ids), a.state("Identity")
		for i := range out {
			out[i].MayDelete = out[i].ID != "i0"
		}
		return nil
	})
	return out, state, err
}

func (s identityStore) Changes(_ context.Context, account jmap.ID, since jmap.State, max int) (jmap.Changes, error) {
	return s.changes(account, "Identity", since, max)
}

func (s identityStore) Write(_ context.Context, account jmap.ID, fn func(jmap.Tx[mail.Identity]) error) error {
	return s.write(account, func(a *box) error {
		return fn(identityTx{table[mail.Identity]{a, "Identity", a.identities, func(i *mail.Identity) *jmap.ID { return &i.ID }}})
	})
}

type identityTx struct{ table[mail.Identity] }

func (t identityTx) Create(i *mail.Identity) error {
	// The only address someone may use is the one they already have.
	if !strings.EqualFold(i.Email, t.items["i0"].Email) {
		return mail.ErrForbiddenFrom
	}
	i.MayDelete = true
	return t.table.Create(i)
}

func (t identityTx) Destroy(id jmap.ID) error {
	if id == "i0" {
		return jmap.ErrForbidden
	}
	return t.table.Destroy(id)
}

type vacationStore struct{ *store }

func (s vacationStore) Get(_ context.Context, account jmap.ID, ids []jmap.ID, _ []string) (out []mail.VacationResponse, state jmap.State, err error) {
	err = s.read(account, func(a *box) error {
		out, state = pick(map[jmap.ID]mail.VacationResponse{"singleton": a.vacation}, ids), a.state("VacationResponse")
		return nil
	})
	return out, state, err
}

func (s vacationStore) Changes(_ context.Context, account jmap.ID, since jmap.State, max int) (jmap.Changes, error) {
	return s.changes(account, "VacationResponse", since, max)
}

func (s vacationStore) Write(_ context.Context, account jmap.ID, fn func(jmap.Tx[mail.VacationResponse]) error) error {
	return s.write(account, func(a *box) error {
		items := map[jmap.ID]mail.VacationResponse{"singleton": a.vacation}
		err := fn(table[mail.VacationResponse]{a, "VacationResponse", items, func(v *mail.VacationResponse) *jmap.ID { return &v.ID }})
		a.vacation = items["singleton"]
		return err
	})
}

type submissionStore struct{ *store }

func (s submissionStore) Get(_ context.Context, account jmap.ID, ids []jmap.ID, _ []string) (out []mail.Submission, state jmap.State, err error) {
	err = s.read(account, func(a *box) error {
		out, state = pick(a.submissions, ids), a.state("EmailSubmission")
		return nil
	})
	return out, state, err
}

func (s submissionStore) Changes(_ context.Context, account jmap.ID, since jmap.State, max int) (jmap.Changes, error) {
	return s.changes(account, "EmailSubmission", since, max)
}

func (s submissionStore) State(_ context.Context, account jmap.ID) (state jmap.State, err error) {
	err = s.read(account, func(a *box) error {
		state = a.state("EmailSubmission")
		return nil
	})
	return state, err
}

func (s submissionStore) table(a *box) table[mail.Submission] {
	return table[mail.Submission]{a, "EmailSubmission", a.submissions, func(v *mail.Submission) *jmap.ID { return &v.ID }}
}

func (s submissionStore) Update(_ context.Context, account, id jmap.ID, change func(*mail.Submission) error) error {
	return s.write(account, func(a *box) error { return s.table(a).Update(id, change) })
}

func (s submissionStore) Destroy(_ context.Context, account, id jmap.ID) error {
	return s.write(account, func(a *box) error { return s.table(a).Destroy(id) })
}

// Create delivers right away. A real server puts the message in a queue.
func (s submissionStore) Create(_ context.Context, account jmap.ID, v *mail.Submission) error {
	v.SendAt = jmap.UTCDate{Time: time.Now().UTC().Truncate(time.Second)}
	v.UndoStatus = mail.UndoFinal
	v.DeliveryStatus = map[string]*mail.DeliveryStatus{}
	for _, to := range v.Envelope.RcptTo {
		status := &mail.DeliveryStatus{SMTPReply: "550 5.7.1 This example only delivers to its own users", Delivered: "no", Displayed: "unknown"}
		if err := s.deliver(to.Email, v.Raw); err == nil {
			status.SMTPReply, status.Delivered = "250 2.1.5 Delivered", "yes"
		}
		v.DeliveryStatus[to.Email] = status
	}
	raw := v.Raw
	v.Raw = nil
	err := s.write(account, func(a *box) error { return s.table(a).Create(v) })
	v.Raw = raw
	return err
}

func (s submissionStore) deliver(address string, raw []byte) error {
	id, domain, _ := strings.Cut(strings.ToLower(address), "@")
	if domain != "example.com" {
		return jmap.ErrNotFound
	}
	parsed, err := mail.Parse(raw)
	if err != nil {
		return err
	}
	return s.write(jmap.ID(id), func(a *box) error {
		for _, m := range a.mailboxes {
			if m.Role != nil && *m.Role == "inbox" {
				return a.add(&mail.Email{
					MailboxIDs: mail.SetOf(m.ID), Keywords: mail.Set[string]{}, Size: int64(len(raw)),
					ReceivedAt: jmap.UTCDate{Time: time.Now().UTC().Truncate(time.Second)}, Summary: parsed.Summary(), Raw: raw,
				})
			}
		}
		return jmap.ErrNotFound
	})
}

// subscriptions keeps the push subscriptions.
type subscriptions struct {
	mu   sync.Mutex
	list []jmap.Subscription
}

func (s *subscriptions) List(_ context.Context, user string) ([]jmap.Subscription, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(s.list), func(v jmap.Subscription) bool { return v.User != user }), nil
}

func (s *subscriptions) Add(_ context.Context, v jmap.Subscription) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.list = append(s.list, v)
	return nil
}

func (s *subscriptions) Replace(_ context.Context, v jmap.Subscription) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.list, func(o jmap.Subscription) bool { return o.User == v.User && o.ID == v.ID })
	if i < 0 {
		return jmap.ErrNotFound
	}
	s.list[i] = v
	return nil
}

func (s *subscriptions) Delete(_ context.Context, user string, id jmap.ID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.list = slices.DeleteFunc(s.list, func(o jmap.Subscription) bool { return o.User == user && o.ID == id })
	return nil
}
