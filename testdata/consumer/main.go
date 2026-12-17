package main

import (
	"context"
	"errors"
	"net/http"
	"os"

	inflow "github.com/inflowpayai/inflow-go"
	"github.com/inflowpayai/inflow-go/mpp"
	"github.com/inflowpayai/inflow-go/mpp/buyer"
	"github.com/inflowpayai/inflow-go/mpp/seller"
	tap "github.com/inflowpayai/inflow-go/tap/seller"
	"github.com/inflowpayai/inflow-go/x402"
	x402buyer "github.com/inflowpayai/inflow-go/x402/buyer"
	x402seller "github.com/inflowpayai/inflow-go/x402/seller"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	mppclient "github.com/tempoxyz/mpp-go/pkg/client"
	mcpclient "github.com/tempoxyz/mpp-go/pkg/mcp/client"
	foundation "github.com/x402-foundation/x402/go/v2"
	xhttp "github.com/x402-foundation/x402/go/v2/http"
	"github.com/x402-foundation/x402/go/v2/http/nethttp"
)

func main() {
	var requirement foundation.PaymentRequirements = x402.PaymentRequirements{Scheme: x402.SchemeBalance, Network: x402.NetworkInflow}
	id, idErr := x402.GeneratePaymentID(x402.DefaultPaymentIDPrefix)
	if idErr != nil || x402.PaymentIdentifierEntry(x402.DeclarePaymentIdentifier(), id) == nil || requirement.Scheme != "balance" {
		panic("x402 core contract failed")
	}
	options := inflow.Options{
		Environment: inflow.Sandbox,
		AccessToken: func(context.Context) (string, error) { return "test-only-token", nil },
		Transport:   http.DefaultTransport,
	}
	if options.Environment != inflow.Sandbox {
		panic("unexpected environment")
	}
	var err error = &inflow.APIError{Message: "cancelled", Cause: context.Canceled}
	if !errors.Is(err, context.Canceled) {
		panic("missing cancellation cause")
	}
	request := mpp.ChargeRequest{Amount: "10.5", Currency: "USDC"}
	if err := request.Validate(); err != nil {
		panic(err)
	}
	encoded, err := mpp.Encode(request)
	if err != nil {
		panic(err)
	}
	challenge := mpp.Challenge{ID: "consumer-test", Realm: "seller.example", Method: mpp.MethodInflow, Intent: mpp.IntentCharge, Request: encoded}
	header, err := mpp.RenderChallenge(challenge)
	if err != nil {
		panic(err)
	}
	parsed, err := mpp.ParseChallenges([]string{header})
	if err != nil || len(parsed) != 1 || parsed[0].Request != encoded {
		panic("challenge round trip failed")
	}
	client, err := buyer.New(buyer.Options{Options: options})
	if err != nil {
		panic(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	method, err := client.Method(mpp.MethodInflow, mpp.IntentCharge, buyer.PaymentOptions{}, buyer.MethodLimits{
		MaxAmount: "1.00", Currencies: []string{"USDC"},
	})
	if err != nil || method.Name() != mpp.MethodInflow {
		panic("upstream buyer method contract failed")
	}
	var matcher mppclient.ChallengeMatcher = method
	if matcher.CanHandleChallenge(nil) {
		panic("unexpected nil challenge match")
	}
	methods := []mppclient.Method{method}
	if _, err := mppclient.NewHTTPClient(methods); err != nil {
		panic(err)
	}
	agent := mcp.NewClient(&mcp.Implementation{Name: "consumer", Version: "1"}, nil)
	agent.AddSendingMiddleware(buyer.MCPMiddleware(mcpclient.Config{Methods: methods}))
	if _, err := method.Fulfil(ctx, challenge); err == nil || err.Error() != "MPP charge amount exceeds MaxAmount" {
		panic("manual limit was not enforced before payment")
	}
	if _, err := tap.New(tap.Options{}).Verify(ctx, tap.Request{}); !errors.Is(err, context.Canceled) {
		panic("TAP cancellation contract failed")
	}
	x402Client, err := x402buyer.New(x402buyer.Options{Options: options, External: foundation.Newx402Client()})
	if err != nil {
		panic(err)
	}
	if _, err := x402Client.Supported(ctx); !errors.Is(err, context.Canceled) {
		panic("x402 buyer cancellation contract failed")
	}
	for _, read := range []func(context.Context, string, inflow.PaymentStatusOptions) (inflow.PaymentStatus, error){client.PaymentStatus, x402Client.PaymentStatus} {
		if _, err := read(ctx, "original", inflow.PaymentStatusOptions{}); !errors.Is(err, context.Canceled) {
			panic("payment status cancellation contract failed")
		}
	}
	_, err = client.Fulfil(ctx, challenge, buyer.PaymentOptions{})
	var paymentError *buyer.Error
	if !errors.As(err, &paymentError) || paymentError.Code != buyer.Cancelled || !errors.Is(err, context.Canceled) {
		panic("buyer cancellation contract failed")
	}
	sellerClient, err := seller.New(options)
	if err != nil {
		panic(err)
	}
	if err := sellerClient.Load(ctx); !errors.Is(err, context.Canceled) {
		panic("seller cancellation contract failed")
	}
	if _, err := sellerClient.Method(ctx, seller.Offer{Charge: &mpp.ChargeRequest{Amount: "1", Currency: "USDC"}}); !errors.Is(err, context.Canceled) {
		panic("upstream seller method cancellation contract failed")
	}
	if _, err := sellerClient.Prepare(ctx, seller.Offer{Stripe: &seller.StripeOffer{Amount: "1.25"}}); !errors.Is(err, context.Canceled) {
		panic("Stripe seller cancellation contract failed")
	}
	if _, err := sellerClient.Prepare(ctx, seller.Offer{Card: &seller.CardOffer{Amount: "1.25"}}); !errors.Is(err, context.Canceled) {
		panic("CARD seller cancellation contract failed")
	}
	card := mpp.CardRequest{Amount: "125", Currency: "usd", Recipient: "seller", MethodDetails: mpp.CardMethodDetails{
		AcceptedNetworks: []string{"visa"}, MerchantName: "Example", EncryptionJWK: mpp.CardEncryptionKey{Kty: "RSA", Alg: "RSA-OAEP-256", Use: "enc", Kid: "test", N: "dGVzdA", E: "AQAB"},
	}}
	cardRequest, err := mpp.Encode(card)
	if err != nil {
		panic(err)
	}
	challenge.Method, challenge.Request = mpp.MethodCard, cardRequest
	_, err = client.Fulfil(ctx, challenge, buyer.PaymentOptions{Merchant: &buyer.CardMerchant{Name: "Example", URL: "https://example.com", CountryCode: "US"}})
	if !errors.As(err, &paymentError) || paymentError.Code != buyer.Cancelled {
		panic("CARD buyer cancellation contract failed")
	}
	x402Seller, err := x402seller.New(inflow.Options{Environment: inflow.Sandbox, APIKey: "consumer-test"})
	if err != nil {
		panic(err)
	}
	if _, err := x402Seller.SchemeRegistrations(ctx, x402seller.RegistrationOptions{}); !errors.Is(err, context.Canceled) {
		panic("x402 seller cancellation contract failed")
	}
	facilitator, err := x402seller.NewAnonymousFacilitator(inflow.Options{Environment: inflow.Sandbox})
	if err != nil {
		panic(err)
	}
	var upstreamFacilitator foundation.FacilitatorClient = facilitator
	if _, err := upstreamFacilitator.GetSupported(ctx); !errors.Is(err, context.Canceled) {
		panic("x402 facilitator cancellation contract failed")
	}
}

func manualPayment(ctx context.Context, method buyer.Method, challenge mpp.Challenge, cancel bool) (mpp.Credential, error) {
	payment, err := method.Prepare(ctx, challenge)
	if err != nil {
		return mpp.Credential{}, err
	}
	if cancel {
		return mpp.Credential{}, payment.Cancel(ctx)
	}
	return payment.Wait(ctx)
}

func paidHandler(ctx context.Context, handler http.Handler) (http.Handler, error) {
	options := inflow.Options{Environment: inflow.Sandbox, APIKey: os.Getenv("INFLOW_API_KEY")}
	client, err := x402seller.New(options)
	if err != nil {
		return nil, err
	}
	facilitator, err := x402seller.NewFacilitator(options)
	if err != nil {
		return nil, err
	}
	route, err := client.Route(ctx, x402seller.RouteOptions{
		AcceptsOptions: x402seller.AcceptsOptions{Price: x402seller.PriceSpec{Amount: "$0.01"}},
	})
	if err != nil {
		return nil, err
	}
	if len(route.Accepts) == 0 {
		return nil, errors.New("no payment offers match this route")
	}
	registrations, err := client.SchemeRegistrations(ctx, x402seller.RegistrationOptions{})
	if err != nil {
		return nil, err
	}
	server := xhttp.Newx402HTTPResourceServer(
		xhttp.RoutesConfig{"GET /api/data": route},
		foundation.WithFacilitatorClient(facilitator),
	)
	for _, registration := range registrations {
		server.Register(registration.Network, registration.Server)
	}
	if err := server.Initialize(ctx); err != nil {
		return nil, err
	}
	return nethttp.PaymentMiddlewareFromHTTPServer(
		server, nethttp.WithSyncFacilitatorOnStart(false),
	)(handler), nil
}
