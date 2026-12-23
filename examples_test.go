package jmap_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/dayvian-official/jmap"
)

func ExampleInvalid() {
	err := jmap.Invalid("a title is required", "title")
	fmt.Println(err)
	fmt.Println(errors.Is(err, jmap.ErrNotFound))
	// Output:
	// invalidProperties: a title is required
	// false
}

func ExampleQuery_Page() {
	all := []jmap.ID{"a", "b", "c", "d", "e"} // sorted and filtered
	q := jmap.Query[struct{}]{Anchor: "c", Offset: -1, Limit: 2}
	r, err := q.Page(all, "7")
	fmt.Println(r.IDs, r.Position, r.Total, err)
	// Output: [b c] 1 5 <nil>
}

func ExampleFilter_Match() {
	type condition struct{ Text string }
	f := &jmap.Filter[condition]{Operator: "NOT", Conditions: []jmap.Filter[condition]{
		{Condition: condition{"milk"}},
		{Condition: condition{"bread"}},
	}}
	titles := []string{"Buy milk", "Call home", "Bake bread"}
	fmt.Println(slices.DeleteFunc(titles, func(title string) bool {
		return !f.Match(func(c condition) bool { return strings.Contains(title, c.Text) })
	}))
	// Output: [Call home]
}
