package mail

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/dayvian-official/jmap"
)

// ReceiptCapability is the capability of JMAP for read receipts (RFC 9007).
const ReceiptCapability = "urn:ietf:params:jmap:mdn"

// Receipts sends and finds read receipts. The standard calls them message
// disposition notifications, or MDN.
type Receipts interface {
	// Send puts a receipt in a queue. The same message must not get two, so
	// refuse the second one with [ErrReceiptSent], also if it comes at the same
	// moment. After this the client sets the keyword "$mdnsent".
	Send(ctx context.Context, account jmap.ID, r *Receipt) error

	// Find returns the message that a receipt is about, by its Message-ID
	// without angle brackets. It returns an empty ID if there is none, or more
	// than one.
	Find(ctx context.Context, account jmap.ID, messageID string) (jmap.ID, error)
}

// Receipt is a read receipt to send.
type Receipt struct {
	EmailID    jmap.ID // that it is about
	IdentityID jmap.ID
	To         []string // whoever asked for it
	Automatic  bool     // nobody pressed a button for it

	// Raw is the message. Send it with an empty return address, so that nothing
	// comes back when it cannot be delivered.
	Raw []byte
}

// ErrReceiptSent means that the message already has a receipt.
var ErrReceiptSent = &jmap.Error{Type: "mdnAlreadySent"}

// notification is the MDN object of RFC 9007, section 2.
type notification struct {
	ForEmailID        *jmap.ID          `json:"forEmailId"`
	Subject           *string           `json:"subject"`
	TextBody          *string           `json:"textBody"`
	IncludeOriginal   bool              `json:"includeOriginalMessage"`
	ReportingUA       *string           `json:"reportingUA"`
	Disposition       *disposition      `json:"disposition"`
	Gateway           *string           `json:"mdnGateway"`
	OriginalRecipient *string           `json:"originalRecipient"`
	FinalRecipient    *string           `json:"finalRecipient"`
	OriginalMessageID *string           `json:"originalMessageId"`
	Error             []string          `json:"error"`
	Extension         map[string]string `json:"extensionFields"`
}

type disposition struct {
	Action  string `json:"actionMode"`
	Sending string `json:"sendingMode"`
	Type    string `json:"type"`
}

func (d *disposition) valid() bool {
	return d != nil && slices.Contains([]string{"manual-action", "automatic-action"}, d.Action) &&
		slices.Contains([]string{"mdn-sent-manually", "mdn-sent-automatically"}, d.Sending) &&
		slices.Contains([]string{"deleted", "dispatched", "displayed", "processed"}, d.Type)
}

func (m *server) registerReceipts(s *jmap.Server) {
	s.Handle(ReceiptCapability, "MDN/send", m.sendReceipts)
	s.Handle(ReceiptCapability, "MDN/parse", m.parseReceipts)
	s.Describe(ReceiptCapability, nil, func(jmap.Account) any { return struct{}{} })
}

// marks reports whether a change of an email sets the keyword for a receipt.
func marks(patch object) bool {
	if raw, ok := patch["keywords/$mdnsent"]; ok {
		return raw.Kind() == 't'
	}
	var all map[string]bool
	return json.Unmarshal(patch["keywords"], &all) == nil && all["$mdnsent"]
}

func (m *server) sendReceipts(ctx context.Context, c *jmap.Call) (any, error) {
	var in struct {
		AccountID  *jmap.ID                 `json:"accountId"`
		IdentityID jmap.ID                  `json:"identityId"`
		Send       map[jmap.ID]notification `json:"send"`
		Update     map[jmap.ID]object       `json:"onSuccessUpdateEmail"`
	}
	if err := c.Decode(&in); err != nil {
		return nil, err
	}
	a, err := start(c, in.AccountID, len(in.Send))
	if err != nil {
		return nil, err
	}
	bad := func(text string) error { return &jmap.Error{Type: "invalidArguments", Description: text} }
	identities, _, err := m.Identities.Get(ctx, a.ID, valid(c.Resolve(in.IdentityID)), nil)
	if err != nil {
		return nil, err
	}
	if len(identities) != 1 {
		return nil, bad("identityId does not exist")
	}
	for ref := range in.Send {
		if !marks(in.Update["#"+ref]) {
			return nil, bad("onSuccessUpdateEmail has to set the keyword $mdnsent for every receipt")
		}
	}
	for ref := range in.Update {
		if _, ok := in.Send[jmap.ID(strings.TrimPrefix(string(ref), "#"))]; !ok || ref[0] != '#' {
			return nil, bad("onSuccessUpdateEmail can only refer to receipts in this call")
		}
	}

	sent, refused := map[jmap.ID]any{}, map[jmap.ID]*jmap.Error{}
	update := map[jmap.ID]object{}
	left := m.budget()
	for _, ref := range sortedKeys(in.Send) {
		if err := ctx.Err(); err != nil && len(sent) == 0 {
			return nil, err // the client is gone
		}
		n := in.Send[ref]
		id, err := m.sendReceipt(ctx, c, a.ID, identities[0], &n, update, left)
		if err != nil {
			refused[ref] = refusal(c, err)
			continue
		}
		update[id] = in.Update["#"+ref]
		// Only what the client does not know yet.
		out := map[string]any{"finalRecipient": n.FinalRecipient, "originalMessageId": n.OriginalMessageID, "originalRecipient": n.OriginalRecipient}
		if was := in.Send[ref]; was.FinalRecipient != nil {
			delete(out, "finalRecipient")
		}
		if in.Send[ref].Subject == nil {
			out["subject"] = n.Subject
		}
		if in.Send[ref].TextBody == nil {
			out["textBody"] = n.TextBody
		}
		if !n.IncludeOriginal {
			out["includeOriginalMessage"] = false
		}
		sent[ref] = out
	}
	if len(update) > 0 {
		if err := c.Then("Email/set", map[string]any{"accountId": a.ID, "update": update}); err != nil {
			return nil, err
		}
	}
	return struct {
		AccountID jmap.ID `json:"accountId"`
		Sent      any     `json:"sent"`
		NotSent   any     `json:"notSent"`
	}{a.ID, orNullMap(sent), orNullMap(refused)}, nil
}

// sendReceipt completes and sends one receipt. It returns the email that it is
// about.
func (m *server) sendReceipt(ctx context.Context, c *jmap.Call, account jmap.ID, who Identity, n *notification, done map[jmap.ID]object, left *budget) (jmap.ID, error) {
	var bad []string
	wrong := func(name string, is bool) {
		if is {
			bad = append(bad, name)
		}
	}
	line := func(s *string) bool {
		return s == nil || *s != "" && len(*s) < 900 && printable(*s) && strings.TrimSpace(*s) == *s
	}
	wrong("forEmailId", n.ForEmailID == nil)
	wrong("disposition", !n.Disposition.valid())
	wrong("reportingUA", !line(n.ReportingUA))
	wrong("finalRecipient", !line(n.FinalRecipient))
	wrong("subject", n.Subject != nil && hasControl(*n.Subject))
	wrong("mdnGateway", n.Gateway != nil)
	wrong("originalRecipient", n.OriginalRecipient != nil)
	wrong("originalMessageId", n.OriginalMessageID != nil)
	wrong("error", n.Error != nil)
	taken := map[string]bool{}
	for name, value := range n.Extension {
		key := strings.ToLower(name)
		if !validFieldName(name) || len(name) > 70 || !line(&value) || taken[key] || slices.Contains(reportFields, key) {
			bad = append(bad, "extensionFields")
			break
		}
		taken[key] = true
	}
	if bad != nil {
		slices.Sort(bad)
		return "", jmap.Invalid("", bad...)
	}

	missing := func(text string) error { return &jmap.Error{Type: "notFound", Description: text} }
	id := c.Resolve(*n.ForEmailID)
	found, _, err := m.Emails.Get(ctx, account, valid(id), []string{"blobId", "id", "keywords"})
	if err != nil {
		return "", err
	}
	if len(found) != 1 {
		return "", missing("the email does not exist")
	}
	if _, again := done[id]; again || found[0].Keywords["$mdnsent"] {
		return "", ErrReceiptSent
	}
	raw, err := m.load(ctx, account, found[0].BlobID)
	if err != nil {
		return "", err
	}
	if err := left.spend(len(raw)); err != nil {
		return "", err
	}
	msg, err := Parse(raw)
	if err != nil {
		return "", missing("the email is not a message")
	}
	r := &Receipt{EmailID: id, IdentityID: who.ID, Automatic: n.Disposition.Sending == "mdn-sent-automatically"}
	value, _ := last(msg.Headers, "Disposition-Notification-To")
	for _, a := range parseAddresses(value) {
		if !validAddress(a.Email) || !printable(a.Email) && !m.extension("SMTPUTF8") {
			return "", missing("the address in Disposition-Notification-To is wrong")
		}
		if !slices.Contains(r.To, a.Email) {
			r.To = append(r.To, a.Email)
		}
	}
	if len(r.To) == 0 || len(r.To) > m.Limits.Recipients {
		return "", missing("the email does not ask for a receipt")
	}

	// Who it is from.
	address := ""
	if n.FinalRecipient != nil {
		_, given, typed := strings.Cut(*n.FinalRecipient, ";")
		if !typed {
			given = *n.FinalRecipient
		}
		address = strings.TrimSpace(given)
		if !validAddress(address) || !who.allows(address) {
			return "", ErrForbiddenFrom
		}
	} else if !strings.HasPrefix(who.Email, "*@") {
		address = who.Email
	} else {
		s := msg.Summary()
		for _, a := range slices.Concat(s.To, s.Cc) {
			if address == "" && validAddress(a.Email) && who.allows(a.Email) {
				address = a.Email
			}
		}
		if address == "" {
			return "", jmap.Invalid("the email does not say which address of the identity received it", "finalRecipient")
		}
	}
	if n.FinalRecipient == nil {
		n.FinalRecipient = new("rfc822; " + address)
	}
	if v, ok := last(msg.Headers, "Original-Recipient"); ok {
		if v = strings.TrimSpace(unfold(v)); v != "" && line(&v) {
			n.OriginalRecipient = &v
		}
	}
	if v, ok := last(msg.Headers, "Message-ID"); ok {
		if ids := parseMessageIDs(v); len(ids) == 1 && validAngle(ids[0]) && printable(ids[0]) {
			n.OriginalMessageID = new("<" + ids[0] + ">")
		}
	}
	if n.Subject == nil {
		n.Subject = new("Read receipt")
	}
	if n.TextBody == nil {
		n.TextBody = new("This is a receipt for your message. It does not mean that anyone read or understood it.")
	}
	if r.Raw, err = n.message(who, address, r.To, raw); err != nil {
		return "", err
	}
	if int64(len(r.Raw)) > m.Limits.Message {
		return "", &jmap.Error{Type: "tooLarge"}
	}
	return id, m.Receipts.Send(ctx, account, r)
}

// reportFields are the fields that a client cannot add itself.
var reportFields = []string{"reporting-ua", "mdn-gateway", "original-recipient", "final-recipient", "original-message-id", "disposition", "failure", "error", "warning"}

// message writes the receipt (RFC 8098, section 3).
func (n *notification) message(who Identity, address string, to []string, original []byte) ([]byte, error) {
	var report bytes.Buffer
	field := func(name string, value *string) {
		if value != nil {
			report.WriteString(name + ": " + *value + "\r\n")
		}
	}
	field("Reporting-UA", n.ReportingUA)
	field("Original-Recipient", n.OriginalRecipient)
	final := *n.FinalRecipient
	if !strings.Contains(final, ";") {
		final = "rfc822; " + final
	}
	field("Final-Recipient", &final)
	field("Original-Message-ID", n.OriginalMessageID)
	field("Disposition", new(n.Disposition.Action+"/"+n.Disposition.Sending+"; "+n.Disposition.Type))
	for _, name := range sortedKeys(n.Extension) {
		field(name, new(n.Extension[name]))
	}

	name := who.Name
	from, err := formatAddresses([]Address{{Name: &name, Email: address}})
	if err != nil {
		return nil, jmap.Invalid("", "identityId")
	}
	receivers := make([]Address, len(to))
	for i, a := range to {
		receivers[i].Email = a
	}
	list, err := formatAddresses(receivers)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	write := func(name, value string) { out.WriteString(name + ":" + value + "\r\n") }
	write("Date", " "+time.Now().UTC().Format(dateFormat))
	write("From", from)
	write("To", list)
	write("Subject", fold(" "+encodeText(*n.Subject)))
	domain := strings.ToLower(address[strings.LastIndexByte(address, '@')+1:])
	if !validDomain(domain) || !printable(domain) {
		domain = "localhost"
	}
	write("Message-ID", " <"+strings.ToLower(rand.Text())+"@"+domain+">")
	if n.OriginalMessageID != nil {
		write("In-Reply-To", " "+*n.OriginalMessageID)
		write("References", " "+*n.OriginalMessageID)
	}
	if n.Disposition.Sending == "mdn-sent-automatically" {
		write("Auto-Submitted", " auto-replied")
	}
	write("MIME-Version", " 1.0")
	root := &sentPart{kind: "multipart/report", multipart: true, params: map[string]string{"report-type": "disposition-notification"}, subParts: []*sentPart{
		{kind: "text/plain", isText: true, content: []byte(*n.TextBody)},
		{kind: "message/disposition-notification", content: report.Bytes()},
	}}
	if n.IncludeOriginal {
		root.subParts = append(root.subParts, &sentPart{kind: "message/rfc822", content: crlf(original)})
	}
	err = root.write(&out)
	return out.Bytes(), err
}

func (m *server) parseReceipts(ctx context.Context, c *jmap.Call) (any, error) {
	var in struct {
		AccountID *jmap.ID  `json:"accountId"`
		BlobIDs   []jmap.ID `json:"blobIds"`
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
	parsed := map[jmap.ID]jsontext.Value{}
	var bad, missing []jmap.ID
	seen := map[jmap.ID]bool{}
	left := m.budget()
	size := 0
	for _, id := range in.BlobIDs {
		if id = c.Resolve(id); seen[id] {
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
		var n *notification
		if err == nil {
			n = msg.receipt()
		}
		if n == nil {
			bad = append(bad, id)
			continue
		}
		if n.OriginalMessageID != nil {
			if ids := parseMessageIDs(*n.OriginalMessageID); len(ids) == 1 {
				of, err := m.Receipts.Find(ctx, a.ID, ids[0])
				if err != nil {
					return nil, err
				}
				if of != "" {
					n.ForEmailID = &of
				}
			}
		}
		b, err := json.Marshal(n, json.FormatNilSliceAsNull(true), json.FormatNilMapAsNull(true))
		if err != nil {
			return nil, err
		}
		if size += len(b); size > c.Left() {
			return nil, jmap.ErrRequestTooLarge
		}
		parsed[id] = b
	}
	return struct {
		AccountID   jmap.ID `json:"accountId"`
		Parsed      any     `json:"parsed"`
		NotParsable any     `json:"notParsable"`
		NotFound    any     `json:"notFound"`
	}{a.ID, orNullMap(parsed), orNull(bad), orNull(missing)}, nil
}

// receipt reads a receipt, or returns nil if the message is something else.
func (m *Message) receipt() *notification {
	if m.Body.Type != "multipart/report" || len(m.Body.SubParts) < 2 || m.Body.SubParts[1].Type != "message/disposition-notification" {
		return nil
	}
	p := parser{left: 100_000}
	fields, _ := p.fields(m.Body.SubParts[1].Content())
	n := &notification{IncludeOriginal: len(m.Body.SubParts) > 2 && strings.HasPrefix(m.Body.SubParts[2].Type, "message/")}
	for _, f := range fields {
		value := parseText(f.Value)
		switch strings.ToLower(f.Name) {
		case "reporting-ua":
			n.ReportingUA = &value
		case "mdn-gateway":
			n.Gateway = &value
		case "original-recipient":
			n.OriginalRecipient = &value
		case "final-recipient":
			n.FinalRecipient = &value
		case "original-message-id":
			n.OriginalMessageID = &value
		case "error":
			n.Error = append(n.Error, value)
		case "disposition":
			modes, kind, _ := strings.Cut(strings.ToLower(value), ";")
			action, sending, _ := strings.Cut(modes, "/")
			kind, _, _ = strings.Cut(kind, "/") // what follows are modifiers
			n.Disposition = &disposition{strings.TrimSpace(action), strings.TrimSpace(sending), strings.TrimSpace(kind)}
		default:
			if n.Extension == nil {
				n.Extension = map[string]string{}
			}
			n.Extension[f.Name] = value
		}
	}
	if !n.Disposition.valid() {
		return nil
	}
	if raw, ok := last(m.Headers, "Subject"); ok {
		n.Subject = new(parseText(raw))
	}
	if first := m.Body.SubParts[0]; strings.HasPrefix(first.Type, "text/") {
		n.TextBody = new(first.plain())
	} else if text := m.Text(); text != "" {
		n.TextBody = &text
	}
	return n
}
