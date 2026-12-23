package jmap

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Querier searches and sorts objects. F is a struct with the conditions that a
// client can filter on, such as
//
//	type Filter struct {
//		Done *bool  `json:"done"`
//		Text string `json:"text"`
//	}
type Querier[F any] interface {
	// Query returns the IDs that match, in order. If the filter or sort is
	// not possible, return [ErrUnsupportedFilter] or [ErrUnsupportedSort].
	// Objects that compare as equal must keep the same order every time.
	Query(ctx context.Context, account ID, q Query[F]) (Result, error)
}

// QueryChanger is an optional addition to [Querier]. Without it a client
// repeats its query when something changed.
type QueryChanger[F any] interface {
	// QueryChanges returns the difference with an earlier result. If the
	// state is unknown or too old, return [ErrCannotCalculateChanges].
	QueryChanges(ctx context.Context, account ID, q Since[F]) (Delta, error)
}

// Query says which part of which list a client wants. [Query.Page] cuts that
// part out of a complete list. A store that lets the database do this has to
// handle Position, Anchor, Offset and Limit itself.
type Query[F any] struct {
	Filter *Filter[F] // nil matches everything
	Sort   []Sort

	Position int // of the first ID. A negative one counts from the end
	Anchor   ID  // if set, start at this ID instead of Position
	Offset   int // added to the place of Anchor
	Limit    int // may be 0
	Total    bool
}

// Filter is one condition, or several that are combined.
type Filter[F any] struct {
	Operator   string // "AND", "OR", "NOT", or empty for a single condition
	Conditions []Filter[F]
	Condition  F
}

// Match reports whether an object passes the filter, given a function that
// checks a single condition. "NOT" means that none of its conditions match.
func (f *Filter[F]) Match(one func(F) bool) bool {
	if f == nil {
		return true
	}
	if f.Operator == "" {
		return one(f.Condition)
	}
	for i := range f.Conditions {
		if m := f.Conditions[i].Match(one); m != (f.Operator == "AND") {
			return f.Operator == "OR"
		}
	}
	return f.Operator != "OR"
}

// Sort is one property to sort on. The next one decides between equals.
type Sort struct {
	Property   string
	Descending bool
	Collation  string // one of Server.Collations, or empty
	Keyword    string // for a sort on a keyword of an email, such as "hasKeyword"
}

// Result is a part of a sorted list.
type Result struct {
	IDs      []ID
	Position int // of the first ID in the complete list
	Total    int // only needed if Query.Total is set

	// State must change if the list changes. The state that Get returns is
	// good enough.
	State State

	// Changes says that QueryChanges works for this filter and sort.
	Changes bool
}

// Since asks what changed in a list after a state.
type Since[F any] struct {
	Filter *Filter[F]
	Sort   []Sort
	State  State
	UpTo   ID  // the last ID the client knows, or empty
	Max    int // IDs in Removed and Added together
	Total  bool
}

// Delta is the difference between two versions of a list. A client first takes
// out Removed, and then puts in Added from the lowest index up. An object that
// may have moved is in both.
type Delta struct {
	Removed []ID
	Added   []Added
	New     State
	Total   int // only needed if Since.Total is set
}

// Added is an ID and its place in the new list.
type Added struct {
	ID    ID  `json:"id"`
	Index int `json:"index"`
}

// Errors for a [Querier] to return.
var (
	ErrUnsupportedFilter = &Error{Type: "unsupportedFilter"}
	ErrUnsupportedSort   = &Error{Type: "unsupportedSort"}
	ErrAnchorNotFound    = &Error{Type: "anchorNotFound"}
	ErrTooManyChanges    = &Error{Type: "tooManyChanges"}
)

// Page returns the part of a complete, sorted list that the client asked for.
func (q Query[F]) Page(all []ID, state State) (Result, error) {
	from := q.Position
	if q.Anchor != "" {
		i := slices.Index(all, q.Anchor)
		if i < 0 {
			return Result{}, ErrAnchorNotFound
		}
		from = i + q.Offset
	} else if from < 0 {
		from += len(all)
	}
	from = max(from, 0)
	r := Result{Position: from, Total: len(all), State: state}
	if from < len(all) {
		r.IDs = all[from : from+min(q.Limit, len(all)-from)]
	}
	return r, nil
}

// Delta compares a list with an earlier version, given the complete new list
// and what [Reader.Changes] returned since q.State. Use it only if the place of
// an object depends on nothing but the object itself.
func (q Since[F]) Delta(all []ID, ch Changes) (Delta, error) {
	if ch.More {
		return Delta{}, ErrTooManyChanges
	}
	place := make(map[ID]int, len(all))
	for i, id := range all {
		place[id] = i
	}
	d := Delta{Removed: slices.Concat(ch.Updated, ch.Destroyed), New: ch.New, Total: len(all)}
	for _, id := range slices.Concat(ch.Created, ch.Updated) {
		if i, ok := place[id]; ok {
			d.Added = append(d.Added, Added{id, i})
		}
	}
	return d, nil
}

// RegisterQuery lets clients search a type that [Register] added before. The
// store implements [Querier], and may implement [QueryChanger].
func RegisterQuery[F any](s *Server, name string, store Querier[F]) {
	if s.started {
		panic("jmap: RegisterQuery was called after the first request")
	}
	get, ok := s.methods[name+"/get"]
	if !ok {
		panic("jmap: call Register for " + name + " before RegisterQuery")
	}
	if _, ok := s.methods[name+"/query"]; ok {
		panic("jmap: the query of " + name + " is registered twice")
	}
	q := queries[F]{get.capability, store}
	s.methods[name+"/query"] = method{get.capability, q.query}
	s.methods[name+"/queryChanges"] = method{get.capability, q.changes}
}

type queries[F any] struct {
	capability string
	store      Querier[F]
}

type comparator struct {
	Property    *string `json:"property"`
	IsAscending *bool   `json:"isAscending"`
	Collation   *string `json:"collation"`
	Keyword     *string `json:"keyword"`
}

const maxInt = 1<<53 - 1

func (o queries[F]) query(ctx context.Context, c *Call) (any, error) {
	var in struct {
		AccountID *ID              `json:"accountId"`
		Filter    jsontext.Value   `json:"filter"`
		Sort      []jsontext.Value `json:"sort"`
		Position  int64            `json:"position"`
		Anchor    *ID              `json:"anchor"`
		Offset    int64            `json:"anchorOffset"`
		Limit     *int64           `json:"limit"`
		Total     bool             `json:"calculateTotal"`
	}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	a, err := c.account(in.AccountID, o.capability)
	if err != nil {
		return nil, err
	}
	for _, n := range []int64{in.Position, in.Offset} {
		if n > maxInt || n < -maxInt {
			return nil, badArguments("a number is out of range")
		}
	}
	q := Query[F]{Position: int(in.Position), Limit: c.server.limits.ObjectsInGet, Total: in.Total}
	if q.Filter, q.Sort, err = parseQuery[F](c, in.Filter, in.Sort); err != nil {
		return nil, err
	}
	if in.Anchor != nil {
		if !in.Anchor.Valid() {
			return nil, ErrAnchorNotFound
		}
		q.Position, q.Anchor, q.Offset = 0, *in.Anchor, int(in.Offset)
	}
	clamped := true
	if in.Limit != nil {
		if *in.Limit < 0 {
			return nil, badArguments("limit is negative")
		}
		if *in.Limit <= int64(q.Limit) {
			q.Limit, clamped = int(*in.Limit), false
		}
	}
	r, err := o.store.Query(ctx, a.ID, q)
	if err != nil {
		return nil, err
	}
	if len(r.IDs) > q.Limit || r.Position < 0 || r.State == "" {
		return nil, fmt.Errorf("the store returned %d IDs with limit %d, position %d and state %q", len(r.IDs), q.Limit, r.Position, r.State)
	}
	_, can := o.store.(QueryChanger[F])
	out := struct {
		AccountID ID    `json:"accountId"`
		State     State `json:"queryState"`
		Changes   bool  `json:"canCalculateChanges"`
		Position  int   `json:"position"`
		IDs       []ID  `json:"ids"`
		Total     *int  `json:"total,omitzero"`
		Limit     *int  `json:"limit,omitzero"`
	}{AccountID: a.ID, State: r.State, Changes: can && r.Changes, Position: r.Position, IDs: r.IDs}
	if in.Total {
		out.Total = &r.Total
	}
	if clamped {
		out.Limit = &q.Limit
	}
	return out, nil
}

func (o queries[F]) changes(ctx context.Context, c *Call) (any, error) {
	var in struct {
		AccountID *ID              `json:"accountId"`
		Filter    jsontext.Value   `json:"filter"`
		Sort      []jsontext.Value `json:"sort"`
		Since     *State           `json:"sinceQueryState"`
		Max       *int64           `json:"maxChanges"`
		UpTo      *ID              `json:"upToId"`
		Total     bool             `json:"calculateTotal"`
	}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	a, err := c.account(in.AccountID, o.capability)
	if err != nil {
		return nil, err
	}
	if in.Since == nil {
		return nil, badArguments("sinceQueryState is required")
	}
	q := Since[F]{State: *in.Since, Max: c.server.limits.ObjectsInGet, Total: in.Total}
	if in.Max != nil {
		if *in.Max < 0 {
			return nil, badArguments("maxChanges is negative")
		}
		q.Max = int(min(*in.Max, int64(q.Max)))
	}
	if in.UpTo != nil {
		q.UpTo = *in.UpTo
	}
	if q.Filter, q.Sort, err = parseQuery[F](c, in.Filter, in.Sort); err != nil {
		return nil, err
	}
	changer, ok := o.store.(QueryChanger[F])
	if !ok {
		return nil, ErrCannotCalculateChanges
	}
	d, err := changer.QueryChanges(ctx, a.ID, q)
	if err != nil {
		return nil, err
	}
	if len(d.Removed)+len(d.Added) > q.Max {
		return nil, ErrTooManyChanges
	}
	if d.New == "" {
		return nil, errors.New("the store returned no query state")
	}
	slices.SortFunc(d.Added, func(a, b Added) int { return cmp.Compare(a.Index, b.Index) })
	out := struct {
		AccountID ID      `json:"accountId"`
		Old       State   `json:"oldQueryState"`
		New       State   `json:"newQueryState"`
		Total     *int    `json:"total,omitzero"`
		Removed   []ID    `json:"removed"`
		Added     []Added `json:"added"`
	}{AccountID: a.ID, Old: q.State, New: d.New, Removed: d.Removed, Added: d.Added}
	if in.Total {
		out.Total = &d.Total
	}
	return out, nil
}

func parseQuery[F any](c *Call, filter jsontext.Value, sort []jsontext.Value) (*Filter[F], []Sort, error) {
	f, err := ParseFilter[F](filter)
	if err != nil {
		return nil, nil, err
	}
	if len(sort) > maxSorts {
		return nil, nil, ErrUnsupportedSort
	}
	var sorts []Sort
	for _, raw := range sort {
		var in comparator
		if err := json.Unmarshal(raw, &in, json.RejectUnknownMembers(true)); err != nil {
			if errors.Is(err, json.ErrUnknownName) {
				return nil, nil, ErrUnsupportedSort
			}
			return nil, nil, badArguments("wrong value in sort")
		}
		if in.Property == nil {
			return nil, nil, badArguments("a sort needs a property")
		}
		s := Sort{Property: *in.Property, Descending: in.IsAscending != nil && !*in.IsAscending}
		if in.Keyword != nil {
			if !strings.HasSuffix(s.Property, "Keyword") {
				return nil, nil, ErrUnsupportedSort
			}
			s.Keyword = *in.Keyword
		}
		if in.Collation != nil {
			if !slices.Contains(c.server.Collations, *in.Collation) {
				return nil, nil, ErrUnsupportedSort
			}
			s.Collation = *in.Collation
		}
		sorts = append(sorts, s)
	}
	return f, sorts, nil
}

// ParseFilter reads the "filter" argument of a method that you write yourself.
// It returns nil if there is no filter.
func ParseFilter[F any](raw jsontext.Value) (*Filter[F], error) {
	if isNull(raw) {
		return nil, nil
	}
	f := new(Filter[F])
	budget := maxConditions
	if err := parseFilter(raw, f, 1, &budget); err != nil {
		return nil, err
	}
	return f, nil
}

// A filter usually becomes a database query, so its size is limited.
const (
	maxDepth      = 10
	maxConditions = 250
	maxSorts      = 10
)

func parseFilter[F any](raw jsontext.Value, f *Filter[F], depth int, budget *int) error {
	if *budget--; *budget < 0 || depth > maxDepth {
		return &Error{Type: "unsupportedFilter", Description: "the filter is too large"}
	}
	var members object
	if json.Unmarshal(raw, &members) != nil || members == nil {
		return badArguments("a filter must be an object")
	}
	if _, ok := members["operator"]; !ok {
		err := json.Unmarshal(raw, &f.Condition, json.RejectUnknownMembers(true))
		if errors.Is(err, json.ErrUnknownName) {
			return ErrUnsupportedFilter
		}
		if err != nil {
			return badArguments("wrong value in filter")
		}
		return nil
	}
	var in struct {
		Operator   string           `json:"operator"`
		Conditions []jsontext.Value `json:"conditions"`
	}
	err := json.Unmarshal(raw, &in, json.RejectUnknownMembers(true))
	if err != nil || in.Conditions == nil || in.Operator != "AND" && in.Operator != "OR" && in.Operator != "NOT" {
		return badArguments("a filter operator needs AND, OR or NOT, and conditions")
	}
	if len(in.Conditions) > *budget {
		return &Error{Type: "unsupportedFilter", Description: "the filter is too large"}
	}
	f.Operator, f.Conditions = in.Operator, make([]Filter[F], len(in.Conditions))
	for i, c := range in.Conditions {
		if err := parseFilter(c, &f.Conditions[i], depth+1, budget); err != nil {
			return err
		}
	}
	return nil
}
