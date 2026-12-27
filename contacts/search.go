package contacts

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/dayvian-official/jmap"
)

// Filter has the conditions of RFC 9610, section 3.3.1. A text is split with
// [jmap.Words], and a card has to contain every word.
type Filter struct {
	InAddressBook *jmap.ID      `json:"inAddressBook"`
	UID           *string       `json:"uid"`
	HasMember     *string       `json:"hasMember"`
	Kind          *string       `json:"kind"`
	CreatedBefore *jmap.UTCDate `json:"createdBefore"` // not the moment itself
	CreatedAfter  *jmap.UTCDate `json:"createdAfter"`  // or the moment itself
	UpdatedBefore *jmap.UTCDate `json:"updatedBefore"`
	UpdatedAfter  *jmap.UTCDate `json:"updatedAfter"`
	Text          string        `json:"text"` // anywhere in the card
	Name          string        `json:"name"`
	Given         string        `json:"name/given"`
	Surname       string        `json:"name/surname"`
	Surname2      string        `json:"name/surname2"`
	Nickname      string        `json:"nickname"`
	Organization  string        `json:"organization"`
	Email         string        `json:"email"`
	Phone         string        `json:"phone"`
	OnlineService string        `json:"onlineService"`
	Address       string        `json:"address"`
	Note          string        `json:"note"`
}

// Sorts are the properties that [Search] can sort on.
var Sorts = []string{"created", "updated", "name/given", "name/surname", "name/surname2"}

// maxWords is how many words a search can look for.
const maxWords = 100

// Search finds and sorts cards. Pass every card of the account to Add, and call
// IDs at the end. It ignores capitals and accents, and also finds parts of
// words. Names sort without them too, so the order is the same in every
// language.
type Search struct {
	filter *jmap.Filter[condition]
	sort   []jmap.Sort
	found  []match
}

type match struct {
	id   jmap.ID
	keys []string
}

// condition is a [Filter] with its words, by the part of a card.
type condition struct {
	Filter
	words map[string][]string
}

// NewSearch prepares a search. It returns [jmap.ErrUnsupportedFilter] or
// [jmap.ErrUnsupportedSort] for what it cannot do.
func NewSearch(filter *jmap.Filter[Filter], sort []jmap.Sort) (*Search, error) {
	for _, by := range sort {
		if !slices.Contains(Sorts, by.Property) {
			return nil, jmap.ErrUnsupportedSort
		}
	}
	left := maxWords
	f, err := prepare(filter, &left)
	return &Search{filter: f, sort: sort}, err
}

func prepare(f *jmap.Filter[Filter], left *int) (*jmap.Filter[condition], error) {
	if f == nil {
		return nil, nil
	}
	c := f.Condition
	out := &jmap.Filter[condition]{Operator: f.Operator, Condition: condition{c, map[string][]string{}}}
	for part, text := range map[string]string{
		"": c.Text, "name": c.Name, "given": c.Given, "surname": c.Surname, "surname2": c.Surname2, "nickname": c.Nickname,
		"organization": c.Organization, "email": c.Email, "phone": c.Phone, "online": c.OnlineService, "address": c.Address, "note": c.Note,
	} {
		for _, word := range jmap.Words(text) {
			if *left--; *left < 0 {
				return nil, jmap.ErrUnsupportedFilter
			}
			out.Condition.words[part] = append(out.Condition.words[part], fold(word))
		}
	}
	for i := range f.Conditions {
		one, err := prepare(&f.Conditions[i], left)
		if err != nil {
			return nil, err
		}
		out.Conditions = append(out.Conditions, *one)
	}
	return out, nil
}

// Add looks at one card.
func (s *Search) Add(c *Card) {
	var texts map[string]string // only made if a condition needs it
	if !s.filter.Match(func(f condition) bool {
		if len(f.words) > 0 && texts == nil {
			texts = textsOf(c)
		}
		return f.match(c, texts)
	}) {
		return
	}
	m := match{id: c.ID}
	for _, by := range s.sort {
		m.keys = append(m.keys, sortKey(c, by.Property))
	}
	s.found = append(s.found, m)
}

// IDs returns the cards that match, in order.
func (s *Search) IDs() []jmap.ID {
	slices.SortFunc(s.found, func(a, b match) int {
		for i, by := range s.sort {
			c := cmp.Compare(a.keys[i], b.keys[i])
			if by.Descending {
				c = -c
			}
			if c != 0 {
				return c
			}
		}
		return cmp.Compare(a.id, b.id)
	})
	ids := make([]jmap.ID, len(s.found))
	for i, m := range s.found {
		ids[i] = m.id
	}
	return ids
}

func (f condition) match(c *Card, texts map[string]string) bool {
	before := func(limit, at *jmap.UTCDate) bool { return limit == nil || at != nil && at.Before(limit.Time) }
	after := func(limit, at *jmap.UTCDate) bool { return limit == nil || at != nil && !at.Before(limit.Time) }
	if f.InAddressBook != nil && !c.AddressBookIDs[*f.InAddressBook] ||
		f.UID != nil && *f.UID != c.UID ||
		f.HasMember != nil && !c.Members[*f.HasMember] ||
		f.Kind != nil && *f.Kind != cmp.Or(c.Kind, "individual") ||
		!before(f.CreatedBefore, c.Created) || !after(f.CreatedAfter, c.Created) ||
		!before(f.UpdatedBefore, c.Updated) || !after(f.UpdatedAfter, c.Updated) {
		return false
	}
	for part, words := range f.words {
		for _, word := range words {
			if !strings.Contains(texts[part], word) {
				return false
			}
		}
	}
	return true
}

// fold takes away capitals and accents.
func fold(s string) string {
	return strings.ToLower(strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		return r
	}, norm.NFD.String(s)))
}

func sortKey(c *Card, property string) string {
	date := func(d *jmap.UTCDate) string {
		if d == nil {
			return ""
		}
		return d.UTC().Format("2006-01-02T15:04:05.000000000")
	}
	switch property {
	case "created":
		return date(c.Created)
	case "updated":
		return date(c.Updated)
	}
	if c.Name != nil {
		for _, part := range c.Name.Components {
			if "name/"+part.Kind == property {
				return fold(part.Value)
			}
		}
	}
	return ""
}

// textsOf returns what people look for in a card, by part. The part without a
// name has everything.
func textsOf(c *Card) map[string]string {
	parts := map[string][]string{}
	add := func(part string, texts ...string) { parts[part] = append(parts[part], texts...) }
	if c.Name != nil {
		add("name", c.Name.Full)
		for _, one := range c.Name.Components {
			add("name", one.Value)
			add(one.Kind, one.Value)
		}
	}
	for _, v := range c.Nicknames {
		add("nickname", v.Name)
	}
	for _, v := range c.Organizations {
		add("organization", v.Name)
		for _, unit := range v.Units {
			add("more", unit.Name)
		}
	}
	for _, v := range c.Titles {
		add("more", v.Name)
	}
	for _, v := range c.Emails {
		add("email", v.Address, v.Label)
	}
	for _, v := range c.Phones {
		add("phone", v.Number, v.Label)
	}
	for _, v := range c.OnlineServices {
		add("online", v.Service, v.URI, v.User, v.Label)
	}
	for _, v := range c.Addresses {
		add("address", v.Full)
		for _, one := range v.Components {
			add("address", one.Value)
		}
	}
	for _, v := range c.Notes {
		add("note", v.Note)
	}
	for _, v := range c.Links {
		add("more", v.URI, v.Label)
	}
	for _, v := range c.PersonalInfo {
		add("more", v.Value, v.Label)
	}
	for word := range c.Keywords {
		add("more", word)
	}
	out := map[string]string{}
	var all []string
	for part, texts := range parts {
		out[part] = fold(strings.Join(texts, "\n"))
		all = append(all, out[part])
	}
	out[""] = strings.Join(all, "\n")
	return out
}

// searcher searches for storage that cannot do it.
type searcher struct{ cards jmap.Reader[Card] }

func (s searcher) list(ctx context.Context, account jmap.ID, filter *jmap.Filter[Filter], sort []jmap.Sort) ([]jmap.ID, jmap.State, error) {
	search, err := NewSearch(filter, sort)
	if err != nil {
		return nil, "", err
	}
	all, state, err := s.cards.Get(ctx, account, nil, nil)
	if err != nil {
		return nil, "", err
	}
	for i := range all {
		search.Add(&all[i])
	}
	return search.IDs(), state, nil
}

func (s searcher) Query(ctx context.Context, account jmap.ID, q jmap.Query[Filter]) (jmap.Result, error) {
	ids, state, err := s.list(ctx, account, q.Filter, q.Sort)
	if err != nil {
		return jmap.Result{}, err
	}
	r, err := q.Page(ids, state)
	r.Changes = true
	return r, err
}

func (s searcher) QueryChanges(ctx context.Context, account jmap.ID, q jmap.Since[Filter]) (jmap.Delta, error) {
	ids, state, err := s.list(ctx, account, q.Filter, q.Sort)
	if err != nil {
		return jmap.Delta{}, err
	}
	ch, err := s.cards.Changes(ctx, account, q.State, max(q.Max, 1))
	if err != nil {
		return jmap.Delta{}, err
	}
	if ch.New != state && !ch.More {
		return jmap.Delta{}, jmap.ErrCannotCalculateChanges // something changed in between
	}
	return q.Delta(ids, ch)
}
