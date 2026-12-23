package jmap

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// maxPayload is the largest message that every push service accepts, before
// encryption (RFC 8291, section 4).
const maxPayload = 3993

// encryptPush encrypts a message for one subscription (RFC 8291).
func encryptPush(message, p256dh, auth []byte) ([]byte, error) {
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	rand.Read(salt)
	return sealPush(message, p256dh, auth, key, salt)
}

func sealPush(message, p256dh, auth []byte, key *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	if len(message) > maxPayload {
		return nil, errors.New("the push message is too large")
	}
	client, err := ecdh.P256().NewPublicKey(p256dh)
	if err != nil {
		return nil, err
	}
	secret, err := key.ECDH(client)
	if err != nil {
		return nil, err
	}
	public := key.PublicKey().Bytes()
	ikm, err := hkdf.Key(sha256.New, secret, auth, "WebPush: info\x00"+string(p256dh)+string(public), 32)
	if err != nil {
		return nil, err
	}
	cek, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	out := bytes.Clone(salt)
	out = binary.BigEndian.AppendUint32(out, 4096)
	out = append(out, byte(len(public)))
	out = append(out, public...)
	return gcm.Seal(out, nonce, append(bytes.Clone(message), 2), nil), nil
}

// vapid returns the header that proves who sends the push (RFC 8292).
func vapid(key *ecdsa.PrivateKey, public, contact string, target *url.URL, now time.Time) (string, error) {
	host := strings.ToLower(target.Host)
	claims := struct {
		Audience string `json:"aud"`
		Expires  int64  `json:"exp"`
		Subject  string `json:"sub,omitzero"`
	}{"https://" + strings.TrimSuffix(host, ":443"), now.Add(12 * time.Hour).Unix(), contact}
	body, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding
	token := enc.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`)) + "." + enc.EncodeToString(body)
	hash := sha256.Sum256([]byte(token))
	r, s, err := ecdsa.Sign(rand.Reader, key, hash[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return "vapid t=" + token + "." + enc.EncodeToString(sig) + ", k=" + public, nil
}

var errPrivateAddress = errors.New("the address is not on the public internet")

// notPublic lists what looks global but is not.
var notPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), // shared by providers, and used by VPNs
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001::/23"), // includes Teredo
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"), // can hide an IPv4 address
	netip.MustParsePrefix("3fff::/20"),
}

var publicIPv6 = netip.MustParsePrefix("2000::/3")

func isPublic(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Zone() != "" || ip.Is6() && !publicIPv6.Contains(ip) {
		return false
	}
	for _, p := range notPublic {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

// newPushClient returns a client that only connects to public addresses. It
// checks the address of the connection itself, after the name is resolved, so
// changing the DNS in between does not help.
func newPushClient() *http.Client {
	dialer := &net.Dialer{
		Timeout: 5 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			a, err := netip.ParseAddrPort(address)
			if err != nil || !isPublic(a.Addr()) {
				return errPrivateAddress
			}
			return nil
		},
	}
	return &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			Proxy:                  nil, // a proxy would connect in our place, without the check
			DialContext:            dialer.DialContext,
			ForceAttemptHTTP2:      true,
			TLSHandshakeTimeout:    5 * time.Second,
			ResponseHeaderTimeout:  5 * time.Second,
			MaxResponseHeaderBytes: 16 << 10,
			MaxIdleConns:           50,
			IdleConnTimeout:        time.Minute,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// PushError is a push that did not arrive.
type PushError struct {
	// Status is the answer of the push service, or 0 if there was none.
	Status int
	// RetryAfter is how long the push service asks to wait, or 0.
	RetryAfter time.Duration
	// Err is why there was no answer, or nil if there was one.
	Err error
}

func (e *PushError) Error() string {
	if e.Err != nil {
		return "jmap: push failed: " + e.Err.Error()
	}
	return fmt.Sprintf("jmap: push failed with status %d", e.Status)
}

func (e *PushError) Unwrap() error { return e.Err }

// Gone reports that the subscription is useless and should be deleted.
func (e *PushError) Gone() bool {
	return e.Status == http.StatusNotFound || e.Status == http.StatusGone || errors.Is(e.Err, errExpired)
}

var errExpired = errors.New("the subscription has expired")

// post sends one message.
func (p *Push) post(ctx context.Context, sub *Subscription, message any) error {
	body, err := json.Marshal(message, json.Deterministic(true))
	if err != nil {
		return err
	}
	target, err := parsePushURL(sub.URL)
	if err != nil {
		return &PushError{Err: err}
	}
	if sub.P256dh != nil {
		if body, err = encryptPush(body, sub.P256dh, sub.Auth); err != nil {
			return &PushError{Err: err}
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), bytes.NewReader(body))
	if err != nil {
		return &PushError{Err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("TTL", "86400")
	req.Header.Set("User-Agent", "jmap")
	if sub.P256dh != nil {
		req.Header.Set("Content-Encoding", "aes128gcm")
	}
	if p.Key != nil {
		auth, err := vapid(p.Key, p.public, p.Contact, target, time.Now())
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", auth)
	}
	res, err := p.client.Do(req)
	if err != nil {
		if e, ok := errors.AsType[*url.Error](err); ok {
			err = e.Err // the URL is a secret, so keep it out of the log
		}
		return &PushError{Err: err}
	}
	res.Body.Close()
	if res.StatusCode/100 == 2 {
		return nil
	}
	e := &PushError{Status: res.StatusCode}
	if n, err := strconv.ParseUint(res.Header.Get("Retry-After"), 10, 24); err == nil {
		e.RetryAfter = time.Duration(n) * time.Second
	}
	return e
}

func parsePushURL(s string) (*url.URL, error) {
	u, err := url.Parse(s)
	if err != nil || !strings.HasPrefix(s, "https://") || u.Hostname() == "" || u.User != nil || u.Fragment != "" || len(s) > 2000 {
		return nil, errors.New("the push address must be an https URL without a name and password")
	}
	return u, nil
}
