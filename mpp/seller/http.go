package seller

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/felixge/httpsnoop"
	"github.com/inflowpayai/inflow-go/mpp"
)

type Route struct {
	Realm     string
	SecretKey string
	Offers    []Offer
	// Zero selects five minutes. The signing key is separate from the platform API key.
	Lifetime time.Duration
	Opaque   *string
	// Header selects the payment credential field; empty means Authorization.
	Header string
	// CanOffer selects advertised offers; it does not revoke issued credentials.
	CanOffer func(*http.Request, Offer) (bool, error)
	// PreviousSecretKey optionally verifies outstanding challenges. Only SecretKey signs.
	PreviousSecretKey string
}

// Protect validates and broadcasts payment before running next. It does not
// buffer the handler response or undo payment when the handler fails.
// Paid responses carry an unqualified private Cache-Control directive.
func (c *Client) Protect(route Route, next http.Handler) (http.Handler, error) {
	return c.protect(route, next, nil)
}

func (c *Client) protect(route Route, next http.Handler, digest *string) (http.Handler, error) {
	if route.Realm == "" || route.SecretKey == "" || len(route.Offers) == 0 || route.Lifetime < 0 || next == nil {
		return nil, errors.New("MPP route requires realm, secret key, offers, handler, and non-negative lifetime")
	}
	if route.Lifetime == 0 {
		route.Lifetime = 5 * time.Minute
	}
	if route.Header == "" {
		route.Header = "Authorization"
	}
	if _, err := mpp.RenderChallenge(mpp.Challenge{ID: "id", Realm: "validation", Method: "inflow", Intent: "charge", Request: "e30", Header: &route.Header}); err != nil {
		return nil, err
	}
	// Capture values, not caller-owned request pointers or nested method details.
	raw, _ := json.Marshal(route.Offers)
	var offers []Offer
	_ = json.Unmarshal(raw, &offers)
	route.Offers = offers
	if route.Opaque != nil {
		value := *route.Opaque
		route.Opaque = &value
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { c.serve(w, r, route, next, digest) }), nil
}

func (c *Client) serve(w http.ResponseWriter, r *http.Request, route Route, next http.Handler, digest *string) {
	prepared := make([]PreparedOffer, len(route.Offers))
	for i, offer := range route.Offers {
		var err error
		prepared[i], err = c.Prepare(r.Context(), offer)
		if err != nil {
			http.Error(w, "Payment configuration unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	credential, err := paymentCredential(r.Header.Values(route.Header))
	if err == nil && credential != nil {
		for _, offer := range prepared {
			if !reflect.DeepEqual(credential.Challenge.Digest, digest) || !matches(route, offer, *credential) {
				continue
			}
			receipt, err := c.Verify(r.Context(), *credential)
			if err != nil {
				var failure *Error
				var problem struct{ Status int }
				if errors.As(err, &failure) && json.Unmarshal(failure.Problem, &problem) == nil && problem.Status >= 400 && problem.Status <= 599 {
					// A pending settlement is not a request to buy again; preserve the platform's problem.
					w.Header().Set("Cache-Control", "no-store")
					w.Header().Set("Content-Type", "application/problem+json")
					w.WriteHeader(problem.Status)
					_, _ = w.Write(failure.Problem)
					return
				}
				w.Header().Set("Cache-Control", "no-store")
				http.Error(w, "Payment processing unavailable", http.StatusBadGateway)
				return
			}
			encoded, _ := mpp.EncodeReceipt(receipt)
			w.Header().Set("Payment-Receipt", encoded)
			servePrivate(w, r, next)
			return
		}
	}
	var headers []string
	for i, offer := range route.Offers {
		if route.CanOffer != nil {
			// Give the hook its own values so it cannot alter the protected price.
			raw, _ := json.Marshal(offer)
			var copy Offer
			_ = json.Unmarshal(raw, &copy)
			allowed, err := route.CanOffer(r, copy)
			if err != nil {
				http.Error(w, "Payment offer unavailable", http.StatusInternalServerError)
				return
			}
			if !allowed {
				continue
			}
		}
		expires := time.Now().UTC().Add(route.Lifetime).Format(time.RFC3339Nano)
		challenge := mpp.Challenge{Realm: route.Realm, Method: prepared[i].Method, Intent: prepared[i].Intent, Request: prepared[i].Request, Expires: &expires, Opaque: route.Opaque, Digest: digest}
		if !strings.EqualFold(route.Header, "Authorization") {
			challenge.Header = &route.Header
		}
		challenge.ID = challengeID(challenge, route.SecretKey)
		header, err := mpp.RenderChallenge(challenge)
		if err != nil {
			http.Error(w, "Payment offer unavailable", http.StatusInternalServerError)
			return
		}
		headers = append(headers, header)
	}
	if len(headers) == 0 {
		http.Error(w, "No payment offers available", http.StatusServiceUnavailable)
		return
	}
	for _, header := range headers {
		w.Header().Add("WWW-Authenticate", header)
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, "Payment required", http.StatusPaymentRequired)
}

func servePrivate(w http.ResponseWriter, r *http.Request, next http.Handler) {
	// Apply after the handler chooses its headers, but before any operation can
	// send them. Preserve streaming and the underlying writer's optional interfaces.
	apply := func() {
		value := strings.Join(w.Header().Values("Cache-Control"), ", ")
		if privateCacheControl(value) {
			return
		}
		if value == "" {
			w.Header().Set("Cache-Control", "private")
		} else {
			w.Header().Set("Cache-Control", value+", private")
		}
	}
	wrapped := httpsnoop.Wrap(w, httpsnoop.Hooks{
		WriteHeader: func(write httpsnoop.WriteHeaderFunc) httpsnoop.WriteHeaderFunc {
			return func(code int) { apply(); write(code) }
		},
		Write: func(write httpsnoop.WriteFunc) httpsnoop.WriteFunc {
			return func(data []byte) (int, error) { apply(); return write(data) }
		},
		Flush: func(flush httpsnoop.FlushFunc) httpsnoop.FlushFunc {
			return func() { apply(); flush() }
		},
		ReadFrom: func(read httpsnoop.ReadFromFunc) httpsnoop.ReadFromFunc {
			return func(source io.Reader) (int64, error) { apply(); return read(source) }
		},
	})
	// Also cover empty responses and headers retained by an outer panic handler.
	defer apply()
	next.ServeHTTP(wrapped, r)
}

// A field named private inside a quoted directive does not protect the response body.
func privateCacheControl(value string) bool {
	quoted, escaped, start := false, false, 0
	for i := 0; i < len(value); i++ {
		if escaped {
			escaped = false
			continue
		}
		if quoted && value[i] == '\\' {
			escaped = true
			continue
		}
		if value[i] == '"' {
			quoted = !quoted
		}
		if value[i] == ',' && !quoted {
			if strings.EqualFold(strings.TrimSpace(value[start:i]), "private") {
				return true
			}
			start = i + 1
		}
	}
	return !quoted && strings.EqualFold(strings.TrimSpace(value[start:]), "private")
}

func paymentCredential(headers []string) (*mpp.Credential, error) {
	var result *mpp.Credential
	for _, header := range headers {
		for _, part := range strings.Split(header, ",") {
			fields := strings.Fields(part)
			if len(fields) == 0 || !strings.EqualFold(fields[0], "Payment") {
				continue
			}
			if len(fields) != 2 || result != nil {
				return nil, errors.New("invalid Payment authorization")
			}
			value, err := mpp.DecodeCredential(fields[1])
			if err != nil {
				return nil, err
			}
			result = &value
		}
	}
	return result, nil
}

func matches(route Route, offer PreparedOffer, credential mpp.Credential) bool {
	c := credential.Challenge
	header := route.Header
	if header == "" {
		header = "Authorization"
	}
	if !strings.EqualFold(c.CredentialHeader(), header) {
		return false
	}
	if c.Method != offer.Method || c.Intent != offer.Intent || c.Realm != route.Realm || !reflect.DeepEqual(c.Opaque, route.Opaque) || c.Expires == nil {
		return false
	}
	expires, err := time.Parse(time.RFC3339Nano, *c.Expires)
	if err != nil || !time.Now().Before(expires) {
		return false
	}
	active := hmac.Equal([]byte(c.ID), []byte(challengeID(c, route.SecretKey)))
	previous := route.PreviousSecretKey != "" && hmac.Equal([]byte(c.ID), []byte(challengeID(c, route.PreviousSecretKey)))
	if !active && !previous {
		return false
	}
	actual, err := requestObject(c.Request)
	if err != nil {
		return false
	}
	expected, err := requestObject(offer.Request)
	if err != nil {
		return false
	}
	return reflect.DeepEqual(actual, expected)
}

func challengeID(c mpp.Challenge, secret string) string {
	value := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	// Preserve encoded request and opaque bytes. Only an alternate header adds
	// a binding slot, immediately before opaque, as in upstream MPP.
	parts := []string{c.Realm, c.Method, c.Intent, c.Request, value(c.Expires), value(c.Digest)}
	if c.CredentialHeader() != "Authorization" {
		parts = append(parts, c.CredentialHeader())
	}
	input := strings.Join(append(parts, value(c.Opaque)), "|")
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(input))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
