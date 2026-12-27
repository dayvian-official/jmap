// Package jmap adds JMAP (RFC 8620) to a Go server that already has its own
// storage.
//
// Describe an object as a struct, implement [Reader] for it, and pass both to
// [Register]. Implement [Writer] or [Separate] as well if clients may change
// objects. The [Server] is an [net/http.Handler] and takes care of the protocol.
//
// Package jmaptest checks a storage implementation against the rules below.
package jmap

import (
	"context"
	"errors"
	"slices"
)

// CoreCapability is the capability of RFC 8620 itself. Every server has it.
const CoreCapability = "urn:ietf:params:jmap:core"

// ID identifies an object or an account. It has 1 to 255 characters from
// A-Z, a-z, 0-9, "-" and "_". Preferably start it with a letter.
//
// Use this type for every property that refers to another object. The library
// then replaces references to objects created in the same request.
type ID string

// Valid reports whether the ID follows RFC 8620, section 1.2.
func (id ID) Valid() bool {
	if len(id) < 1 || len(id) > 255 {
		return false
	}
	for _, c := range []byte(id) {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// State names one version of all objects of a type in an account. It must
// change whenever one of them changes.
type State string

// User is the signed-in person.
type User struct {
	// Name is the username. It must be unique, because the limit on
	// simultaneous requests counts per name.
	Name     string
	Accounts []Account
	// Credential names what the person signed in with, such as the ID of an
	// app password or a session. A push address belongs to one credential.
	Credential string

	// Principals says which principal the user is, by the ID of the account
	// that has the principals. Only package principals uses it.
	Principals map[ID]ID
}

// Account is a collection of objects that the user may open.
type Account struct {
	ID       ID
	Name     string
	Personal bool // belongs to the user, and is not shared with them
	ReadOnly bool
	// Capabilities limits what the account can be used for. Nil means
	// everything that is registered.
	Capabilities []string

	// Unlisted leaves the account out of the session and of notifications,
	// but methods can still use it. RFC 9670 asks for this when an account of
	// someone else has nothing that the user subscribes to.
	Unlisted bool

	// Owner is the principal that the account belongs to, if there is one.
	// Only package principals uses it.
	Owner Principal
}

// Principal names someone or something that data can be shared with.
type Principal struct {
	Account ID // that has the principals
	ID      ID
}

func (a Account) supports(capability string) bool {
	return a.Capabilities == nil || slices.Contains(a.Capabilities, capability)
}

// Changes lists what happened after a state. An ID is in one list only. An
// object that was created and then updated is in Created, and one that was
// created and then destroyed is in none.
type Changes struct {
	Created, Updated, Destroyed []ID
	// New is the state after these changes.
	New State
	// More is set if there are changes after New.
	More bool
	// Only lists the properties that changed, if the store knows that it is
	// no more than these. Clients see it for types that have
	// "updatedProperties", such as Mailbox.
	Only []string
}

// Reader loads objects of type T. It is all that a read-only type needs.
type Reader[T any] interface {
	// Get returns the objects with these IDs, or all objects if ids is nil,
	// together with the current state. It leaves out objects that do not
	// exist. Only the listed properties are needed, or all if properties is
	// nil. The ID is always needed.
	Get(ctx context.Context, account ID, ids []ID, properties []string) ([]T, State, error)

	// Changes returns what changed after a state, with at most max IDs in
	// total. If there is more, stop at a state in between and set More. If
	// that is impossible, or the state is unknown or too old, return
	// [ErrCannotCalculateChanges].
	Changes(ctx context.Context, account ID, since State, max int) (Changes, error)
}

// Writer changes objects of type T.
type Writer[T any] interface {
	// Write calls fn in one transaction, in which nobody else can change the
	// objects of this type in the account. It commits if fn returns nil.
	// Otherwise it undoes everything and returns the error of fn. It may
	// call fn again if the transaction has to be repeated.
	Write(ctx context.Context, account ID, fn func(Tx[T]) error) error
}

// Tx changes objects inside a transaction.
//
// An [*Error] from Create, Update or Destroy refuses that one object. Such a
// call must undo its own work and nothing else, because the other objects are
// kept. In PostgreSQL that takes a savepoint. Any other error stops the
// transaction.
type Tx[T any] interface {
	// State returns the state including the changes made so far.
	State() (State, error)

	// Create stores v. It sets the ID and all other properties that the
	// server decides in v itself, which the client then receives.
	Create(v *T) error

	// Update loads the object, passes it to change, and stores the result
	// unless change returns an error. The server may alter the object after
	// change. It must do so in the same variable, so the client receives it.
	Update(id ID, change func(*T) error) error

	// Destroy deletes the object.
	Destroy(id ID) error
}

// Separate is an alternative to [Writer] for objects that need a transaction
// each, such as a message to send. The library holds nothing open around the
// calls, and compares the state that a client expects only once, before the
// first of them. Each method follows the rules of [Tx]. An error that is not an
// [*Error] fails that one object.
type Separate[T any] interface {
	State(ctx context.Context, account ID) (State, error)
	Create(ctx context.Context, account ID, v *T) error
	Update(ctx context.Context, account ID, id ID, change func(*T) error) error
	Destroy(ctx context.Context, account ID, id ID) error
}

// Error is an error that the client may see. Every other error is reported to
// the client as "serverFail" without details.
type Error struct {
	Type        string   `json:"type"`                 // from the standard, such as "notFound"
	Description string   `json:"description,omitzero"` // for a developer to read
	Properties  []string `json:"properties,omitzero"`  // that caused an "invalidProperties"

	// Extra has the members that some types of error need, such as
	// "existingId" for "alreadyExists".
	Extra map[string]any `json:",embed"`
}

func (e *Error) Error() string {
	if e.Description == "" {
		return e.Type
	}
	return e.Type + ": " + e.Description
}

// Is makes [errors.Is] compare the type only.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Type == e.Type
}

// Errors for storage to return.
var (
	ErrNotFound               = &Error{Type: "notFound"}
	ErrForbidden              = &Error{Type: "forbidden"}
	ErrOverQuota              = &Error{Type: "overQuota"}
	ErrTooLarge               = &Error{Type: "tooLarge"}
	ErrCannotCalculateChanges = &Error{Type: "cannotCalculateChanges"}
	ErrUnavailable            = &Error{Type: "serverUnavailable"}
	ErrAlreadyExists          = &Error{Type: "alreadyExists"}
	// ErrRequestTooLarge refuses a Get of all objects because there are too many.
	ErrRequestTooLarge = &Error{Type: "requestTooLarge"}
)

// ErrUnauthenticated tells the server that nobody is signed in.
var ErrUnauthenticated = errors.New("jmap: not signed in")

// Invalid refuses an object because of these properties.
func Invalid(description string, properties ...string) *Error {
	return &Error{Type: "invalidProperties", Description: description, Properties: properties}
}

func badArguments(description string) *Error {
	return &Error{Type: "invalidArguments", Description: description}
}

type userKey struct{}

// UserFrom returns the signed-in person inside a call to storage. Use it to
// check permissions that can change during a request.
func UserFrom(ctx context.Context) User {
	u, _ := ctx.Value(userKey{}).(User)
	return u
}

// WithUser returns a context for calling storage without a [Server], for
// example in tests.
func WithUser(ctx context.Context, u User) context.Context {
	return context.WithValue(ctx, userKey{}, u)
}
