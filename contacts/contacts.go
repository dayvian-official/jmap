// Package contacts adds JMAP for contacts (RFC 9610) to a server of package
// jmap. The contacts themselves are JSContact cards (RFC 9553).
//
// Your storage keeps address books and cards. The package checks everything that
// clients send, copies cards between accounts, and searches for storage that
// cannot do that itself. See [Config] for what it needs.
package contacts

import (
	"context"

	"github.com/dayvian-official/jmap"
)

// Capability is the capability of RFC 9610.
const Capability = "urn:ietf:params:jmap:contacts"

// Config connects the server to your storage. Storage checks permissions
// itself, with [jmap.UserFrom].
type Config struct {
	// AddressBooks stores address books. See [AddressBook] for the rules. If
	// it also implements [jmap.Writer] or [jmap.Separate], clients can change
	// them. If the transaction implements [jmap.DefaultTx], they can choose the
	// default one.
	AddressBooks jmap.Reader[AddressBook]

	// Cards stores the contacts. See [Card] for the rules. If it also
	// implements [jmap.Writer] or [jmap.Separate], clients can change them.
	//
	// If it implements [jmap.Querier] and perhaps [jmap.QueryChanger], both
	// for [Filter], it does the searching. [Search] can help with that. If
	// not, the package loads all cards for each search, which is fine for
	// some thousands of them.
	Cards jmap.Reader[Card]

	// Limits has a default for every field that is zero.
	Limits Limits
}

// Limits is what clients have to keep to.
type Limits struct {
	AddressBooksPerCard int // 0 means no limit
	CardSize            int // bytes of a card as JSON, default 1,000,000

	// FixedAddressBooks says that clients cannot create address books.
	FixedAddressBooks bool
}

// AddressBook is a list of contacts. Storage must keep to these rules:
//
//   - IsDefault is true for one address book in an account.
//   - Return [ErrHasContents] for destroying one with cards in it, unless
//     [RemoveContents] says that they may go. A card that is in no other address
//     book is then destroyed.
//   - IsSubscribed is stored for each user separately. In an account of someone
//     else it best starts as false.
type AddressBook struct {
	ID           jmap.ID             `json:"id"`
	Name         string              `json:"name"`
	Description  *string             `json:"description"`
	SortOrder    int64               `json:"sortOrder"`
	IsDefault    bool                `json:"isDefault" jmap:"server"`
	IsSubscribed bool                `json:"isSubscribed"`
	ShareWith    jmap.Shares[Rights] `json:"shareWith"`
	MyRights     Rights              `json:"myRights" jmap:"server"`
}

// SetDefaults implements [jmap.Defaulter].
func (b *AddressBook) SetDefaults() { b.IsSubscribed = true }

// Rights is what someone may do with an address book.
type Rights struct {
	MayRead   bool `json:"mayRead"`
	MayWrite  bool `json:"mayWrite"` // change the cards in it
	MayShare  bool `json:"mayShare"`
	MayDelete bool `json:"mayDelete"`
}

// AllRights is what someone may do with their own address books.
var AllRights = Rights{true, true, true, true}

// beyond reports whether r has a right that is neither in a nor in b.
func (r Rights) beyond(a, b Rights) bool {
	return r.MayRead && !a.MayRead && !b.MayRead || r.MayWrite && !a.MayWrite && !b.MayWrite ||
		r.MayShare && !a.MayShare && !b.MayShare || r.MayDelete && !a.MayDelete && !b.MayDelete
}

// ErrHasContents refuses to destroy an address book with cards in it.
var ErrHasContents = &jmap.Error{Type: "addressBookHasContents"}

// ErrDuplicate refuses a card because the account has another one with the same
// UID.
func ErrDuplicate(existing jmap.ID) error {
	return &jmap.Error{Type: "alreadyExists", Extra: map[string]any{"existingId": existing}}
}

type removeContentsKey struct{}

// RemoveContents reports, inside a write to AddressBooks, whether destroying an
// address book may also remove the cards in it.
func RemoveContents(ctx context.Context) bool { return ctx.Value(removeContentsKey{}) != nil }

// Register adds contacts to the server. Set [jmap.Server.Blobs] first if clients
// may use files for photos.
func Register(s *jmap.Server, c Config) {
	if c.AddressBooks == nil || c.Cards == nil {
		panic("contacts: AddressBooks and Cards are required")
	}
	if c.Limits.CardSize <= 0 {
		c.Limits.CardSize = 1_000_000
	}
	m := &server{c, s}

	jmap.Register(s, Capability, "AddressBook", jmap.Checked(c.AddressBooks, m.checkBook))
	if canWrite(c.AddressBooks) {
		s.Wrap("AddressBook/set", jmap.WithSetDefault)
		s.Wrap("AddressBook/set", func(next jmap.Handler) jmap.Handler {
			return func(ctx context.Context, c *jmap.Call) (any, error) {
				remove := false
				if err := c.Take("onDestroyRemoveContents", &remove); err != nil {
					return nil, err
				}
				if remove {
					ctx = context.WithValue(ctx, removeContentsKey{}, true)
				}
				return next(ctx, c)
			}
		})
	}

	jmap.Register(s, Capability, "ContactCard", jmap.Checked(c.Cards, m.checkCard))
	if canWrite(c.Cards) {
		s.Wrap("ContactCard/set", m.withFiles)
		jmap.RegisterCopy(s, "ContactCard", m.prepareCopy)
	}
	querier, ok := c.Cards.(jmap.Querier[Filter])
	if !ok {
		querier = searcher{c.Cards}
	}
	jmap.RegisterQuery(s, "ContactCard", querier)

	s.Describe(Capability, nil, func(a jmap.Account) any {
		var most *int
		if c.Limits.AddressBooksPerCard > 0 {
			most = &c.Limits.AddressBooksPerCard
		}
		return map[string]any{
			"maxAddressBooksPerCard": most,
			"mayCreateAddressBook":   canWrite(c.AddressBooks) && !a.ReadOnly && !c.Limits.FixedAddressBooks,
		}
	})
}

func canWrite[T any](store jmap.Reader[T]) bool {
	_, writer := store.(jmap.Writer[T])
	_, separate := store.(jmap.Separate[T])
	return writer || separate
}

// server holds what the methods need.
type server struct {
	Config
	jmap *jmap.Server
}
