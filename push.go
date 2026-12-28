package jmap

import (
	"context"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"
)

const vapidCapability = "urn:ietf:params:jmap:webpush-vapid"

// Push sends notifications to addresses that clients give (RFC 8620, section
// 7.2). A notification says which types changed, and never what changed.
//
// The library handles the subscriptions, and refuses addresses that are not on
// the public internet. The application calls [Server.Deliver] when something
// changes.
type Push struct {
	// Store keeps the subscriptions.
	Store Subscriptions

	// Key signs every message, so that a push service knows the sender
	// (RFC 9749). It must be a P-256 key, and stay the same. After a change
	// all clients have to subscribe again. It is optional, but the push
	// services of browsers often ask for it.
	Key *ecdsa.PrivateKey

	// Contact is a "mailto:" or "https:" address for the push service to
	// report problems to. Every push service that a client chooses sees it.
	Contact string

	// PerUser is how many subscriptions one user can have, default 20. It is
	// also how many a user can create in an hour, counted per process.
	PerUser int

	// MaxAge is the longest time until a client has to renew its
	// subscription. The default is 30 days, and the minimum 48 hours.
	MaxAge time.Duration

	// Client sends the messages, or nil for one that only connects to public
	// addresses, takes at most 10 seconds and follows no redirect. A client of
	// your own has to do all of that itself, because every user chooses an
	// address. Start from [NewPushClient] to change only one thing.
	Client *http.Client

	public string

	mu      sync.Mutex
	created map[string][]time.Time
}

// Subscription is an address that wants to hear about changes. The URL and the
// keys are secrets.
type Subscription struct {
	ID         ID
	User       string // User.Name
	Credential string // User.Credential
	Device     string
	URL        string
	P256dh     []byte // the public key of the client, or nil for no encryption
	Auth       []byte
	Types      []string // nil means all
	Expires    time.Time
	Code       string // proves that the client receives messages
	Verified   bool
	ServerKey  string // the public key at the time, or empty
}

// Subscriptions stores the push subscriptions.
//
// Delete the subscriptions of a credential when it ends or is withdrawn. When
// one is deleted, erase its URL and keys for good.
type Subscriptions interface {
	// List returns all subscriptions of a user, with any credential.
	List(ctx context.Context, user string) ([]Subscription, error)
	// Add stores a new subscription.
	Add(ctx context.Context, s Subscription) error
	// Replace stores a new version of a subscription. If it was deleted in
	// the meantime, return [ErrNotFound] and leave it deleted.
	Replace(ctx context.Context, s Subscription) error
	// Delete removes a subscription. One that does not exist is no error.
	Delete(ctx context.Context, user string, id ID) error
}

func (p *Push) start(s *Server) {
	if p.Store == nil {
		panic("jmap: Push.Store is not set")
	}
	if p.PerUser <= 0 {
		p.PerUser = 20
	}
	if p.MaxAge == 0 {
		p.MaxAge = 30 * 24 * time.Hour
	}
	if p.MaxAge < 48*time.Hour {
		panic("jmap: Push.MaxAge must be at least 48 hours")
	}
	if p.Key != nil {
		if p.Key.Curve != elliptic.P256() {
			panic("jmap: Push.Key must be a P-256 key")
		}
		b, err := p.Key.PublicKey.Bytes()
		if err != nil {
			panic("jmap: Push.Key is not valid: " + err.Error())
		}
		p.public = base64.RawURLEncoding.EncodeToString(b)
		s.caps[vapidCapability] = capability{server: map[string]string{"applicationServerKey": p.public}}
	}
	if p.Client == nil {
		p.Client = NewPushClient()
	}
	p.created = map[string][]time.Time{}
	h := &pushMethods{p: p, kind: describe(reflect.TypeFor[pushObject]())}
	s.methods["PushSubscription/get"] = method{CoreCapability, h.get}
	s.methods["PushSubscription/set"] = method{CoreCapability, h.set}
}

// Deliver tells one subscription that these accounts changed. Call it once for
// each change and subscription, from one process, and after the change is
// stored. Combine changes that come shortly after each other.
//
// The user must be the owner of the subscription with their current accounts.
// Check first that the credential is still valid. Nothing is sent to an address
// that is not verified yet.
//
// A failure is a [*PushError]. Delete the subscription if it is Gone, and
// otherwise try again later. Wait longer each time, because a push service that
// answers 429 wants fewer messages.
func (s *Server) Deliver(ctx context.Context, u User, sub Subscription, accounts ...ID) error {
	if ok, err := s.deliverable(u, &sub); !ok {
		return err
	}
	var want map[string]bool
	if sub.Types != nil {
		want = map[string]bool{}
		for _, t := range sub.Types {
			want[t] = true
		}
	}
	u.Accounts = slices.DeleteFunc(slices.Clone(u.Accounts), func(a Account) bool { return !slices.Contains(accounts, a.ID) })
	current, err := s.states(ctx, u, want)
	if err != nil {
		return err
	}
	// One message per account always fits.
	for _, id := range sortedKeys(current) {
		if len(current[id]) == 0 {
			continue
		}
		if err := s.Push.post(ctx, &sub, stateChange{Type: "StateChange", Changed: states{id: current[id]}}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) deliverable(u User, sub *Subscription) (bool, error) {
	s.start()
	if s.Push == nil {
		return false, errors.New("jmap: Server.Push is not set")
	}
	if sub.User != u.Name || sub.Credential != u.Credential {
		return false, errors.New("jmap: the subscription belongs to someone else or to another credential")
	}
	if !s.Push.usable(sub) {
		return false, &PushError{Err: errExpired}
	}
	return sub.Verified, nil
}

// DeliverMessage sends a message to one subscription, if it wants this type. The
// rules are those of [Server.Deliver].
func (s *Server) DeliverMessage(ctx context.Context, u User, sub Subscription, m Message) error {
	if ok, err := s.deliverable(u, &sub); !ok {
		return err
	}
	if sub.Types != nil && !slices.Contains(sub.Types, m.Type) || !slices.ContainsFunc(u.Accounts, func(a Account) bool { return a.ID == m.Account }) {
		return nil
	}
	return s.Push.post(ctx, &sub, m.Data)
}

func (p *Push) usable(s *Subscription) bool {
	return time.Now().Before(s.Expires) && s.ServerKey == p.public
}

// allow limits how often a user can make the server call a new address.
func (p *Push) allow(user string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	hourAgo := time.Now().Add(-time.Hour)
	for name, times := range p.created {
		times = slices.DeleteFunc(times, hourAgo.After)
		if len(times) == 0 {
			delete(p.created, name)
		} else {
			p.created[name] = times
		}
	}
	if len(p.created[user]) >= p.PerUser {
		return false
	}
	p.created[user] = append(p.created[user], time.Now())
	return true
}

// load returns the usable subscriptions of a user and deletes the others.
func (p *Push) load(ctx context.Context, user string) ([]Subscription, error) {
	all, err := p.Store.List(ctx, user)
	if err != nil {
		return nil, err
	}
	var out []Subscription
	for _, s := range all {
		if s.User != user {
			return nil, fmt.Errorf("the store returned a subscription of another user")
		}
		if p.usable(&s) {
			out = append(out, s)
		} else if err := p.Store.Delete(ctx, user, s.ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// pushObject is a subscription as clients see it.
type pushObject struct {
	ID      ID        `json:"id" jmap:"server"`
	Device  string    `json:"deviceClientId" jmap:"immutable"`
	URL     string    `json:"url" jmap:"immutable"`
	Keys    *pushKeys `json:"keys" jmap:"immutable"`
	Code    *string   `json:"verificationCode"`
	Expires *UTCDate  `json:"expires"`
	Types   *[]string `json:"types"`
}

type pushKeys struct {
	P256dh string `json:"p256dh"`
	Auth   string `json:"auth"`
}

// toObject copies everything, so that a change to the result does not reach s.
func toObject(s *Subscription) pushObject {
	o := pushObject{ID: s.ID, Device: s.Device, URL: s.URL, Expires: &UTCDate{s.Expires}}
	if s.P256dh != nil {
		enc := base64.RawURLEncoding
		o.Keys = &pushKeys{enc.EncodeToString(s.P256dh), enc.EncodeToString(s.Auth)}
	}
	if s.Verified {
		o.Code = new(s.Code)
	}
	if s.Types != nil {
		o.Types = new(slices.Clone(s.Types))
	}
	return o
}

type pushMethods struct {
	kind
	p *Push
}

func (h *pushMethods) get(ctx context.Context, c *Call) (any, error) {
	var in struct {
		IDs        []ID     `json:"ids"`
		Properties []string `json:"properties"`
	}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	for _, name := range in.Properties {
		if name == "url" || name == "keys" {
			return nil, ErrForbidden
		}
		if _, ok := h.props[name]; !ok {
			return nil, badArguments(fmt.Sprintf("unknown property %q", name))
		}
	}
	if len(in.IDs) > c.server.limits.ObjectsInGet {
		return nil, ErrRequestTooLarge
	}
	subs, err := h.p.load(ctx, c.user.Name)
	if err != nil {
		return nil, err
	}
	missing := map[ID]bool{}
	for _, id := range in.IDs {
		if ref, ok := strings.CutPrefix(string(id), "#"); ok {
			if made, ok := c.created[ID(ref)]; ok {
				id = made
			}
		}
		missing[id] = true
	}
	list := []object{}
	for i := range subs {
		if subs[i].Credential != c.user.Credential || in.IDs != nil && !missing[subs[i].ID] {
			continue
		}
		delete(missing, subs[i].ID)
		o, err := encode(toObject(&subs[i]))
		if err != nil {
			return nil, err
		}
		for name := range o {
			if name == "url" || name == "keys" || name != "id" && in.Properties != nil && !slices.Contains(in.Properties, name) {
				delete(o, name)
			}
		}
		list = append(list, o)
	}
	return struct {
		List     []object `json:"list"`
		NotFound []ID     `json:"notFound"`
	}{list, sortedKeys(missing)}, nil
}

func (h *pushMethods) set(ctx context.Context, c *Call) (any, error) {
	var in struct {
		Create  map[ID]object `json:"create"`
		Update  map[ID]object `json:"update"`
		Destroy []ID          `json:"destroy"`
	}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	args := setArguments{Create: in.Create, Update: in.Update, Destroy: in.Destroy}
	if err := args.check(c.server.limits.ObjectsInSet); err != nil {
		return nil, err
	}
	o := &objects[pushObject]{kind: h.kind, separate: true}
	s := &setter[pushObject]{ctx: ctx, o: o, c: c, tx: &pushTx{ctx, h.p, c.user}, created: map[ID]ID{}}
	if err := s.run(&args); err != nil {
		return nil, err
	}
	for k, id := range s.created {
		c.created[k] = id
	}
	return withNulls(struct {
		Created      map[ID]object  `json:"created"`
		Updated      map[ID]*object `json:"updated"`
		Destroyed    []ID           `json:"destroyed"`
		NotCreated   map[ID]*Error  `json:"notCreated"`
		NotUpdated   map[ID]*Error  `json:"notUpdated"`
		NotDestroyed map[ID]*Error  `json:"notDestroyed"`
	}{s.out.Created, s.out.Updated, s.out.Destroyed, s.out.NotCreated, s.out.NotUpdated, s.out.NotDestroyed})
}

// pushTx applies the changes of one user with one credential.
type pushTx struct {
	ctx  context.Context
	p    *Push
	user User
}

func (t *pushTx) State() (State, error) { return "", nil } // subscriptions have none

func (t *pushTx) find(id ID) (*Subscription, error) {
	subs, err := t.p.load(t.ctx, t.user.Name)
	if err != nil {
		return nil, err
	}
	for i := range subs {
		if subs[i].ID == id && subs[i].Credential == t.user.Credential {
			return &subs[i], nil
		}
	}
	return nil, ErrNotFound
}

// expiry applies the limits to the time that a client asks for.
func (t *pushTx) expiry(v *pushObject) (time.Time, error) {
	now := time.Now()
	last := now.Add(t.p.MaxAge).UTC().Truncate(time.Second)
	if v.Expires == nil || v.Expires.After(last) {
		v.Expires = &UTCDate{last}
	}
	if !v.Expires.After(now) {
		return time.Time{}, Invalid("the time has passed", "expires")
	}
	return v.Expires.Time, nil
}

func checkTypes(v *pushObject) error {
	if v.Types == nil {
		return nil
	}
	size := 0
	for _, t := range *v.Types {
		size += len(t)
	}
	if len(*v.Types) > 100 || size > 5000 {
		return Invalid("too many types", "types")
	}
	return nil
}

func (t *pushTx) Create(v *pushObject) error {
	s := Subscription{User: t.user.Name, Credential: t.user.Credential, Device: v.Device, URL: v.URL, ServerKey: t.p.public}
	if v.Device == "" || len(v.Device) > 255 {
		return Invalid("a device ID of 1 to 255 bytes is required", "deviceClientId")
	}
	if _, err := parsePushURL(v.URL); err != nil {
		return Invalid(err.Error(), "url")
	}
	if v.Code != nil {
		return Invalid("the server chooses the code", "verificationCode")
	}
	if v.Keys != nil {
		var err1, err2 error
		enc := base64.RawURLEncoding
		s.P256dh, err1 = enc.DecodeString(strings.TrimRight(v.Keys.P256dh, "="))
		s.Auth, err2 = enc.DecodeString(strings.TrimRight(v.Keys.Auth, "="))
		if err1 != nil || err2 != nil || len(s.Auth) != 16 {
			return Invalid("the keys are not valid", "keys")
		}
		if _, err := ecdh.P256().NewPublicKey(s.P256dh); err != nil {
			return Invalid("the keys are not valid", "keys")
		}
	}
	if err := checkTypes(v); err != nil {
		return err
	}
	if v.Types != nil {
		s.Types = *v.Types
	}
	var err error
	if s.Expires, err = t.expiry(v); err != nil {
		return err
	}
	subs, err := t.p.load(t.ctx, t.user.Name)
	if err != nil {
		return err
	}
	if len(subs) >= t.p.PerUser {
		return ErrOverQuota
	}
	if !t.p.allow(t.user.Name) {
		return &Error{Type: "rateLimit"}
	}
	random := make([]byte, 48)
	rand.Read(random)
	s.ID, s.Code = ID("P"+hex.EncodeToString(random[:16])), hex.EncodeToString(random[16:])
	// Add it first, because the client may answer before this request ends.
	if err := t.p.Store.Add(t.ctx, s); err != nil {
		return err
	}
	err = t.p.post(t.ctx, &s, struct {
		Type string `json:"@type"`
		ID   ID     `json:"pushSubscriptionId"`
		Code string `json:"verificationCode"`
	}{"PushVerification", s.ID, s.Code})
	if err != nil {
		// Without the code the client can never use it. The reason stays
		// vague, so that nobody can explore a network with it.
		if err := t.p.Store.Delete(context.WithoutCancel(t.ctx), s.User, s.ID); err != nil {
			return err
		}
		return Invalid("the push address does not accept messages", "url")
	}
	v.ID = s.ID
	return nil
}

func (t *pushTx) Update(id ID, change func(*pushObject) error) error {
	s, err := t.find(id)
	if err != nil {
		return err
	}
	v := toObject(s)
	if err := change(&v); err != nil {
		return err
	}
	switch {
	case v.Code == nil && !s.Verified:
	case v.Code != nil && subtle.ConstantTimeCompare([]byte(*v.Code), []byte(s.Code)) == 1:
		s.Verified = true
	default:
		return Invalid("the code is wrong", "verificationCode")
	}
	if err := checkTypes(&v); err != nil {
		return err
	}
	s.Types = nil
	if v.Types != nil {
		s.Types = *v.Types
	}
	if s.Expires, err = t.expiry(&v); err != nil {
		return err
	}
	return t.p.Store.Replace(t.ctx, *s)
}

func (t *pushTx) Destroy(id ID) error {
	if _, err := t.find(id); err != nil {
		return err
	}
	return t.p.Store.Delete(t.ctx, t.user.Name, id)
}
