package buyer

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/inflowpayai/inflow-go/mpp"
)

var (
	ErrAuthorizationConflict = errors.New("MPP payment credential header conflicts with existing request authentication")
	ErrBodyNotReplayable     = errors.New("MPP payment requires a replayable request body; provide Request.GetBody")
)

// Do sends a resource request and, on 402, reviews the first eligible challenge in
// server order. If approved, it sends one paid retry. It never follows redirects or starts a
// second payment for a rejected retry. The caller closes the returned response body.
func (c *Client) Do(request *http.Request, options PaymentOptions) (*http.Response, error) {
	if request == nil {
		return nil, errors.New("MPP resource request is required")
	}
	initial := request.Clone(request.Context())
	response, err := c.resource.Do(singleAttempt(initial))
	if err != nil || response.StatusCode != http.StatusPaymentRequired {
		return response, err
	}
	// Closing without draining avoids waiting for an unbounded challenge body.
	if c.onChallenge == nil {
		response.Body.Close()
	} else {
		defer func() {
			if response != nil {
				response.Body.Close()
			}
		}()
	}
	challenges, err := mpp.ParseChallenges(response.Header.Values("WWW-Authenticate"))
	if err != nil {
		return nil, err
	}
	var selected *mpp.Challenge
	conflict := false
	for _, challenge := range challenges {
		if c.methods != nil {
			check := c.methods[methodKey{challenge.Method, challenge.Intent}]
			if check == nil || check(challenge) != nil {
				continue
			}
		}
		if challenge.Method == mpp.MethodCard {
			// Match Node's CARD canHandleChallenge predicate before selecting an offer.
			if _, err := mpp.DecodeCardRequest(challenge.Request); err != nil {
				continue
			}
		}
		err := validate(challenge, options)
		var paymentError *Error
		if errors.As(err, &paymentError) && paymentError.Code == Unsupported {
			continue
		}
		if err != nil {
			return nil, err
		}
		if occupiedCredentialHeader(request, challenge.CredentialHeader()) {
			conflict = true
			continue
		}
		selected = &challenge
		break
	}
	if selected == nil {
		if conflict {
			return nil, ErrAuthorizationConflict
		}
		return nil, &Error{Code: Unsupported}
	}
	var expires time.Time
	if selected.Expires != nil && *selected.Expires != "" {
		expires, err = time.Parse(time.RFC3339Nano, *selected.Expires)
		if err != nil {
			return nil, &mpp.CodecError{Artifact: "challenge", Reason: "invalid expiration timestamp"}
		}
		if time.Now().After(expires) {
			return nil, &Error{Code: Expired}
		}
	}
	// Prove the request can be replayed before obtaining a credential; payment must
	// not start only to fail locally because its request body has already been consumed.
	retry := request.Clone(request.Context())
	closeReplay := false
	if request.Body != nil && request.Body != http.NoBody {
		if request.GetBody == nil {
			return nil, ErrBodyNotReplayable
		}
		retry.Body, err = request.GetBody()
		if err != nil {
			return nil, err
		}
		if retry.Body == nil {
			return nil, ErrBodyNotReplayable
		}
		closeReplay = true
		defer func() {
			if closeReplay {
				retry.Body.Close()
			}
		}()
	}
	if c.onChallenge != nil {
		if err := request.Context().Err(); err != nil {
			return nil, err
		}
		approved, err := c.onChallenge(request.Context(), copyChallenge(*selected))
		if err != nil {
			return nil, err
		}
		if !approved {
			unpaid := response
			response = nil
			return unpaid, nil
		}
		response.Body.Close()
		response = nil
	}
	if err := request.Context().Err(); err != nil {
		return nil, err
	}
	if !expires.IsZero() && !time.Now().Before(expires) {
		return nil, &Error{Code: Expired}
	}
	payment, err := c.Prepare(request.Context(), *selected, options)
	if err != nil {
		return nil, err
	}
	encoded, err := payment.wait(request.Context())
	if err != nil {
		return nil, err
	}
	if retry.Header == nil {
		retry.Header = make(http.Header)
	}
	for name := range retry.Header {
		if strings.EqualFold(name, selected.CredentialHeader()) || strings.EqualFold(name, "Payment-Signature") ||
			strings.EqualFold(name, "Payment-Required") || strings.EqualFold(name, "Payment-Response") {
			delete(retry.Header, name)
		}
	}
	retry.Header.Set(selected.CredentialHeader(), "Payment "+encoded)
	closeReplay = false
	return c.resource.Do(singleAttempt(retry))
}

func copyChallenge(c mpp.Challenge) mpp.Challenge {
	for _, field := range []**string{&c.Expires, &c.Description, &c.Digest, &c.Opaque, &c.Header} {
		if *field != nil {
			*field = new(**field)
		}
	}
	return c
}

func occupiedCredentialHeader(request *http.Request, header string) bool {
	if strings.EqualFold(header, "Authorization") && request.URL.User != nil {
		return true
	}
	for name, values := range request.Header {
		if strings.EqualFold(name, header) {
			for _, value := range values {
				if strings.TrimSpace(value) != "" {
					return true
				}
			}
		}
	}
	return false
}

func singleAttempt(request *http.Request) *http.Request {
	// net/http may replay requests on a reused connection. A paid GET is not a
	// safe ordinary read: leave replay decisions with the owning payment flow.
	request.GetBody = nil
	if request.Body == nil || request.Body == http.NoBody {
		request.Body = io.NopCloser(strings.NewReader(""))
	}
	return request
}
