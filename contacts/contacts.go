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
	"github.com/dayvian-official/jmap/internal/storage"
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

// ErrHasContents refuses to destroy an address book with cards in it.
var ErrHasContents = &jmap.Error{Type: "addressBookHasContents"}

// ErrDuplicate refuses a card because the account has another one with the same
// UID.
func ErrDuplicate(existing jmap.ID) error {
	return &jmap.Error{Type: "alreadyExists", Description: "A contact with this uid exists already.", Extra: map[string]any{"existingId": existing}}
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
	if storage.CanWrite(c.AddressBooks) {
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
	if storage.CanWrite(c.Cards) {
		s.Wrap("ContactCard/set", storage.WithFiles(s))
		jmap.RegisterCopy(s, "ContactCard", m.prepareCopy)
	}
	jmap.RegisterQuery(s, "ContactCard", storage.Querier(c.Cards, func(f *jmap.Filter[Filter], sort []jmap.Sort) (storage.Search[Card], error) {
		return NewSearch(f, sort)
	}))

	s.Describe(Capability, nil, func(a jmap.Account) any {
		var most *int
		if c.Limits.AddressBooksPerCard > 0 {
			most = &c.Limits.AddressBooksPerCard
		}
		return map[string]any{
			"maxAddressBooksPerCard": most,
			"mayCreateAddressBook":   storage.CanWrite(c.AddressBooks) && !a.ReadOnly && !c.Limits.FixedAddressBooks,
		}
	})
}

// server holds what the methods need.
type server struct {
	Config
	jmap *jmap.Server
}
