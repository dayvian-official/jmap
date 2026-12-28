// Package work limits what the calls of one request may calculate together, or a
// client could repeat an expensive call in the same request.
package work

import "context"

// Max is how many steps a request may take. That is at most a few seconds.
const Max = 5_000_000

type key struct{}

// With starts a new request. Its calls run one after another.
func With(ctx context.Context) context.Context { return context.WithValue(ctx, key{}, new(Max)) }

// Left returns the steps that are left, to take from. Outside a request that is
// a new number each time.
func Left(ctx context.Context) *int {
	if left, ok := ctx.Value(key{}).(*int); ok {
		return left
	}
	return new(Max)
}
