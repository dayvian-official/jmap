// Package mail adds JMAP for mail (RFC 8621) to a server of package jmap.
//
// Your storage keeps folders, conversations and the facts about each message.
// The package reads and writes the messages themselves: header fields, parts,
// character sets, previews and drafts. See [Config] for what it needs.
package mail

import (
	"context"

	"github.com/dayvian-official/jmap"
)

// The capabilities of RFC 8621.
const (
	Capability           = "urn:ietf:params:jmap:mail"
	SubmissionCapability = "urn:ietf:params:jmap:submission"
	VacationCapability   = "urn:ietf:params:jmap:vacationresponse"
)

// Config connects the server to your storage. Storage checks permissions
// itself, with [jmap.UserFrom].
type Config struct {
	// Mailboxes stores folders. See [Mailbox] for the rules. If it also
	// implements [jmap.Writer], clients can change folders.
	Mailboxes jmap.Reader[Mailbox]

	// Threads returns conversations.
	Threads jmap.Reader[Thread]

	// Emails stores the messages.
	Emails Emails

	// Identities are the addresses that someone may send from. If it also
	// implements [jmap.Writer], clients can change them. Refuse an address
	// that this person may not use with [ErrForbiddenFrom].
	//
	// Without Identities and Submissions clients cannot send mail.
	Identities jmap.Reader[Identity]

	// Submissions sends messages. It is needed if Identities is set.
	Submissions Submissions

	// MaySend decides about a message with an address that the identity does not
	// have. That happens when someone sends for another person, or redirects a
	// message, which keeps its From. If it is nil, all of these are refused.
	MaySend func(ctx context.Context, account jmap.ID, s Sending) (bool, error)

	// Signatures checks the S/MIME signatures of messages, for RFC 9219. It is
	// optional. The emails have at least an ID and a BlobID. A message that is
	// left out has no signature. The search in Emails then also gets the
	// conditions that start with HasSMIME and HasVerifiedSMIME.
	Signatures func(ctx context.Context, account jmap.ID, emails []Email) (map[jmap.ID]Signature, error)

	// Receipts sends read receipts. It is optional, and needs Identities.
	Receipts Receipts

	// Vacation is optional. It must return one [VacationResponse] with the ID
	// "singleton", and implement [jmap.Writer] so clients can change it.
	Vacation jmap.Reader[VacationResponse]

	// Limits has a default for every field that is zero.
	Limits Limits
}

// Limits is what clients and the server have to keep to.
type Limits struct {
	MailboxesPerEmail int   // 0 means no limit
	MailboxDepth      int   // 0 means no limit
	MailboxName       int   // bytes, default 255, at least 100
	KeywordsPerEmail  int   // default 100
	Attachments       int64 // bytes per message before encoding, default 25,000,000
	Message           int64 // bytes per message, default 50,000,000. One call reads at most about twice this
	Recipients        int   // per message that is sent, default 100
	DelayedSend       int   // seconds that Submissions can hold a message, default 0

	// SubmissionExtensions are the SMTP extensions that clients may use when
	// they send, such as "DSN" with no arguments.
	SubmissionExtensions map[string][]string

	// EmailSorts are the properties that Emails can sort on. The default is
	// only "receivedAt", which it must support.
	EmailSorts []string

	// FixedTopLevel says that clients cannot create a folder at the top.
	FixedTopLevel bool
}

// Set is a list in which the order does not matter. See [jmap.Set].
type Set[K ~string] = jmap.Set[K]

// SetOf returns a set with these members.
func SetOf[K ~string](members ...K) Set[K] { return jmap.SetOf(members...) }

// Errors for storage to return.
var (
	ErrMailboxHasChild  = &jmap.Error{Type: "mailboxHasChild"}
	ErrMailboxHasEmail  = &jmap.Error{Type: "mailboxHasEmail"}
	ErrTooManyKeywords  = &jmap.Error{Type: "tooManyKeywords"}
	ErrTooManyMailboxes = &jmap.Error{Type: "tooManyMailboxes"}
	ErrForbiddenFrom    = &jmap.Error{Type: "forbiddenFrom"}
	ErrForbiddenToSend  = &jmap.Error{Type: "forbiddenToSend"}
	ErrCannotUnsend     = &jmap.Error{Type: "cannotUnsend"}
)

// ErrDuplicate refuses a message that the account already has.
func ErrDuplicate(existing jmap.ID) error {
	return &jmap.Error{Type: "alreadyExists", Description: "This message is there already.", Extra: map[string]any{"existingId": existing}}
}

// Thread is a conversation.
type Thread struct {
	ID jmap.ID `json:"id"`
	// EmailIDs are the messages in it, oldest first by [Email.ReceivedAt].
	EmailIDs []jmap.ID `json:"emailIds" jmap:"server"`
}

// VacationResponse is the automatic answer of someone who is away. RFC 3834 has
// the rules for sending it.
type VacationResponse struct {
	ID        jmap.ID       `json:"id"` // always "singleton"
	IsEnabled bool          `json:"isEnabled"`
	FromDate  *jmap.UTCDate `json:"fromDate"`
	ToDate    *jmap.UTCDate `json:"toDate"`
	Subject   *string       `json:"subject"`
	TextBody  *string       `json:"textBody"`
	HTMLBody  *string       `json:"htmlBody"`
}

// Register adds mail to the server. Set [jmap.Server.Blobs] first, because it
// must return the messages, and leave it alone afterwards.
func Register(s *jmap.Server, c Config) {
	switch {
	case s.Blobs == nil:
		panic("mail: set Server.Blobs before Register")
	case c.Mailboxes == nil || c.Threads == nil || c.Emails == nil:
		panic("mail: Mailboxes, Threads and Emails are required")
	case (c.Identities == nil) != (c.Submissions == nil):
		panic("mail: Identities and Submissions belong together")
	case c.Receipts != nil && c.Identities == nil:
		panic("mail: Receipts needs Identities")
	}
	l := &c.Limits
	def := func(v *int, d int) {
		if *v <= 0 {
			*v = d
		}
	}
	def(&l.MailboxName, 255)
	def(&l.KeywordsPerEmail, 100)
	def(&l.Recipients, 100)
	if l.Attachments <= 0 {
		l.Attachments = 25_000_000
	}
	if l.Message <= 0 {
		l.Message = 50_000_000
	}
	if l.EmailSorts == nil {
		l.EmailSorts = []string{"receivedAt"}
	}
	s.Blobs = blobs{s.Blobs, l.Message}
	m := &server{Config: c, blobs: s.Blobs}
	s.Wrap("Blob/copy", s.Blobs.(blobs).reading)

	m.registerMailboxes(s)
	jmap.Register(s, Capability, "Thread", c.Threads)
	s.Remove("Thread/set")
	m.registerEmails(s)
	limit := func(n int) any {
		if n <= 0 {
			return nil
		}
		return n
	}
	s.Describe(Capability, nil, func(a jmap.Account) any {
		return map[string]any{
			"maxMailboxesPerEmail":       limit(l.MailboxesPerEmail),
			"maxMailboxDepth":            limit(l.MailboxDepth),
			"maxSizeMailboxName":         l.MailboxName,
			"maxSizeAttachmentsPerEmail": l.Attachments,
			"emailQuerySortOptions":      l.EmailSorts,
			"mayCreateTopLevelMailbox":   !a.ReadOnly && !l.FixedTopLevel,
		}
	})
	if c.Submissions != nil {
		m.registerSubmissions(s)
	}
	if c.Receipts != nil {
		m.registerReceipts(s)
	}
	if c.Signatures != nil {
		s.Describe(SignatureCapability, nil, nil)
	}
	if c.Vacation != nil {
		jmap.Register(s, VacationCapability, "VacationResponse", vacation(c.Vacation))
		s.Remove("VacationResponse/changes")
	}
}

// server holds what the methods need.
type server struct {
	Config
	blobs jmap.Blobs
}

// vacation refuses to create or destroy the only object there is.
func vacation(store jmap.Reader[VacationResponse]) jmap.Reader[VacationResponse] {
	if w, ok := store.(jmap.Writer[VacationResponse]); ok {
		return singleton{store, w}
	}
	return store
}

type singleton struct {
	jmap.Reader[VacationResponse]
	w jmap.Writer[VacationResponse]
}

func (s singleton) Write(ctx context.Context, account jmap.ID, fn func(jmap.Tx[VacationResponse]) error) error {
	return s.w.Write(ctx, account, func(tx jmap.Tx[VacationResponse]) error { return fn(singletonTx{tx}) })
}

type singletonTx struct{ jmap.Tx[VacationResponse] }

var errSingleton = &jmap.Error{Type: "singleton"}

func (singletonTx) Create(*VacationResponse) error { return errSingleton }

func (singletonTx) Destroy(id jmap.ID) error {
	if id != "singleton" {
		return jmap.ErrNotFound
	}
	return errSingleton
}
