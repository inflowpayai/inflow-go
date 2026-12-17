package buyer

import (
	"context"
	"errors"
	"strings"

	"github.com/inflowpayai/inflow-go/internal/mppwire"
	"github.com/inflowpayai/inflow-go/mpp"
	foundationclient "github.com/tempoxyz/mpp-go/pkg/client"
	foundation "github.com/tempoxyz/mpp-go/pkg/mpp"
)

// Method shares payment options and limits across upstream transports and manual payments.
// WithPaymentOptions replaces the defaults for one call without changing the limits.
type Method interface {
	foundationclient.Method
	foundationclient.ChallengeMatcher
	// Prepare starts a payment. Call Wait or Cancel on the returned handle.
	Prepare(context.Context, mpp.Challenge) (*Payment, error)
	// Fulfil starts a payment and waits for its credential.
	Fulfil(context.Context, mpp.Challenge) (mpp.Credential, error)
}

// Method configures a reusable buyer for one method and intent.
// Use [MCPMiddleware] to limit payment retries across a tool invocation.
func (c *Client) Method(name, intent string, options PaymentOptions, limits ...MethodLimits) (Method, error) {
	check, err := newMethodLimits(name, intent, limits)
	if err != nil {
		return nil, err
	}
	return &method{client: c, name: name, intent: intent, options: copyPaymentOptions(options), checkLimits: check}, nil
}

type method struct {
	client      *Client
	name        string
	intent      string
	options     PaymentOptions
	checkLimits func(mpp.Challenge) error
}

func (m *method) Name() string   { return m.name }
func (m *method) Intent() string { return m.intent }

func (m *method) CanHandleChallenge(challenge *foundation.Challenge) bool {
	if challenge == nil || challenge.Method != m.name || challenge.Intent != m.intent {
		return false
	}
	if challenge.Header != "" && !strings.EqualFold(challenge.Header, "Payment-Authorization") {
		return false
	}
	wire, err := mppwire.FromChallenge(*challenge)
	if err != nil {
		return false
	}
	// The upstream matcher has no request context. Payment selectors and merchant
	// details are validated in CreateCredential after resolving request options.
	if m.name == mpp.MethodTempo && !supportsTempoCharge(wire) {
		return false
	}
	if m.name == mpp.MethodCard {
		_, err = mpp.DecodeCardRequest(wire.Request)
	}
	return err == nil && m.checkLimits(wire) == nil
}

func (m *method) CreateCredential(ctx context.Context, challenge *foundation.Challenge) (*foundation.Credential, error) {
	if challenge == nil {
		return nil, errors.New("MPP challenge is required")
	}
	if challenge.Method != m.name || challenge.Intent != m.intent {
		return nil, &Error{Code: Unsupported}
	}
	if challenge.Header != "" && !strings.EqualFold(challenge.Header, "Payment-Authorization") {
		return nil, &mpp.CodecError{Artifact: "challenge", Reason: "header must be omitted or Payment-Authorization"}
	}
	wire, err := mppwire.FromChallenge(*challenge)
	if err != nil {
		return nil, err
	}
	credential, err := m.Fulfil(ctx, wire)
	if err != nil {
		return nil, err
	}
	native, err := mppwire.ToCredential(credential)
	if err != nil {
		return nil, err
	}
	return &native, nil
}

func (m *method) Prepare(ctx context.Context, challenge mpp.Challenge) (*Payment, error) {
	if challenge.Method != m.name || challenge.Intent != m.intent {
		return nil, &Error{Code: Unsupported}
	}
	if err := m.checkLimits(challenge); err != nil {
		return nil, err
	}
	options, overridden := ctx.Value(paymentOptionsKey{}).(PaymentOptions)
	if !overridden {
		options = m.options
	}
	return m.client.Prepare(ctx, challenge, copyPaymentOptions(options))
}

func (m *method) Fulfil(ctx context.Context, challenge mpp.Challenge) (mpp.Credential, error) {
	payment, err := m.Prepare(ctx, challenge)
	if err != nil {
		return mpp.Credential{}, err
	}
	return payment.Wait(ctx)
}
