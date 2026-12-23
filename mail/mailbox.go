package mail

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strings"

	"golang.org/x/text/unicode/norm"

	"github.com/dayvian-official/jmap"
)

// Mailbox is a folder. Storage must keep to these rules:
//
//   - Two folders with the same parent cannot have the same name, and two
//     folders in an account cannot have the same role. Return
//     [jmap.ErrAlreadyExists].
//   - A folder cannot be inside itself, also not further down.
//   - Return [ErrMailboxHasChild] for destroying a folder with others in it,
//     and [ErrMailboxHasEmail] for one with messages, unless [RemoveEmails]
//     says that they may go. A message that is in no other folder is then
//     destroyed.
//   - IsSubscribed is stored for each user separately.
type Mailbox struct {
	ID            jmap.ID       `json:"id"`
	Name          string        `json:"name"`
	ParentID      *jmap.ID      `json:"parentId"`
	Role          *string       `json:"role"`
	SortOrder     int64         `json:"sortOrder"`
	TotalEmails   int64         `json:"totalEmails" jmap:"server"`
	UnreadEmails  int64         `json:"unreadEmails" jmap:"server"`
	TotalThreads  int64         `json:"totalThreads" jmap:"server"`
	UnreadThreads int64         `json:"unreadThreads" jmap:"server"`
	MyRights      MailboxRights `json:"myRights" jmap:"server"`
	IsSubscribed  bool          `json:"isSubscribed"`
}

// SetDefaults implements [jmap.Defaulter].
func (m *Mailbox) SetDefaults() { m.IsSubscribed = true }

// CountProperties are the properties of a [Mailbox] that change when mail
// arrives or is read. If nothing else changed, set [jmap.Changes.Only] to them,
// so clients load less.
var CountProperties = []string{"totalEmails", "unreadEmails", "totalThreads", "unreadThreads"}

// MailboxRights is what the user may do with a folder.
type MailboxRights struct {
	MayReadItems   bool `json:"mayReadItems"`
	MayAddItems    bool `json:"mayAddItems"`
	MayRemoveItems bool `json:"mayRemoveItems"`
	MaySetSeen     bool `json:"maySetSeen"`
	MaySetKeywords bool `json:"maySetKeywords"`
	MayCreateChild bool `json:"mayCreateChild"`
	MayRename      bool `json:"mayRename"`
	MayDelete      bool `json:"mayDelete"`
	MaySubmit      bool `json:"maySubmit"`
}

// AllRights is what someone may do with their own folders.
var AllRights = MailboxRights{true, true, true, true, true, true, true, true, true}

type removeEmailsKey struct{}

// RemoveEmails reports, inside a write to Mailboxes, whether destroying a
// folder may also remove the messages in it.
func RemoveEmails(ctx context.Context) bool { return ctx.Value(removeEmailsKey{}) != nil }

func (m *server) registerMailboxes(s *jmap.Server) {
	store := mailboxes{m.Mailboxes, m}
	if w, ok := m.Mailboxes.(jmap.Writer[Mailbox]); ok {
		jmap.Register(s, Capability, "Mailbox", mailboxWriter{store, w})
		s.Wrap("Mailbox/set", func(next jmap.Handler) jmap.Handler {
			return func(ctx context.Context, c *jmap.Call) (any, error) {
				remove := false
				if err := c.Take("onDestroyRemoveEmails", &remove); err != nil {
					return nil, err
				}
				if remove {
					ctx = context.WithValue(ctx, removeEmailsKey{}, true)
				}
				return next(ctx, c)
			}
		})
	} else {
		jmap.Register(s, Capability, "Mailbox", store)
	}
	s.Wrap("Mailbox/changes", jmap.WithUpdatedProperties)
	jmap.RegisterQuery(s, "Mailbox", store)
	s.Wrap("Mailbox/query", func(next jmap.Handler) jmap.Handler {
		return func(ctx context.Context, c *jmap.Call) (any, error) {
			var t tree
			if err := c.Take("sortAsTree", &t.sort); err != nil {
				return nil, err
			}
			if err := c.Take("filterAsTree", &t.filter); err != nil {
				return nil, err
			}
			return next(context.WithValue(ctx, tree{}, t), c)
		}
	})
}

// maxTree is how deep a tree is sorted.
const maxTree = 100

type tree struct{ sort, filter bool }

type mailboxes struct {
	jmap.Reader[Mailbox]
	m *server
}

type mailboxWriter struct {
	mailboxes
	w jmap.Writer[Mailbox]
}

func (s mailboxWriter) Write(ctx context.Context, account jmap.ID, fn func(jmap.Tx[Mailbox]) error) error {
	return s.w.Write(ctx, account, func(tx jmap.Tx[Mailbox]) error { return fn(mailboxTx{tx, s.m}) })
}

type mailboxTx struct {
	jmap.Tx[Mailbox]
	m *server
}

// roles are the names that IANA has for the purpose of a folder.
var roles = []string{"all", "archive", "drafts", "flagged", "important", "inbox", "junk", "memos", "scheduled", "sent", "snoozed", "subscribed", "trash"}

func (t mailboxTx) check(b *Mailbox) error {
	var bad []string
	b.Name = norm.NFC.String(b.Name)
	if b.Name == "" || len(b.Name) > t.m.Limits.MailboxName || hasControl(b.Name) || strings.Contains(b.Name, "\t") {
		bad = append(bad, "name")
	}
	if b.Role != nil && !slices.Contains(roles, *b.Role) {
		bad = append(bad, "role")
	}
	if b.SortOrder < 0 || b.SortOrder >= 1<<31 {
		bad = append(bad, "sortOrder")
	}
	if b.ParentID != nil && *b.ParentID == b.ID {
		bad = append(bad, "parentId")
	}
	if bad != nil {
		return jmap.Invalid("", bad...)
	}
	return nil
}

func (t mailboxTx) Create(b *Mailbox) error {
	if err := t.check(b); err != nil {
		return err
	}
	if b.ParentID == nil && t.m.Limits.FixedTopLevel {
		return jmap.ErrForbidden
	}
	return t.Tx.Create(b)
}

func (t mailboxTx) Update(id jmap.ID, change func(*Mailbox) error) error {
	return t.Tx.Update(id, func(b *Mailbox) error {
		if err := change(b); err != nil {
			return err
		}
		return t.check(b)
	})
}

// mailboxFilter keeps null apart from a condition that is not there.
type mailboxFilter struct {
	ParentID     jsontext.Value `json:"parentId"`
	Name         *string        `json:"name"`
	Role         jsontext.Value `json:"role"`
	HasAnyRole   *bool          `json:"hasAnyRole"`
	IsSubscribed *bool          `json:"isSubscribed"`
}

func matches[T ~string](want jsontext.Value, have *T) (bool, error) {
	if want == nil {
		return true, nil
	}
	if want.Kind() == 'n' {
		return have == nil, nil
	}
	var s T
	if err := json.Unmarshal(want, &s); err != nil {
		return false, err
	}
	return have != nil && *have == s, nil
}

func (f mailboxFilter) match(b Mailbox) (bool, error) {
	parent, err1 := matches(f.ParentID, b.ParentID)
	role, err2 := matches(f.Role, b.Role)
	if err1 != nil || err2 != nil {
		return false, &jmap.Error{Type: "invalidArguments", Description: "parentId and role must be text or null"}
	}
	return parent && role &&
		(f.Name == nil || strings.Contains(strings.ToLower(b.Name), strings.ToLower(norm.NFC.String(*f.Name)))) &&
		(f.HasAnyRole == nil || *f.HasAnyRole == (b.Role != nil)) &&
		(f.IsSubscribed == nil || *f.IsSubscribed == b.IsSubscribed), nil
}

// list returns the whole result of a query. An account has few folders, so this
// needs no help from storage.
func (s mailboxes) list(ctx context.Context, account jmap.ID, f *jmap.Filter[mailboxFilter], sort []jmap.Sort) ([]jmap.ID, jmap.State, error) {
	for _, by := range sort {
		if by.Property != "name" && by.Property != "sortOrder" {
			return nil, "", jmap.ErrUnsupportedSort
		}
	}
	all, state, err := s.Get(ctx, account, nil, nil)
	if err != nil {
		return nil, "", err
	}
	t, _ := ctx.Value(tree{}).(tree)
	byID := map[jmap.ID]Mailbox{}
	match := map[jmap.ID]bool{}
	for _, b := range all {
		byID[b.ID] = b
		var wrong error
		match[b.ID] = f.Match(func(c mailboxFilter) bool {
			ok, err := c.match(b)
			if err != nil {
				wrong = err
			}
			return ok
		})
		if wrong != nil {
			return nil, "", wrong
		}
	}
	// path returns a folder and the folders around it, the outer one first, and
	// whether all of them match. It keeps the outer ones if there are too many.
	path := func(id jmap.ID) (out []jmap.ID, ok bool) {
		ok = true
		for range all {
			b, found := byID[id]
			if !found {
				break
			}
			out = append(out, id)
			ok = ok && match[id]
			if b.ParentID == nil {
				break
			}
			id = *b.ParentID
		}
		slices.Reverse(out)
		return slices.Clone(out[:min(len(out), maxTree)]), ok
	}
	compare := func(a, b Mailbox) int {
		for _, by := range sort {
			c := 0
			switch by.Property {
			case "name":
				c = cmp.Or(strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), strings.Compare(a.Name, b.Name))
			case "sortOrder":
				c = cmp.Compare(a.SortOrder, b.SortOrder)
			}
			if by.Descending {
				c = -c
			}
			if c != 0 {
				return c
			}
		}
		return cmp.Compare(a.ID, b.ID)
	}
	var found []Mailbox
	paths := map[jmap.ID][]jmap.ID{}
	for _, b := range all {
		ok := match[b.ID]
		if t.sort || t.filter {
			around, visible := path(b.ID)
			paths[b.ID] = around
			ok = ok && (visible || !t.filter)
		}
		if ok {
			found = append(found, b)
		}
	}
	slices.SortFunc(found, func(a, b Mailbox) int {
		if !t.sort {
			return compare(a, b)
		}
		x, y := paths[a.ID], paths[b.ID]
		for i := range min(len(x), len(y)) {
			if x[i] != y[i] {
				return compare(byID[x[i]], byID[y[i]])
			}
		}
		if c := cmp.Compare(len(x), len(y)); c != 0 {
			return c
		}
		return compare(a, b)
	})
	ids := make([]jmap.ID, len(found))
	for i, b := range found {
		ids[i] = b.ID
	}
	return ids, state, nil
}

func (s mailboxes) Query(ctx context.Context, account jmap.ID, q jmap.Query[mailboxFilter]) (jmap.Result, error) {
	ids, state, err := s.list(ctx, account, q.Filter, q.Sort)
	if err != nil {
		return jmap.Result{}, err
	}
	r, err := q.Page(ids, state)
	// In a tree the place of a folder also depends on the folders around it.
	t, _ := ctx.Value(tree{}).(tree)
	r.Changes = t == tree{}
	return r, err
}

func (s mailboxes) QueryChanges(ctx context.Context, account jmap.ID, q jmap.Since[mailboxFilter]) (jmap.Delta, error) {
	ids, state, err := s.list(ctx, account, q.Filter, q.Sort)
	if err != nil {
		return jmap.Delta{}, err
	}
	ch, err := s.Changes(ctx, account, q.State, max(q.Max, 1))
	if err != nil {
		return jmap.Delta{}, err
	}
	if ch.New != state && !ch.More {
		return jmap.Delta{}, jmap.ErrCannotCalculateChanges // something changed in between
	}
	return q.Delta(ids, ch)
}
