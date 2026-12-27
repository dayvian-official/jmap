package mail

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"slices"
	"strings"

	"github.com/dayvian-official/jmap"
)

// Identity is an address that the user may send from.
type Identity struct {
	ID   jmap.ID `json:"id"`
	Name string  `json:"name"`
	// Email may be "*@example.com", which allows every address there.
	Email         string    `json:"email" jmap:"immutable"`
	ReplyTo       []Address `json:"replyTo"`
	Bcc           []Address `json:"bcc"`
	TextSignature string    `json:"textSignature"`
	HTMLSignature string    `json:"htmlSignature"`
	MayDelete     bool      `json:"mayDelete" jmap:"server"`
}

// Sending is a message for which [Config.MaySend] decides. The addresses are
// valid, but nothing else about them is certain. A client can write any message
// and say that it redirects it, so compare that with what really arrived.
type Sending struct {
	Identity Identity
	EmailID  jmap.ID
	From     []string // in the message
	Sender   string   // in the message, or empty
	MailFrom string   // the return address, or empty for none
	To       []string // where it really goes
	Message  *Message // for example to look at Resent-From
}

func (i Identity) allows(address string) bool {
	if domain, ok := strings.CutPrefix(i.Email, "*@"); ok {
		at := strings.LastIndexByte(address, '@')
		return at > 0 && strings.EqualFold(address[at+1:], domain)
	}
	return strings.EqualFold(i.Email, address)
}

// Submission is a message that is being sent, or was.
type Submission struct {
	ID         jmap.ID `json:"id"`
	IdentityID jmap.ID `json:"identityId" jmap:"immutable"`
	EmailID    jmap.ID `json:"emailId" jmap:"immutable"`
	ThreadID   jmap.ID `json:"threadId" jmap:"server"`
	// Envelope is never nil in [Submissions.Create].
	Envelope       *Envelope                  `json:"envelope" jmap:"immutable"`
	SendAt         jmap.UTCDate               `json:"sendAt" jmap:"server"`
	UndoStatus     string                     `json:"undoStatus"` // one of the Undo constants
	DeliveryStatus map[string]*DeliveryStatus `json:"deliveryStatus" jmap:"server"`
	DSNBlobIDs     []jmap.ID                  `json:"dsnBlobIds" jmap:"server"`
	MDNBlobIDs     []jmap.ID                  `json:"mdnBlobIds" jmap:"server"`

	// Raw is the message to send, without Bcc. It is only set in Create. A
	// client may have uploaded it, so lines can be too long for SMTP or end in
	// a single CR or LF. Correct that before you send it.
	Raw []byte `json:"-"`
}

// Values of [Submission.UndoStatus].
const (
	UndoPending  = "pending" // it can perhaps still be stopped
	UndoFinal    = "final"
	UndoCanceled = "canceled"
)

// Envelope says where a message really goes, whatever its header says.
type Envelope struct {
	MailFrom EnvelopeAddress   `json:"mailFrom"`
	RcptTo   []EnvelopeAddress `json:"rcptTo"`
}

// EnvelopeAddress is an address with parameters for SMTP. A nil value is a
// parameter without a value. The values are not encoded for SMTP yet.
type EnvelopeAddress struct {
	Email      string             `json:"email"`
	Parameters map[string]*string `json:"parameters"`
}

// DeliveryStatus is what is known about one recipient.
type DeliveryStatus struct {
	SMTPReply string `json:"smtpReply"`
	Delivered string `json:"delivered"` // "queued", "yes", "no" or "unknown"
	Displayed string `json:"displayed"` // "yes" or "unknown"
}

// Submissions sends messages.
//
// Create receives a submission that was checked: the identity or
// [Config.MaySend] allows the addresses in From and in the envelope, and all
// recipients are valid. Put Raw in a queue and set ID, SendAt and UndoStatus.
// The queue must not depend on the Email, which may be destroyed at any time.
//
// Update is only called to cancel a pending submission. Return
// [ErrCannotUnsend] if it is too late. Destroy removes the record, and does not
// stop the message.
type Submissions interface {
	jmap.Reader[Submission]
	jmap.Separate[Submission]

	// Query searches submissions.
	jmap.Querier[SubmissionFilter]
}

// SubmissionFilter has the conditions of RFC 8621, section 7.3. The properties
// to sort on are "emailId", "threadId" and "sentAt", which means SendAt.
type SubmissionFilter struct {
	IdentityIDs []jmap.ID     `json:"identityIds"`
	EmailIDs    []jmap.ID     `json:"emailIds"`
	ThreadIDs   []jmap.ID     `json:"threadIds"`
	UndoStatus  string        `json:"undoStatus"`
	Before      *jmap.UTCDate `json:"before"` // not the moment itself
	After       *jmap.UTCDate `json:"after"`  // or the moment itself
}

func (m *server) registerSubmissions(s *jmap.Server) {
	identities := m.Identities
	if w, ok := identities.(jmap.Writer[Identity]); ok {
		identities = identityWriter{identities, w}
	}
	jmap.Register(s, SubmissionCapability, "Identity", identities)
	jmap.Register(s, SubmissionCapability, "EmailSubmission", submissions{m.Submissions, m})
	if q, ok := m.Submissions.(jmap.QueryChanger[SubmissionFilter]); ok {
		jmap.RegisterQuery(s, "EmailSubmission", struct {
			jmap.Querier[SubmissionFilter]
			jmap.QueryChanger[SubmissionFilter]
		}{m.Submissions, q})
	} else {
		jmap.RegisterQuery(s, "EmailSubmission", jmap.Querier[SubmissionFilter](m.Submissions))
	}
	s.Wrap("EmailSubmission/set", m.afterSending)

	extensions := map[string][]string{}
	for name, args := range m.Limits.SubmissionExtensions {
		extensions[name] = append([]string{}, args...)
	}
	s.Describe(SubmissionCapability, nil, func(jmap.Account) any {
		return map[string]any{"maxDelayedSend": m.Limits.DelayedSend, "submissionExtensions": extensions}
	})
}

type identityWriter struct {
	jmap.Reader[Identity]
	w jmap.Writer[Identity]
}

func (s identityWriter) Write(ctx context.Context, account jmap.ID, fn func(jmap.Tx[Identity]) error) error {
	return s.w.Write(ctx, account, func(tx jmap.Tx[Identity]) error { return fn(identityTx{tx}) })
}

type identityTx struct{ jmap.Tx[Identity] }

func checkIdentity(i *Identity) error {
	var bad []string
	if hasControl(i.Name) {
		bad = append(bad, "name")
	}
	email := i.Email
	if domain, ok := strings.CutPrefix(email, "*@"); ok {
		email = "any@" + domain
	}
	if !validAddress(email) {
		bad = append(bad, "email")
	}
	for name, list := range map[string][]Address{"replyTo": i.ReplyTo, "bcc": i.Bcc} {
		if _, err := formatAddresses(list); err != nil {
			bad = append(bad, name)
		}
	}
	if bad != nil {
		slices.Sort(bad)
		return jmap.Invalid("", bad...)
	}
	return nil
}

func (t identityTx) Create(i *Identity) error {
	if err := checkIdentity(i); err != nil {
		return err
	}
	return t.Tx.Create(i)
}

func (t identityTx) Update(id jmap.ID, change func(*Identity) error) error {
	return t.Tx.Update(id, func(i *Identity) error {
		if err := change(i); err != nil {
			return err
		}
		return checkIdentity(i)
	})
}

type submissions struct {
	Submissions
	m *server
}

func (s submissions) Update(ctx context.Context, account, id jmap.ID, change func(*Submission) error) error {
	return s.Submissions.Update(ctx, account, id, func(v *Submission) error {
		before := v.UndoStatus
		if err := change(v); err != nil {
			return err
		}
		switch {
		case v.UndoStatus == before:
			return nil
		case v.UndoStatus != UndoCanceled:
			return jmap.Invalid("", "undoStatus")
		case before != UndoPending:
			return ErrCannotUnsend
		}
		return nil
	})
}

func (s submissions) Create(ctx context.Context, account jmap.ID, v *Submission) error {
	var bad []string
	// Only the server may set this, but meli always sends "final". Refusing
	// that would leave a message unsent that someone believes was sent.
	if v.UndoStatus != "" && v.UndoStatus != UndoPending && v.UndoStatus != UndoFinal {
		bad = append(bad, "undoStatus")
	}
	v.UndoStatus = ""
	emails, _, err := s.m.Emails.Get(ctx, account, valid(v.EmailID), []string{"blobId", "id", "threadId"})
	if err != nil {
		return err
	}
	if len(emails) != 1 {
		bad = append(bad, "emailId")
	}
	identities, _, err := s.m.Identities.Get(ctx, account, valid(v.IdentityID), nil)
	if err != nil {
		return err
	}
	if len(identities) != 1 {
		bad = append(bad, "identityId")
	}
	if bad != nil {
		return jmap.Invalid("", bad...)
	}
	raw, err := s.m.load(ctx, account, emails[0].BlobID)
	if errors.Is(err, jmap.ErrNotFound) {
		return jmap.Invalid("", "emailId")
	}
	if errors.Is(err, jmap.ErrTooLarge) || int64(len(raw)) > s.m.Limits.Message {
		return &jmap.Error{Type: "tooLarge", Extra: map[string]any{"maxSize": s.m.Limits.Message}}
	}
	if err != nil {
		return err
	}
	msg, err := Parse(raw)
	if err != nil {
		return &jmap.Error{Type: "invalidEmail", Description: "The email is not a valid message."}
	}
	envelope, ask, err := s.m.envelope(msg, identities[0], v.Envelope)
	if err != nil {
		return err
	}
	if ask != nil {
		ask.EmailID = v.EmailID
		if ok, err := s.m.MaySend(ctx, account, *ask); err != nil {
			return err
		} else if !ok {
			return ask.refused(identities[0])
		}
	}
	v.Envelope = envelope
	v.ThreadID = emails[0].ThreadID
	v.Raw = withoutFields(raw, "bcc", "resent-bcc")
	if err := s.Submissions.Create(ctx, account, v); err != nil {
		return err
	}
	if v.UndoStatus != UndoPending && v.UndoStatus != UndoFinal || v.SendAt.IsZero() {
		return errors.New("mail: storage did not set UndoStatus or SendAt of a submission")
	}
	return nil
}

func valid(id jmap.ID) []jmap.ID {
	if id.Valid() {
		return []jmap.ID{id}
	}
	return []jmap.ID{}
}

// refused returns the reason to refuse a message, or nil if the identity has all
// its addresses.
func (s *Sending) refused(who Identity) error {
	for _, a := range append([]string{cmp.Or(s.Sender, s.From[0])}, s.From...) {
		if !who.allows(a) {
			return ErrForbiddenFrom
		}
	}
	if !who.allows(s.MailFrom) {
		return &jmap.Error{Type: "forbiddenMailFrom"}
	}
	return nil
}

// envelope checks who sends and who receives. It makes the envelope if the
// client did not give one (RFC 8621, section 7). It returns a Sending if MaySend
// has to decide.
func (m *server) envelope(msg *Message, who Identity, e *Envelope) (*Envelope, *Sending, error) {
	people := func(name string) (list []Address, fields int) {
		for _, h := range msg.Headers {
			if strings.EqualFold(h.Name, name) {
				list = append(list, parseAddresses(h.Value)...)
				fields++
			}
		}
		return list, fields
	}
	if msg.irregular {
		// Someone else could see another sender than the one we check.
		return nil, nil, &jmap.Error{Type: "invalidEmail", Description: "The header has too many fields, or a line that is not a field."}
	}
	from, n := people("From")
	sender, senders := people("Sender")
	var invalid []string
	if n != 1 || len(from) == 0 || len(from) >= maxList || slices.ContainsFunc(from, func(a Address) bool { return !validAddress(a.Email) }) {
		invalid = append(invalid, "from")
	}
	if senders > 1 || senders == 1 && (len(sender) != 1 || !validAddress(sender[0].Email)) || senders == 0 && len(from) > 1 {
		invalid = append(invalid, "sender")
	}
	if _, n := people("Date"); n != 1 {
		invalid = append(invalid, "sentAt")
	}
	if invalid != nil {
		return nil, nil, &jmap.Error{Type: "invalidEmail", Properties: invalid}
	}
	if e == nil {
		e = &Envelope{MailFrom: EnvelopeAddress{Email: append(sender, from...)[0].Email}}
		for _, name := range []string{"To", "Cc", "Bcc"} {
			list, _ := people(name)
			for _, a := range list {
				e.RcptTo = append(e.RcptTo, EnvelopeAddress{Email: a.Email})
			}
		}
		seen := map[string]bool{}
		e.RcptTo = slices.DeleteFunc(e.RcptTo, func(a EnvelopeAddress) bool {
			key := strings.ToLower(a.Email)
			defer func() { seen[key] = true }()
			return seen[key]
		})
	}
	s := &Sending{Identity: who, MailFrom: e.MailFrom.Email, Message: msg}
	for _, a := range from {
		s.From = append(s.From, a.Email)
	}
	if len(sender) > 0 {
		s.Sender = sender[0].Email
	}
	reason := s.refused(who)
	if reason != nil && m.MaySend == nil {
		return nil, nil, reason
	}
	if s.MailFrom != "" && !validAddress(s.MailFrom) {
		return nil, nil, &jmap.Error{Type: "forbiddenMailFrom"}
	}
	if len(e.RcptTo) == 0 {
		return nil, nil, &jmap.Error{Type: "noRecipients"}
	}
	if limit := m.Limits.Recipients; len(e.RcptTo) > limit {
		return nil, nil, &jmap.Error{Type: "tooManyRecipients", Extra: map[string]any{"maxRecipients": limit}}
	}
	var wrong []string
	for _, a := range e.RcptTo {
		if !validAddress(a.Email) || !printable(a.Email) && !m.extension("SMTPUTF8") {
			wrong = append(wrong, a.Email)
		}
	}
	if wrong != nil {
		return nil, nil, &jmap.Error{Type: "invalidRecipients", Extra: map[string]any{"invalidRecipients": wrong}}
	}
	for _, a := range append([]EnvelopeAddress{e.MailFrom}, e.RcptTo...) {
		for name, value := range a.Parameters {
			if !m.extension(parameterOf[strings.ToUpper(name)]) || value != nil && (hasControl(*value) || strings.ContainsAny(*value, "\t")) {
				return nil, nil, jmap.Invalid("the server does not support the parameter "+name, "envelope")
			}
		}
	}
	if reason == nil {
		return e, nil, nil
	}
	for _, a := range e.RcptTo {
		s.To = append(s.To, a.Email)
	}
	return e, s, nil
}

// parameterOf maps a parameter to the SMTP extension that defines it.
var parameterOf = map[string]string{
	"SIZE": "SIZE", "BODY": "8BITMIME", "SMTPUTF8": "SMTPUTF8",
	"RET": "DSN", "ENVID": "DSN", "NOTIFY": "DSN", "ORCPT": "DSN",
	"HOLDFOR": "FUTURERELEASE", "HOLDUNTIL": "FUTURERELEASE",
	"BY": "DELIVERBY", "MT-PRIORITY": "MT-PRIORITY",
}

func (m *server) extension(name string) bool {
	for have := range m.Limits.SubmissionExtensions {
		if name != "" && strings.EqualFold(have, name) {
			return true
		}
	}
	return false
}

// validAddress is strict, because the address goes into an SMTP command.
func validAddress(s string) bool {
	i := strings.LastIndexByte(s, '@')
	if i < 1 || i > 64 || len(s) > 254 || hasControl(s) {
		return false
	}
	local, domain := s[:i], s[i+1:]
	if local[0] == '"' {
		p := scanner{s: local}
		p.quoted()
		if len(local) < 3 || p.i != len(local) || local[len(local)-1] != '"' {
			return false
		}
	} else {
		for part := range strings.SplitSeq(local, ".") {
			if part == "" || strings.ContainsAny(part, " \t()<>[]:;@\\,\"") {
				return false
			}
		}
	}
	return validDomain(domain)
}

func validDomain(s string) bool {
	if s == "" || len(s) > 253 {
		return false
	}
	if s[0] == '[' {
		return len(s) > 2 && s[len(s)-1] == ']' && strings.Trim(s[1:len(s)-1], "0123456789abcdefABCDEFIPvV:.") == ""
	}
	for label := range strings.SplitSeq(s, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range []byte(label) {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c >= 0x80) {
				return false
			}
		}
	}
	return true
}

// withoutFields returns the message without these header fields.
func withoutFields(raw []byte, names ...string) []byte {
	out := make([]byte, 0, len(raw))
	skip := false
	for pos := 0; pos < len(raw); {
		next := len(raw)
		if n := bytes.IndexByte(raw[pos:], '\n'); n >= 0 {
			next = pos + n + 1
		}
		line := raw[pos:next]
		if len(bytes.TrimRight(line, "\r\n")) == 0 {
			return append(out, raw[pos:]...)
		}
		if line[0] != ' ' && line[0] != '\t' {
			name, _, ok := bytes.Cut(line, []byte(":"))
			skip = ok && slices.Contains(names, strings.ToLower(string(bytes.TrimRight(name, " \t"))))
		}
		if !skip {
			out = append(out, line...)
		}
		pos = next
	}
	return out
}

// afterSending carries out onSuccessUpdateEmail and onSuccessDestroyEmail.
func (m *server) afterSending(next jmap.Handler) jmap.Handler {
	return func(ctx context.Context, c *jmap.Call) (any, error) {
		var update map[jmap.ID]object
		var destroy []jmap.ID
		if err := c.Take("onSuccessUpdateEmail", &update); err != nil {
			return nil, err
		}
		if err := c.Take("onSuccessDestroyEmail", &destroy); err != nil {
			return nil, err
		}
		if len(update)+len(destroy) == 0 {
			return next(ctx, c)
		}
		if len(update)+len(destroy) > c.Limits().ObjectsInSet {
			return nil, jmap.ErrRequestTooLarge
		}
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
		a, err := c.Account(in.AccountID)
		if err != nil {
			return nil, err
		}
		// Look up the email of older submissions now, because this call may
		// destroy them.
		email := map[jmap.ID]jmap.ID{}
		var older []jmap.ID
		for _, id := range slices.Concat(sortedKeys(update), destroy) {
			ref, isRef := strings.CutPrefix(string(id), "#")
			if sent, ok := in.Create[jmap.ID(ref)]; isRef && ok {
				var of jmap.ID
				if json.Unmarshal(sent["emailId"], &of) == nil {
					email[id] = c.Resolve(of)
				}
			} else if id = c.Resolve(id); id.Valid() {
				older = append(older, id)
			}
		}
		if older != nil {
			slices.Sort(older)
			found, _, err := m.Submissions.Get(ctx, a.ID, slices.Compact(older), nil)
			if err != nil {
				return nil, err
			}
			for _, s := range found {
				email[s.ID] = s.EmailID
			}
		}
		answer, err := next(ctx, c)
		if err != nil {
			return nil, err
		}
		raw, ok := answer.(jsontext.Value)
		if !ok {
			return nil, errors.New("mail: unexpected response of /set")
		}
		var out struct {
			Created   map[jmap.ID]object         `json:"created"`
			Updated   map[jmap.ID]jsontext.Value `json:"updated"`
			Destroyed []jmap.ID                  `json:"destroyed"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, err
		}
		succeeded := func(id jmap.ID) (jmap.ID, bool) {
			if ref, isRef := strings.CutPrefix(string(id), "#"); isRef {
				if _, ok := in.Create[jmap.ID(ref)]; ok {
					_, ok = out.Created[jmap.ID(ref)]
					return email[id], ok && email[id] != ""
				}
			}
			id = c.Resolve(id)
			_, updated := out.Updated[id]
			return email[id], (updated || slices.Contains(out.Destroyed, id)) && email[id] != ""
		}
		patches := map[jmap.ID]object{}
		for _, id := range sortedKeys(update) {
			if of, ok := succeeded(id); ok {
				if patches[of] == nil {
					patches[of] = object{}
				}
				for path, value := range update[id] {
					patches[of][path] = value
				}
			}
		}
		gone := []jmap.ID{}
		for _, id := range destroy {
			if of, ok := succeeded(id); ok && !slices.Contains(gone, of) {
				gone = append(gone, of)
			}
		}
		if len(patches)+len(gone) > 0 {
			err = c.Then("Email/set", map[string]any{"accountId": a.ID, "update": patches, "destroy": gone})
		}
		return answer, err
	}
}
