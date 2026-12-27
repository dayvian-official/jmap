// Package quotas tells clients how much they may store and send (RFC 9425).
package quotas

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/dayvian-official/jmap"
	"github.com/dayvian-official/jmap/internal/storage"
)

// Capability is the capability of RFC 9425.
const Capability = "urn:ietf:params:jmap:quota"

// Quota is one limit, and how much of it is used.
type Quota struct {
	ID           jmap.ID `json:"id"`
	ResourceType string  `json:"resourceType"` // Count or Octets
	Used         int64   `json:"used"`
	HardLimit    int64   `json:"hardLimit"` // nothing can be added above this
	Scope        string  `json:"scope"`     // Account, Domain or Global
	Name         string  `json:"name"`

	// Types are the types that this is about, such as "Email". The package only
	// shows those that the client asks for with a capability, and leaves out a
	// quota without any.
	Types []string `json:"types"`

	WarnLimit   *int64  `json:"warnLimit"` // clients can warn from here
	SoftLimit   *int64  `json:"softLimit"` // the server refuses some things from here
	Description *string `json:"description"`
}

// Values of [Quota.ResourceType] and [Quota.Scope]. Show a quota for a domain or
// for everyone only to administrators, because it tells what others do.
const (
	Count  = "count"
	Octets = "octets"

	Account = "account"
	Domain  = "domain"
	Global  = "global"
)

// Filter has the conditions of RFC 9425, section 4.4.
type Filter struct {
	Name         string  `json:"name"` // ignores capitals and accents
	Scope        *string `json:"scope"`
	ResourceType *string `json:"resourceType"`
	Type         *string `json:"type"`
}

// Register adds quotas to the server. Clients can only read them. When only Used
// changed, the store can say so with [jmap.Changes.Only], which is often. Refuse
// what goes over a limit with [jmap.ErrOverQuota] in the other stores.
func Register(s *jmap.Server, store jmap.Reader[Quota]) {
	if store == nil {
		panic("quotas: the store is required")
	}
	r := reader{store}
	jmap.Register(s, Capability, "Quota", jmap.Reader[Quota](r))
	jmap.RegisterQuery(s, "Quota", storage.Querier(jmap.Reader[Quota](r), newSearch))
	s.Wrap("Quota/changes", jmap.WithUpdatedProperties)
	for _, name := range []string{"get", "changes", "query", "queryChanges"} {
		s.Wrap("Quota/"+name, func(next jmap.Handler) jmap.Handler {
			return func(ctx context.Context, c *jmap.Call) (any, error) {
				return next(context.WithValue(ctx, usesKey{}, c.Uses), c)
			}
		})
	}
}

type usesKey struct{}

// reader leaves out what the client does not know.
type reader struct{ store jmap.Reader[Quota] }

func (r reader) Get(ctx context.Context, account jmap.ID, ids []jmap.ID, properties []string) ([]Quota, jmap.State, error) {
	if properties != nil && !slices.Contains(properties, "types") {
		properties = append(slices.Clone(properties), "types")
	}
	all, state, err := r.store.Get(ctx, account, ids, properties)
	uses, _ := ctx.Value(usesKey{}).(func(string) bool)
	if err != nil || uses == nil {
		return nil, state, err
	}
	var out []Quota
	for _, q := range all {
		q.Types = slices.DeleteFunc(slices.Clone(q.Types), func(name string) bool { return !uses(name) })
		if len(q.Types) > 0 {
			out = append(out, q)
		}
	}
	return out, state, nil
}

func (r reader) Changes(ctx context.Context, account jmap.ID, since jmap.State, max int) (jmap.Changes, error) {
	out, err := r.store.Changes(ctx, account, since, max)
	if err != nil || len(out.Created)+len(out.Updated) == 0 {
		return out, err
	}
	seen, _, err := r.Get(ctx, account, slices.Concat(out.Created, out.Updated), nil)
	if err != nil {
		return out, err
	}
	hidden := func(id jmap.ID) bool {
		return !slices.ContainsFunc(seen, func(q Quota) bool { return q.ID == id })
	}
	out.Created = slices.DeleteFunc(slices.Clone(out.Created), hidden)
	out.Updated = slices.DeleteFunc(slices.Clone(out.Updated), hidden)
	return out, nil
}

type search struct {
	filter *jmap.Filter[Filter]
	sort   []jmap.Sort
	found  []Quota
}

func newSearch(filter *jmap.Filter[Filter], sort []jmap.Sort) (storage.Search[Quota], error) {
	for _, by := range sort {
		if by.Property != "name" && by.Property != "used" {
			return nil, jmap.ErrUnsupportedSort
		}
	}
	return &search{filter: filter, sort: sort}, nil
}

func (s *search) Add(q *Quota) {
	if s.filter.Match(func(f Filter) bool {
		return strings.Contains(storage.Fold(q.Name), storage.Fold(f.Name)) && (f.Scope == nil || *f.Scope == q.Scope) &&
			(f.ResourceType == nil || *f.ResourceType == q.ResourceType) && (f.Type == nil || slices.Contains(q.Types, *f.Type))
	}) {
		s.found = append(s.found, *q)
	}
}

func (s *search) IDs() []jmap.ID {
	slices.SortFunc(s.found, func(a, b Quota) int {
		for _, by := range s.sort {
			c := cmp.Compare(a.Used, b.Used)
			if by.Property == "name" {
				c = cmp.Compare(storage.Fold(a.Name), storage.Fold(b.Name))
			}
			if by.Descending {
				c = -c
			}
			if c != 0 {
				return c
			}
		}
		return cmp.Compare(a.ID, b.ID)
	})
	ids := make([]jmap.ID, len(s.found))
	for i, q := range s.found {
		ids[i] = q.ID
	}
	return ids
}
