package mail

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/dayvian-official/jmap"
)

// Email is what storage knows about a message.
type Email struct {
	ID         jmap.ID      `json:"id"`
	BlobID     jmap.ID      `json:"blobId"` // the message itself, in [jmap.Server.Blobs]
	ThreadID   jmap.ID      `json:"threadId"`
	MailboxIDs Set[jmap.ID] `json:"mailboxIds"` // at least one
	Keywords   Set[string]  `json:"keywords"`   // such as "$seen", always in lower case
	Size       int64        `json:"size"`
	ReceivedAt jmap.UTCDate `json:"receivedAt"`

	// Summary is what a list shows. Without it the package reads the whole
	// message, which is slow for a list.
	Summary *Summary `json:"-"`

	// Raw is the message for storage to keep. It is only set in Create.
	Raw []byte `json:"-"`
}

// Emails stores messages.
//
// Create receives a complete Email, except for the ID, BlobID and ThreadID. It
// may also change the other fields. Return [ErrDuplicate] if the account may
// have a message only once. Update can only change MailboxIDs and Keywords.
//
// Check the folders: an unknown one is [jmap.Invalid] with "mailboxIds", and
// one without permission is [jmap.ErrForbidden]. The number of messages in a
// [Mailbox] and the list in a [Thread] change together with an Email, and so do
// their states.
type Emails interface {
	// Get leaves out Summary if properties contains none of its names.
	jmap.Reader[Email]
	jmap.Writer[Email]

	// Query searches messages. It may also implement [EmailQueryChanger].
	Query(ctx context.Context, account jmap.ID, q EmailQuery) (jmap.Result, error)

	// Deliveries returns a state that only changes when a message is added.
	// Phones wait for it instead of for every change.
	Deliveries(ctx context.Context, account jmap.ID) (jmap.State, error)
}

// EmailQuery is a search for messages.
type EmailQuery struct {
	jmap.Query[EmailFilter]
	// CollapseThreads keeps only the first message of each conversation,
	// after filtering and sorting.
	CollapseThreads bool
}

// EmailQueryChanger is an optional addition to [Emails]. See
// [jmap.QueryChanger].
type EmailQueryChanger interface {
	// QueryChanges returns the difference with an earlier result.
	QueryChanges(ctx context.Context, account jmap.ID, q EmailSince) (jmap.Delta, error)
}

// EmailSince asks what changed in the result of an [EmailQuery].
type EmailSince struct {
	jmap.Since[EmailFilter]
	CollapseThreads bool
}

// EmailFilter has the conditions of RFC 8621, section 4.4.1. All that are set
// must match, and one that is empty or nil is not set. [Words] splits the texts
// to look for.
type EmailFilter struct {
	InMailbox               jmap.ID       `json:"inMailbox"`
	InMailboxOtherThan      []jmap.ID     `json:"inMailboxOtherThan"`
	Before                  *jmap.UTCDate `json:"before"`  // not the moment itself
	After                   *jmap.UTCDate `json:"after"`   // or the moment itself
	MinSize                 *int64        `json:"minSize"` // or exactly this size
	MaxSize                 *int64        `json:"maxSize"` // not exactly this size
	AllInThreadHaveKeyword  string        `json:"allInThreadHaveKeyword"`
	SomeInThreadHaveKeyword string        `json:"someInThreadHaveKeyword"`
	NoneInThreadHaveKeyword string        `json:"noneInThreadHaveKeyword"`
	HasKeyword              string        `json:"hasKeyword"`
	NotKeyword              string        `json:"notKeyword"`
	HasAttachment           *bool         `json:"hasAttachment"`
	Text                    string        `json:"text"` // in From, To, Cc, Bcc, Subject or the text
	From                    string        `json:"from"`
	To                      string        `json:"to"`
	Cc                      string        `json:"cc"`
	Bcc                     string        `json:"bcc"`
	Subject                 string        `json:"subject"`
	Body                    string        `json:"body"`
	Header                  []string      `json:"header"` // a name, and optionally a text

	// These are only set if there is a [Config.Signatures].
	HasSMIME                   *bool `json:"hasSmime"`         // there is a status
	HasVerifiedSMIME           *bool `json:"hasVerifiedSmime"` // the status is SignatureVerified
	HasVerifiedSMIMEAtDelivery *bool `json:"hasVerifiedSmimeAtDelivery"`
}

// SignatureCapability is the capability of RFC 9219.
const SignatureCapability = "urn:ietf:params:jmap:smimeverify"

// Signature is what is known about the S/MIME signature of a message. If the
// status or the errors change, the Email counts as updated.
type Signature struct {
	Status     string        `json:"smimeStatus"`           // one of the constants
	AtDelivery string        `json:"smimeStatusAtDelivery"` // the same, for the moment it arrived
	Errors     []string      `json:"smimeErrors"`           // for people, if the check failed
	VerifiedAt *jmap.UTCDate `json:"smimeVerifiedAt"`       // the latest check
}

// Values of [Signature.Status].
const (
	SignatureUnknown  = "unknown" // S/MIME without a signature, or another kind
	SignatureSigned   = "signed"  // not checked yet
	SignatureVerified = "signed/verified"
	SignatureFailed   = "signed/failed"
)

var signatureProperties = []string{"smimeStatus", "smimeStatusAtDelivery", "smimeErrors", "smimeVerifiedAt"}

// record is the part of an Email that clients can set, for the generic methods.
type record struct {
	ID         jmap.ID      `json:"id"`
	BlobID     jmap.ID      `json:"blobId" jmap:"server"`
	ThreadID   jmap.ID      `json:"threadId" jmap:"server"`
	MailboxIDs Set[jmap.ID] `json:"mailboxIds"`
	Keywords   Set[string]  `json:"keywords"`
	Size       int64        `json:"size" jmap:"server"`
	ReceivedAt jmap.UTCDate `json:"receivedAt" jmap:"immutable"`
	Draft      string       `json:"draft,omitzero" jmap:"immutable"` // key in drafts
}

func (e *Email) record() record {
	return record{ID: e.ID, BlobID: e.BlobID, ThreadID: e.ThreadID, MailboxIDs: orEmpty(e.MailboxIDs), Keywords: orEmpty(e.Keywords), Size: e.Size, ReceivedAt: e.ReceivedAt}
}

func orEmpty[K ~string](s Set[K]) Set[K] {
	if s == nil {
		return Set[K]{}
	}
	return s
}

// drafts are messages that were built before the transaction started.
type drafts map[string]draft

type draft struct {
	raw     []byte
	summary *Summary
}

type draftsKey struct{}

// emails connects the storage to the generic methods.
type emails struct{ m *server }

func (s emails) Get(ctx context.Context, account jmap.ID, ids []jmap.ID, properties []string) ([]record, jmap.State, error) {
	found, state, err := s.m.Emails.Get(ctx, account, ids, properties)
	out := make([]record, len(found))
	for i := range found {
		out[i] = found[i].record()
	}
	return out, state, err
}

func (s emails) Changes(ctx context.Context, account jmap.ID, since jmap.State, max int) (jmap.Changes, error) {
	return s.m.Emails.Changes(ctx, account, since, max)
}

func (s emails) Write(ctx context.Context, account jmap.ID, fn func(jmap.Tx[record]) error) error {
	d, _ := ctx.Value(draftsKey{}).(drafts)
	return s.m.Emails.Write(ctx, account, func(tx jmap.Tx[Email]) error { return fn(emailTx{tx, s.m, d}) })
}

type emailTx struct {
	tx     jmap.Tx[Email]
	m      *server
	drafts drafts
}

func (t emailTx) State() (jmap.State, error) { return t.tx.State() }
func (t emailTx) Destroy(id jmap.ID) error   { return t.tx.Destroy(id) }

// check looks at what a client may set, and writes keywords in lower case.
func (t emailTx) check(r *record) error {
	if len(r.MailboxIDs) == 0 {
		return jmap.Invalid("an email must be in a mailbox", "mailboxIds")
	}
	if n := t.m.Limits.MailboxesPerEmail; n > 0 && len(r.MailboxIDs) > n {
		return ErrTooManyMailboxes
	}
	keywords := Set[string]{}
	for k := range r.Keywords {
		if !validKeyword(k) {
			return jmap.Invalid("a keyword has characters that are not allowed", "keywords")
		}
		keywords[strings.ToLower(k)] = true
	}
	if len(keywords) > t.m.Limits.KeywordsPerEmail {
		return ErrTooManyKeywords
	}
	r.Keywords = keywords
	return nil
}

func validKeyword(k string) bool {
	if len(k) < 1 || len(k) > 255 {
		return false
	}
	for _, c := range []byte(k) {
		if c <= ' ' || c > '~' || strings.IndexByte(`(){]%*"\`, c) >= 0 {
			return false
		}
	}
	return true
}

func (t emailTx) Create(r *record) error {
	if err := t.check(r); err != nil {
		return err
	}
	d, ok := t.drafts[r.Draft]
	if !ok {
		return errors.New("mail: a new email without a message")
	}
	if r.ReceivedAt.IsZero() {
		r.ReceivedAt.Time = time.Now().UTC().Truncate(time.Second)
	}
	e := Email{MailboxIDs: r.MailboxIDs, Keywords: r.Keywords, ReceivedAt: r.ReceivedAt, Size: int64(len(d.raw)), Summary: d.summary, Raw: d.raw}
	if err := t.tx.Create(&e); err != nil {
		return err
	}
	if !e.BlobID.Valid() || !e.ThreadID.Valid() {
		return fmt.Errorf("mail: storage created the email %q with blob %q in thread %q", e.ID, e.BlobID, e.ThreadID)
	}
	key := r.Draft
	*r = e.record()
	r.Draft = key
	return nil
}

func (t emailTx) Update(id jmap.ID, change func(*record) error) error {
	var stored *Email
	var r *record
	err := t.tx.Update(id, func(e *Email) error {
		stored, r = e, new(e.record())
		if err := change(r); err != nil {
			return err
		}
		if err := t.check(r); err != nil {
			return err
		}
		e.MailboxIDs, e.Keywords = r.MailboxIDs, r.Keywords
		return nil
	})
	if err == nil && r != nil {
		*r = stored.record()
	}
	return err
}

func (s emails) query(ctx context.Context, f *jmap.Filter[EmailFilter], sort []jmap.Sort) (bool, error) {
	if err := s.normalise(f); err != nil {
		return false, err
	}
	for i := range sort {
		if !slices.Contains(s.m.Limits.EmailSorts, sort[i].Property) {
			return false, jmap.ErrUnsupportedSort
		}
		sort[i].Keyword = strings.ToLower(sort[i].Keyword)
		if strings.HasSuffix(sort[i].Property, "Keyword") != (sort[i].Keyword != "") {
			return false, &jmap.Error{Type: "invalidArguments", Description: "a sort on a keyword needs the property keyword, and others do not have it"}
		}
	}
	collapse, _ := ctx.Value(collapseKey{}).(bool)
	return collapse, nil
}

func (s emails) normalise(f *jmap.Filter[EmailFilter]) error {
	if f == nil {
		return nil
	}
	for i := range f.Conditions {
		if err := s.normalise(&f.Conditions[i]); err != nil {
			return err
		}
	}
	c := &f.Condition
	for _, k := range []*string{&c.AllInThreadHaveKeyword, &c.SomeInThreadHaveKeyword, &c.NoneInThreadHaveKeyword, &c.HasKeyword, &c.NotKeyword} {
		*k = strings.ToLower(*k)
	}
	if s.m.Signatures == nil && (c.HasSMIME != nil || c.HasVerifiedSMIME != nil || c.HasVerifiedSMIMEAtDelivery != nil) {
		return jmap.ErrUnsupportedFilter
	}
	if c.Header != nil && (len(c.Header) < 1 || len(c.Header) > 2 || !validFieldName(c.Header[0])) {
		return &jmap.Error{Type: "invalidArguments", Description: "header needs a name and optionally a text"}
	}
	return nil
}

func (s emails) Query(ctx context.Context, account jmap.ID, q jmap.Query[EmailFilter]) (jmap.Result, error) {
	collapse, err := s.query(ctx, q.Filter, q.Sort)
	if err != nil {
		return jmap.Result{}, err
	}
	r, err := s.m.Emails.Query(ctx, account, EmailQuery{q, collapse})
	if _, ok := s.m.Emails.(EmailQueryChanger); !ok {
		r.Changes = false
	}
	return r, err
}

func (s emails) QueryChanges(ctx context.Context, account jmap.ID, q jmap.Since[EmailFilter]) (jmap.Delta, error) {
	collapse, err := s.query(ctx, q.Filter, q.Sort)
	if err != nil {
		return jmap.Delta{}, err
	}
	if c, ok := s.m.Emails.(EmailQueryChanger); ok {
		return c.QueryChanges(ctx, account, EmailSince{q, collapse})
	}
	return jmap.Delta{}, jmap.ErrCannotCalculateChanges
}

type collapseKey struct{}

func (m *server) registerEmails(s *jmap.Server) {
	store := emails{m}
	jmap.Register(s, Capability, "Email", store)
	jmap.RegisterQuery(s, "Email", store)
	for _, name := range []string{"Email/query", "Email/queryChanges"} {
		s.Wrap(name, func(next jmap.Handler) jmap.Handler {
			return func(ctx context.Context, c *jmap.Call) (any, error) {
				collapse := false
				if err := c.Take("collapseThreads", &collapse); err != nil {
					return nil, err
				}
				return next(context.WithValue(ctx, collapseKey{}, collapse), c)
			}
		})
	}
	var set jmap.Handler // the generic one
	s.Wrap("Email/get", func(jmap.Handler) jmap.Handler { return m.getEmails })
	s.Wrap("Email/set", func(next jmap.Handler) jmap.Handler {
		set = next
		return func(ctx context.Context, c *jmap.Call) (any, error) { return m.setEmails(ctx, c, set) }
	})
	s.Handle(Capability, "Email/import", func(ctx context.Context, c *jmap.Call) (any, error) { return m.importEmails(ctx, c, set) })
	s.Handle(Capability, "Email/copy", func(ctx context.Context, c *jmap.Call) (any, error) { return m.copyEmails(ctx, c, set) })
	s.Handle(Capability, "Email/parse", m.parseEmails)
	s.Handle(Capability, "SearchSnippet/get", m.snippets)
	for _, name := range []string{"Email/set", "Email/import", "Email/parse"} {
		s.Wrap(name, m.blobs.(blobs).reading)
	}
	s.Watch(Capability, "EmailDelivery", m.Emails.Deliveries)
}

// view says which properties of an email a client wants.
type view struct {
	Properties     []string `json:"properties"`
	BodyProperties []string `json:"bodyProperties"`
	FetchText      bool     `json:"fetchTextBodyValues"`
	FetchHTML      bool     `json:"fetchHTMLBodyValues"`
	FetchAll       bool     `json:"fetchAllBodyValues"`
	MaxValue       int64    `json:"maxBodyValueBytes"`

	signatures bool             // may have signatureProperties
	fields     map[string]field // of Properties
	partFields map[string]field // of BodyProperties
	left       int              // bytes that the answer may still have
}

// maxProperties is far above what a client needs. Every property costs work for
// every message, or even for every part of it.
const maxProperties = 200

// spend counts what goes into the answer, before it takes memory.
func (v *view) spend(n int) bool {
	v.left -= n
	return v.left >= 0
}

var (
	metadata          = []string{"id", "blobId", "threadId", "mailboxIds", "keywords", "size", "receivedAt"}
	summaryProperties = []string{"messageId", "inReplyTo", "references", "sender", "from", "to", "cc", "bcc", "replyTo", "subject", "sentAt", "hasAttachment", "preview"}
	bodyProperties    = []string{"bodyValues", "textBody", "htmlBody", "attachments"}

	partProperties = []string{"partId", "blobId", "size", "name", "type", "charset", "disposition", "cid", "language", "location"}
)

func (v *view) check(defaults []string, left int) error {
	v.left = left
	if len(v.Properties) > maxProperties || len(v.BodyProperties) > maxProperties {
		return &jmap.Error{Type: "invalidArguments", Description: fmt.Sprintf("at most %d properties are allowed", maxProperties)}
	}
	refuse := func(name string) error {
		return &jmap.Error{Type: "invalidArguments", Description: fmt.Sprintf("the property %q does not exist or cannot have this form", name)}
	}
	if v.Properties == nil {
		v.Properties = defaults
	}
	if v.BodyProperties == nil {
		v.BodyProperties = partProperties
	}
	if v.MaxValue < 0 {
		return &jmap.Error{Type: "invalidArguments", Description: "maxBodyValueBytes is negative"}
	}
	v.fields, v.partFields = map[string]field{}, map[string]field{}
	for _, name := range v.Properties {
		if f, ok := parseField(name); ok {
			v.fields[name] = f
		} else if !slices.Contains(metadata, name) && !slices.Contains(summaryProperties, name) && !slices.Contains(bodyProperties, name) && name != "bodyStructure" && name != "headers" && !(v.signatures && slices.Contains(signatureProperties, name)) {
			return refuse(name)
		}
	}
	for _, name := range v.BodyProperties {
		if f, ok := parseField(name); ok {
			v.partFields[name] = f
		} else if !slices.Contains(partProperties, name) && name != "headers" && name != "subParts" {
			return refuse(name)
		}
	}
	return nil
}

// show adds the properties that the client wants.
func (s Signature) show(properties []string, out map[string]any) {
	for _, name := range properties {
		var value any
		switch name {
		case "smimeStatus":
			if s.Status != "" {
				value = s.Status
			}
		case "smimeStatusAtDelivery":
			if s.AtDelivery != "" {
				value = s.AtDelivery
			}
		case "smimeErrors":
			value = orNull(s.Errors)
		case "smimeVerifiedAt":
			value = s.VerifiedAt
		default:
			continue
		}
		out[name] = value
	}
}

// needs tells whether the view shows something from a summary, and something
// that only the message itself has.
func (v *view) needs() (summary, message bool) {
	for _, name := range v.Properties {
		if slices.Contains(summaryProperties, name) {
			summary = true
		} else if !slices.Contains(metadata, name) && !slices.Contains(signatureProperties, name) {
			message = true
		}
	}
	return summary, message
}

// show returns the properties of a message. The message may be nil if the view
// does not need it.
func (v *view) show(blob jmap.ID, m *Message, s *Summary) (map[string]any, error) {
	out := map[string]any{}
	var summary object
	if s != nil {
		b, err := json.Marshal(s, json.FormatNilSliceAsNull(true))
		if err != nil {
			return nil, err
		}
		if !v.spend(len(b)) {
			return nil, jmap.ErrRequestTooLarge
		}
		if err := json.Unmarshal(b, &summary); err != nil {
			return nil, err
		}
	}
	parts := func(list []*Part) []any {
		all := []any{}
		for _, p := range list {
			all = append(all, v.part(blob, p, false))
		}
		return all
	}
	for _, name := range v.Properties {
		if f, ok := v.fields[name]; ok {
			out[name] = f.value(m.Headers, v.spend)
			continue
		}
		switch name {
		case "headers":
			out[name] = v.headers(m.Headers)
		case "bodyStructure":
			out[name] = v.part(blob, m.Body, true)
		case "textBody":
			out[name] = parts(m.TextBody)
		case "htmlBody":
			out[name] = parts(m.HTMLBody)
		case "attachments":
			out[name] = parts(m.Attachments)
		case "bodyValues":
			out[name] = v.values(m)
		default:
			if value, ok := summary[name]; ok {
				out[name] = value
			}
		}
	}
	if v.left < 0 {
		return nil, jmap.ErrRequestTooLarge
	}
	return out, nil
}

func (v *view) headers(list []Header) []Header {
	for _, h := range list {
		v.spend(len(h.Name) + len(h.Value) + overhead)
	}
	return append([]Header{}, list...)
}

func (v *view) values(m *Message) map[string]bodyValue {
	out := map[string]bodyValue{}
	add := func(parts []*Part) {
		for _, p := range parts {
			if _, ok := out[p.ID]; ok || !strings.HasPrefix(p.Type, "text/") {
				continue
			}
			text, ok := p.Text()
			text, short := truncate(text, int(min(v.MaxValue, 1<<31-1)), p.Type == "text/html")
			if !v.spend(len(text) + overhead) {
				return
			}
			if short {
				text = strings.Clone(text) // or else all of it stays in memory
			}
			out[p.ID] = bodyValue{text, !ok, short}
		}
	}
	if v.FetchText || v.FetchAll {
		add(m.TextBody)
	}
	if v.FetchHTML || v.FetchAll {
		add(m.HTMLBody)
	}
	if v.FetchAll {
		add(m.All())
	}
	return out
}

func text(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (v *view) part(blob jmap.ID, p *Part, deep bool) map[string]any {
	out := map[string]any{}
	names := v.BodyProperties
	if deep && p.SubParts != nil && !slices.Contains(names, "subParts") {
		names = append(slices.Clone(names), "subParts") // or else a tree shows nothing
	}
	for _, name := range names {
		if !v.spend(len(name) + overhead) {
			break
		}
		if f, ok := v.partFields[name]; ok {
			out[name] = f.value(p.Headers, v.spend)
			continue
		}
		switch name {
		case "partId":
			out[name] = text(p.ID)
		case "blobId":
			out[name] = nil
			if p.ID != "" && blob != "" {
				out[name] = partBlob(blob, p.ID)
			}
		case "size":
			out[name] = len(p.Content())
		case "headers":
			out[name] = v.headers(p.Headers)
		case "name":
			out[name] = text(p.Name)
		case "type":
			out[name] = p.Type
		case "charset":
			out[name] = text(p.Charset)
		case "disposition":
			out[name] = text(p.Disposition)
		case "cid":
			out[name] = text(p.ContentID)
		case "language":
			out[name] = nil
			if raw, ok := last(p.Headers, "Content-Language"); ok {
				out[name] = strings.FieldsFunc(unfold(raw), func(r rune) bool { return r == ',' || r == ' ' || r == '\t' })
			}
		case "location":
			out[name] = nil
			if raw, ok := last(p.Headers, "Content-Location"); ok {
				out[name] = clean(strings.TrimSpace(unfold(raw)))
			}
		case "subParts":
			out[name] = nil
			if p.SubParts != nil {
				subs := []any{}
				for _, sub := range p.SubParts {
					subs = append(subs, v.part(blob, sub, true))
				}
				out[name] = subs
			}
		}
	}
	return out
}

func (m *server) getEmails(ctx context.Context, c *jmap.Call) (any, error) {
	var in struct {
		AccountID *jmap.ID  `json:"accountId"`
		IDs       []jmap.ID `json:"ids"`
		view      `json:",embed"`
	}
	if err := c.Decode(&in); err != nil {
		return nil, err
	}
	a, err := c.Account(in.AccountID)
	if err != nil {
		return nil, err
	}
	in.signatures = m.Signatures != nil
	if err := in.check(slices.Concat(metadata, summaryProperties, bodyProperties), c.Left()); err != nil {
		return nil, err
	}
	limit := c.Limits().ObjectsInGet
	if len(in.IDs) > limit {
		return nil, jmap.ErrRequestTooLarge
	}
	var ask []jmap.ID
	missing := map[jmap.ID]bool{}
	if in.IDs != nil {
		ask = []jmap.ID{}
		for _, id := range in.IDs {
			id = c.Resolve(id)
			if !missing[id] && id.Valid() {
				ask = append(ask, id)
			}
			missing[id] = true
		}
	}
	summary, message := in.needs()
	properties := []string{"id"}
	for _, name := range in.Properties {
		if slices.Contains(metadata, name) || slices.Contains(summaryProperties, name) {
			properties = append(properties, name)
		}
	}
	signed := slices.ContainsFunc(in.Properties, func(name string) bool { return slices.Contains(signatureProperties, name) })
	if summary || message || signed {
		properties = append(properties, "blobId")
	}
	slices.Sort(properties)
	found, state, err := m.Emails.Get(ctx, a.ID, ask, slices.Compact(properties))
	if err != nil {
		return nil, err
	}
	if len(found) > limit {
		return nil, jmap.ErrRequestTooLarge
	}
	var signatures map[jmap.ID]Signature
	if signed && len(found) > 0 {
		if signatures, err = m.Signatures(ctx, a.ID, found); err != nil {
			return nil, err
		}
	}
	list := []any{}
	for i := range found {
		if err := ctx.Err(); err != nil {
			return nil, err // the client is gone
		}
		e := &found[i]
		if ask != nil && !missing[e.ID] {
			return nil, fmt.Errorf("mail: storage returned the unexpected or repeated email %q", e.ID)
		}
		delete(missing, e.ID)
		var parsed *Message
		if message || summary && e.Summary == nil {
			raw, err := m.load(ctx, a.ID, e.BlobID)
			if errors.Is(err, jmap.ErrNotFound) {
				// Someone may have destroyed the email in the meantime.
				missing[e.ID] = true
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("reading the message of email %q: %w", e.ID, err)
			}
			if parsed, err = Parse(raw); err != nil {
				parsed = broken(raw)
			}
		}
		short := e.Summary
		if summary && short == nil {
			short = parsed.Summary()
		}
		out, err := in.show(e.BlobID, parsed, short)
		if err != nil {
			return nil, err
		}
		out["id"] = e.ID
		for _, name := range in.Properties {
			switch name {
			case "blobId":
				out[name] = e.BlobID
			case "threadId":
				out[name] = e.ThreadID
			case "mailboxIds":
				out[name] = orEmpty(e.MailboxIDs)
			case "keywords":
				out[name] = orEmpty(e.Keywords)
			case "size":
				out[name] = e.Size
			case "receivedAt":
				out[name] = e.ReceivedAt
			}
		}
		if signed {
			signatures[e.ID].show(in.Properties, out)
		}
		list = append(list, out)
	}
	return struct {
		AccountID jmap.ID    `json:"accountId"`
		State     jmap.State `json:"state"`
		List      []any      `json:"list"`
		NotFound  []jmap.ID  `json:"notFound"`
	}{a.ID, state, list, sortedKeys(missing)}, nil
}

// broken shows a stored file that is not a message as plain text.
func broken(raw []byte) *Message {
	p := &Part{ID: "1", Type: "text/plain", Charset: "us-ascii", raw: raw}
	return &Message{Headers: []Header{}, Body: p, TextBody: []*Part{p}, HTMLBody: []*Part{p}}
}

// result is the response of a /set, in which the methods here still change
// something.
type result struct {
	AccountID    jmap.ID                 `json:"accountId"`
	OldState     jmap.State              `json:"oldState"`
	NewState     jmap.State              `json:"newState"`
	Created      map[jmap.ID]object      `json:"created"`
	Updated      jsontext.Value          `json:"updated"`
	Destroyed    jsontext.Value          `json:"destroyed"`
	NotCreated   map[jmap.ID]*jmap.Error `json:"notCreated"`
	NotUpdated   jsontext.Value          `json:"notUpdated"`
	NotDestroyed jsontext.Value          `json:"notDestroyed"`
}

// create runs the generic /set with messages that are ready.
func (m *server) create(ctx context.Context, c *jmap.Call, set jmap.Handler, args object, metadata map[jmap.ID]object, ready drafts, refused map[jmap.ID]*jmap.Error) (*result, error) {
	for key, meta := range metadata {
		b, err := json.Marshal(string(key))
		if err != nil {
			return nil, err
		}
		meta["draft"] = b
	}
	b, err := json.Marshal(metadata)
	if err != nil {
		return nil, err
	}
	args["create"] = b
	next, err := c.With(args)
	if err != nil {
		return nil, err
	}
	answer, err := set(context.WithValue(ctx, draftsKey{}, ready), next)
	if err != nil {
		return nil, err
	}
	raw, ok := answer.(jsontext.Value)
	if !ok {
		return nil, errors.New("mail: unexpected response of /set")
	}
	var out result
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	if len(refused) > 0 && out.NotCreated == nil {
		out.NotCreated = map[jmap.ID]*jmap.Error{}
	}
	for key, e := range refused {
		out.NotCreated[key] = e
	}
	return &out, nil
}

// refusal returns the error for one object, and reports it if it is not meant
// for the client.
func refusal(c *jmap.Call, err error) *jmap.Error {
	if e, ok := errors.AsType[*jmap.Error](err); ok {
		return e
	}
	c.Report(err)
	return &jmap.Error{Type: "serverFail"}
}

// start checks the account and the number of new objects before any message is
// read or built.
func start(c *jmap.Call, id *jmap.ID, n int) (jmap.Account, error) {
	a, err := c.Account(id)
	if err != nil {
		return a, err
	}
	if a.ReadOnly {
		return a, &jmap.Error{Type: "accountReadOnly"}
	}
	if n > c.Limits().ObjectsInSet {
		return a, jmap.ErrRequestTooLarge
	}
	return a, nil
}

// budget limits the size of all messages in one call together, because they
// are in memory at the same time.
type budget int64

func (b *budget) spend(n int) error {
	if *b -= budget(n); *b < 0 {
		return &jmap.Error{Type: "tooLarge", Description: "The messages in this call are too large together."}
	}
	return nil
}

func (m *server) budget() *budget { return new(budget(2 * m.Limits.Message)) }

func (m *server) setEmails(ctx context.Context, c *jmap.Call, set jmap.Handler) (any, error) {
	var in struct {
		AccountID *jmap.ID           `json:"accountId"`
		IfInState *jmap.State        `json:"ifInState"`
		Create    map[jmap.ID]object `json:"create"`
		Update    map[jmap.ID]object `json:"update"`
		Destroy   []jmap.ID          `json:"destroy"`
	}
	if err := c.Decode(&in); err != nil {
		return nil, err
	}
	a, err := start(c, in.AccountID, len(in.Create)+len(in.Update)+len(in.Destroy))
	if err != nil {
		return nil, err
	}
	if len(in.Create) == 0 {
		return set(ctx, c)
	}
	// Read files and build messages before the transaction, which holds up
	// everyone else in the account.
	ready, refused, meta := drafts{}, map[jmap.ID]*jmap.Error{}, map[jmap.ID]object{}
	left := m.budget()
	for _, key := range sortedKeys(in.Create) {
		sent := in.Create[key]
		if !key.Valid() || sent == nil {
			return nil, &jmap.Error{Type: "invalidArguments", Description: "create needs valid creation IDs and objects"}
		}
		own := object{}
		var bad []string
		for _, name := range []string{"mailboxIds", "keywords", "receivedAt"} {
			if v, ok := sent[name]; ok {
				own[name] = v
				delete(sent, name)
			}
		}
		for _, name := range []string{"id", "blobId", "threadId", "size", "hasAttachment", "preview", "headers"} {
			if _, ok := sent[name]; ok {
				bad = append(bad, name)
			}
		}
		if own["mailboxIds"] == nil {
			bad = append(bad, "mailboxIds")
		}
		if bad != nil {
			refused[key] = jmap.Invalid("", bad...)
			continue
		}
		b := builder{maxSize: m.Limits.Attachments, open: func(id jmap.ID) ([]byte, error) {
			if err := left.spend(0); err != nil {
				return nil, err // read nothing more
			}
			content, err := m.load(ctx, a.ID, id)
			if err == nil {
				err = left.spend(len(content))
			}
			return content, err
		}}
		raw, err := b.build(sent)
		if err == nil && int64(len(raw)) > m.Limits.Message {
			err = jmap.ErrTooLarge
		}
		if err == nil {
			err = left.spend(len(raw))
		}
		var parsed *Message
		if err == nil {
			parsed, err = Parse(raw)
		}
		if err != nil {
			refused[key] = refusal(c, err)
			continue
		}
		ready[string(key)] = draft{raw, parsed.Summary()}
		meta[key] = own
	}
	args := object{}
	for name, v := range c.Args {
		args[name] = v
	}
	out, err := m.create(ctx, c, set, args, meta, ready, refused)
	if err != nil {
		return nil, err
	}
	return withNulls(out)
}

// withNulls encodes a response in which an empty list or map is null.
func withNulls(v any) (any, error) {
	b, err := json.Marshal(v, json.Deterministic(true), json.FormatNilMapAsNull(true), json.FormatNilSliceAsNull(true))
	return jsontext.Value(b), err
}

// onlyIDs keeps the properties that the client cannot know. RFC 8621 lists them
// for a message that already existed.
func onlyIDs(created map[jmap.ID]object) map[jmap.ID]object {
	for _, o := range created {
		for name := range o {
			if name != "id" && name != "blobId" && name != "threadId" && name != "size" {
				delete(o, name)
			}
		}
	}
	return created
}

func (m *server) importEmails(ctx context.Context, c *jmap.Call, set jmap.Handler) (any, error) {
	var in struct {
		AccountID *jmap.ID                   `json:"accountId"`
		IfInState jsontext.Value             `json:"ifInState"`
		Emails    map[jmap.ID]jsontext.Value `json:"emails"`
	}
	if err := c.Decode(&in); err != nil {
		return nil, err
	}
	a, err := start(c, in.AccountID, len(in.Emails))
	if err != nil {
		return nil, err
	}
	if in.Emails == nil {
		return nil, &jmap.Error{Type: "invalidArguments", Description: "emails is required"}
	}
	ready, refused, meta := drafts{}, map[jmap.ID]*jmap.Error{}, map[jmap.ID]object{}
	left := m.budget()
	for _, key := range sortedKeys(in.Emails) {
		if !key.Valid() {
			return nil, &jmap.Error{Type: "invalidArguments", Description: "emails needs valid creation IDs"}
		}
		var sent struct {
			BlobID     *jmap.ID       `json:"blobId"`
			MailboxIDs jsontext.Value `json:"mailboxIds"`
			Keywords   jsontext.Value `json:"keywords"`
			ReceivedAt *jmap.UTCDate  `json:"receivedAt"`
		}
		if err := decode(in.Emails[key], &sent); err != nil || sent.BlobID == nil {
			refused[key] = jmap.Invalid("an import needs a blobId and mailboxIds, and can have keywords and receivedAt", "blobId")
			continue
		}
		var raw []byte
		err := left.spend(0)
		if err == nil {
			raw, err = m.load(ctx, a.ID, *sent.BlobID)
		}
		if errors.Is(err, jmap.ErrNotFound) {
			err = jmap.Invalid("there is no such file", "blobId")
		}
		if err == nil {
			err = left.spend(len(raw))
		}
		var parsed *Message
		if err == nil {
			if parsed, err = Parse(raw); err != nil {
				err = &jmap.Error{Type: "invalidEmail"}
			}
		}
		if err != nil {
			refused[key] = refusal(c, err)
			continue
		}
		if sent.ReceivedAt == nil {
			sent.ReceivedAt = received(parsed)
		}
		own, err := metadataOf(sent.MailboxIDs, sent.Keywords, sent.ReceivedAt)
		if err != nil {
			return nil, err
		}
		ready[string(key)] = draft{raw, parsed.Summary()}
		meta[key] = own
	}
	args := object{"accountId": c.Args["accountId"]}
	if !isNull(in.IfInState) {
		args["ifInState"] = in.IfInState
	}
	out, err := m.create(ctx, c, set, args, meta, ready, refused)
	if err != nil {
		return nil, err
	}
	return withNulls(struct {
		AccountID  jmap.ID                 `json:"accountId"`
		OldState   jmap.State              `json:"oldState"`
		NewState   jmap.State              `json:"newState"`
		Created    map[jmap.ID]object      `json:"created"`
		NotCreated map[jmap.ID]*jmap.Error `json:"notCreated"`
	}{out.AccountID, out.OldState, out.NewState, onlyIDs(out.Created), out.NotCreated})
}

func orNullMap[V any](m map[jmap.ID]V) any {
	if len(m) == 0 {
		return nil
	}
	return m
}

func metadataOf(mailboxes, keywords jsontext.Value, at *jmap.UTCDate) (object, error) {
	own := object{"mailboxIds": mailboxes}
	if isNull(mailboxes) {
		own["mailboxIds"] = jsontext.Value("{}") // refused later
	}
	if !isNull(keywords) {
		own["keywords"] = keywords
	}
	if at != nil {
		b, err := json.Marshal(at)
		if err != nil {
			return nil, err
		}
		own["receivedAt"] = b
	}
	return own, nil
}

// received returns when the last mail server accepted the message.
func received(m *Message) *jmap.UTCDate {
	for _, h := range m.Headers { // the newest one is at the top
		if !strings.EqualFold(h.Name, "Received") {
			continue
		}
		i := strings.LastIndexByte(h.Value, ';')
		if i < 0 {
			return nil
		}
		if d := parseDate(h.Value[i+1:]); d != nil && d.Before(time.Now().Add(24*time.Hour)) {
			return &jmap.UTCDate{Time: d.UTC()}
		}
		return nil
	}
	return nil
}

func (m *server) copyEmails(ctx context.Context, c *jmap.Call, set jmap.Handler) (any, error) {
	var in struct {
		From            *jmap.ID                   `json:"fromAccountId"`
		IfFromInState   *jmap.State                `json:"ifFromInState"`
		AccountID       *jmap.ID                   `json:"accountId"`
		IfInState       jsontext.Value             `json:"ifInState"`
		Create          map[jmap.ID]jsontext.Value `json:"create"`
		DestroyOriginal bool                       `json:"onSuccessDestroyOriginal"`
		DestroyInState  *jmap.State                `json:"destroyFromIfInState"`
	}
	if err := c.Decode(&in); err != nil {
		return nil, err
	}
	a, err := start(c, in.AccountID, len(in.Create))
	if err != nil {
		return nil, err
	}
	if in.From == nil || in.Create == nil {
		return nil, &jmap.Error{Type: "invalidArguments", Description: "fromAccountId and create are required"}
	}
	from, err := c.Account(in.From)
	if e, ok := errors.AsType[*jmap.Error](err); ok && e.Type == "accountNotFound" {
		return nil, &jmap.Error{Type: "fromAccountNotFound"}
	} else if ok {
		return nil, &jmap.Error{Type: "fromAccountNotSupportedByMethod"}
	}
	if from.ID == a.ID {
		return nil, &jmap.Error{Type: "invalidArguments", Description: "the accounts must be different"}
	}
	type copied struct {
		ID         jmap.ID        `json:"id"`
		MailboxIDs jsontext.Value `json:"mailboxIds"`
		Keywords   jsontext.Value `json:"keywords"`
		ReceivedAt *jmap.UTCDate  `json:"receivedAt"`
	}
	refused, wanted := map[jmap.ID]*jmap.Error{}, map[jmap.ID]copied{}
	ids := []jmap.ID{}
	for _, key := range sortedKeys(in.Create) {
		if !key.Valid() {
			return nil, &jmap.Error{Type: "invalidArguments", Description: "create needs valid creation IDs"}
		}
		var one copied
		if err := decode(in.Create[key], &one); err != nil {
			refused[key] = jmap.Invalid("a copy needs an id and mailboxIds, and can have keywords and receivedAt")
			continue
		}
		if one.ID = c.Resolve(one.ID); !one.ID.Valid() {
			refused[key] = jmap.ErrNotFound
			continue
		}
		wanted[key] = one
		ids = append(ids, one.ID)
	}
	slices.Sort(ids)
	found, state, err := m.Emails.Get(ctx, from.ID, slices.Compact(ids), nil)
	if err != nil {
		return nil, err
	}
	if in.IfFromInState != nil && *in.IfFromInState != state {
		return nil, &jmap.Error{Type: "stateMismatch"}
	}
	originals := map[jmap.ID]Email{}
	for _, e := range found {
		originals[e.ID] = e
	}
	ready, meta := drafts{}, map[jmap.ID]object{}
	left := m.budget()
	for _, key := range sortedKeys(wanted) {
		one := wanted[key]
		e, ok := originals[one.ID]
		if !ok {
			refused[key] = jmap.ErrNotFound
			continue
		}
		var raw []byte
		err := left.spend(0)
		if err == nil {
			raw, err = m.load(ctx, from.ID, e.BlobID)
		}
		if err == nil {
			err = left.spend(len(raw))
		}
		if err != nil {
			refused[key] = refusal(c, err)
			continue
		}
		summary := e.Summary
		if summary == nil {
			parsed, err := Parse(raw)
			if err != nil {
				parsed = broken(raw)
			}
			summary = parsed.Summary()
		}
		if one.ReceivedAt == nil {
			one.ReceivedAt = &e.ReceivedAt
		}
		if one.Keywords == nil {
			if one.Keywords, err = json.Marshal(orEmpty(e.Keywords)); err != nil {
				return nil, err
			}
		}
		if meta[key], err = metadataOf(one.MailboxIDs, one.Keywords, one.ReceivedAt); err != nil {
			return nil, err
		}
		ready[string(key)] = draft{raw, summary}
	}
	args := object{"accountId": c.Args["accountId"]}
	if !isNull(in.IfInState) {
		args["ifInState"] = in.IfInState
	}
	out, err := m.create(ctx, c, set, args, meta, ready, refused)
	if err != nil {
		return nil, err
	}
	if in.DestroyOriginal && len(out.Created) > 0 {
		var gone []jmap.ID
		for key := range out.Created {
			gone = append(gone, wanted[key].ID)
		}
		slices.Sort(gone)
		implicit := map[string]any{"accountId": from.ID, "destroy": slices.Compact(gone)}
		if in.DestroyInState != nil {
			implicit["ifInState"] = *in.DestroyInState
		}
		if err := c.Then("Email/set", implicit); err != nil {
			return nil, err
		}
	}
	return withNulls(struct {
		From       jmap.ID                 `json:"fromAccountId"`
		AccountID  jmap.ID                 `json:"accountId"`
		OldState   jmap.State              `json:"oldState"`
		NewState   jmap.State              `json:"newState"`
		Created    map[jmap.ID]object      `json:"created"`
		NotCreated map[jmap.ID]*jmap.Error `json:"notCreated"`
	}{from.ID, out.AccountID, out.OldState, out.NewState, onlyIDs(out.Created), out.NotCreated})
}

func (m *server) parseEmails(ctx context.Context, c *jmap.Call) (any, error) {
	var in struct {
		AccountID *jmap.ID  `json:"accountId"`
		BlobIDs   []jmap.ID `json:"blobIds"`
		view      `json:",embed"`
	}
	if err := c.Decode(&in); err != nil {
		return nil, err
	}
	a, err := c.Account(in.AccountID)
	if err != nil {
		return nil, err
	}
	if in.BlobIDs == nil {
		return nil, &jmap.Error{Type: "invalidArguments", Description: "blobIds is required"}
	}
	if len(in.BlobIDs) > c.Limits().ObjectsInGet {
		return nil, jmap.ErrRequestTooLarge
	}
	if err := in.check(slices.Concat(summaryProperties, bodyProperties), c.Left()); err != nil {
		return nil, err
	}
	parsed := map[jmap.ID]any{}
	var bad, missing []jmap.ID
	seen := map[jmap.ID]bool{}
	left := m.budget()
	for _, asked := range in.BlobIDs {
		if err := ctx.Err(); err != nil {
			return nil, err // the client is gone
		}
		id := c.Resolve(asked)
		if seen[id] {
			continue
		}
		seen[id] = true
		raw, err := m.load(ctx, a.ID, id)
		switch {
		case errors.Is(err, jmap.ErrNotFound):
			missing = append(missing, id)
			continue
		case errors.Is(err, jmap.ErrTooLarge):
			bad = append(bad, id)
			continue
		case err != nil:
			return nil, err
		}
		if left.spend(len(raw)) != nil {
			return nil, jmap.ErrRequestTooLarge
		}
		msg, err := Parse(raw)
		if err != nil {
			bad = append(bad, id)
			continue
		}
		out, err := in.show(id, msg, msg.Summary())
		if err != nil {
			return nil, err
		}
		for _, name := range in.Properties {
			switch name {
			case "blobId":
				out[name] = id
			case "size":
				out[name] = len(raw)
			case "id", "threadId", "mailboxIds", "keywords", "receivedAt":
				out[name] = nil
			}
		}
		parsed[id] = out
	}
	return struct {
		AccountID   jmap.ID `json:"accountId"`
		Parsed      any     `json:"parsed"`
		NotParsable any     `json:"notParsable"`
		NotFound    any     `json:"notFound"`
	}{a.ID, orNullMap(parsed), orNull(bad), orNull(missing)}, nil // no other list becomes null
}
