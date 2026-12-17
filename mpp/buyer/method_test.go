package buyer_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/inflowpayai/inflow-go/internal/mppwire"
	"github.com/inflowpayai/inflow-go/mpp"
	"github.com/inflowpayai/inflow-go/mpp/buyer"
	fc "github.com/tempoxyz/mpp-go/pkg/client"
	foundation "github.com/tempoxyz/mpp-go/pkg/mpp"
)

func TestUpstreamBuyerMethod(t *testing.T) {
	for _, state := range []string{"ready", "failed", "invalid-upstream"} {
		t.Run(state, func(t *testing.T) {
			calls := 0
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				var body struct{ Challenge mpp.Challenge }
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				if body.Challenge.Description == nil || *body.Challenge.Description != "Report" {
					t.Error("description lost before approval")
				}
				if state == "failed" {
					fmt.Fprint(w, `{"state":"failed","problem":{"status":403}}`)
					return
				}
				value := mpp.Credential{Challenge: body.Challenge, Payload: map[string]any{"transactionId": transactionID}}
				if state == "invalid-upstream" {
					value.Challenge.Method = "INVALID METHOD"
				}
				encoded, err := mpp.EncodeCredential(value)
				if err != nil {
					t.Error(err)
				}
				json.NewEncoder(w).Encode(map[string]any{"state": "ready", "credential": encoded})
			}))
			defer s.Close()
			c := newClient(t, s, nil)
			method, err := c.Method("inflow", "charge", buyer.PaymentOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if method.Name() != "inflow" || method.Intent() != "charge" {
				t.Fatal("incorrect method identity")
			}
			challenge := &foundation.Challenge{ID: "id", Realm: "seller.example", Method: "inflow", Intent: "charge", RequestB64: "e30", Description: "Report"}
			matcher := method.(fc.ChallengeMatcher)
			if !matcher.CanHandleChallenge(challenge) {
				t.Fatal("valid challenge rejected")
			}
			for _, header := range []string{"Authorization", "authorization", "X-Payment"} {
				invalid := *challenge
				invalid.Header = header
				if matcher.CanHandleChallenge(&invalid) {
					t.Fatal("unsupported header matched")
				}
				if _, err := method.CreateCredential(context.Background(), &invalid); err == nil {
					t.Fatal("unsupported header accepted")
				}
			}
			for _, invalid := range []*foundation.Challenge{nil, {}, {ID: "id", Method: "tempo", Intent: "charge"}, {ID: "id", Method: "inflow", Intent: "subscription"}, {ID: "id", Realm: "seller.example", Method: "inflow", Intent: "charge", RequestB64: "e30", Header: "Invalid Header"}} {
				if matcher.CanHandleChallenge(invalid) {
					t.Fatal("invalid challenge matched")
				}
				if _, err := method.CreateCredential(context.Background(), invalid); err == nil {
					t.Fatal("invalid challenge accepted")
				}
			}
			if calls != 0 {
				t.Fatal("invalid challenge started approval")
			}
			credential, err := method.CreateCredential(context.Background(), challenge)
			if state == "ready" {
				if err != nil || credential.Payload["transactionId"] != transactionID {
					t.Fatalf("credential: %#v %v", credential, err)
				}
			} else if err == nil {
				t.Fatal("failure accepted")
			}
			if calls != 1 {
				t.Fatal(calls)
			}
			for _, pair := range [][2]string{{"unknown", "charge"}, {"tempo", "subscription"}, {"inflow", "unknown"}} {
				if _, err := c.Method(pair[0], pair[1], buyer.PaymentOptions{}); err == nil {
					t.Fatal(pair)
				}
			}
			for _, pair := range [][2]string{{"tempo", "charge"}, {"inflow", "subscription"}, {"card", "charge"}} {
				if _, err := c.Method(pair[0], pair[1], buyer.PaymentOptions{}); err != nil {
					t.Fatal(pair, err)
				}
			}
			merchant := &buyer.CardMerchant{Name: "Shop", URL: "https://shop.example", CountryCode: "US"}
			if _, err := c.Method("card", "charge", buyer.PaymentOptions{Merchant: merchant}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestUpstreamCardMethodCopiesMerchantAndPreservesProof(t *testing.T) {
	challenge := cardChallenge(t)
	opaque, err := mpp.Encode(map[string]string{"route": "card"})
	if err != nil {
		t.Fatal(err)
	}
	challenge.Opaque = &opaque
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Challenge mpp.Challenge
			Options   buyer.PaymentOptions
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if body.Options.Merchant.Name != "Example" {
			t.Error("caller mutation changed payment merchant")
		}
		if body.Challenge.Description == nil || *body.Challenge.Description != "Widget" {
			t.Error("description lost")
		}
		json.NewEncoder(w).Encode(map[string]any{"state": "ready", "credential": cardCredential(t, body.Challenge)})
	}))
	defer s.Close()
	options := cardOptions()
	method, err := newClient(t, s, nil).Method("card", "charge", options)
	if err != nil {
		t.Fatal(err)
	}
	options.Merchant.Name = "modified"
	native, err := mppwire.ToChallenge(challenge)
	if err != nil {
		t.Fatal(err)
	}
	if !method.(fc.ChallengeMatcher).CanHandleChallenge(&native) {
		t.Fatal("valid CARD offer rejected")
	}
	credential, err := method.CreateCredential(context.Background(), &native)
	if err != nil || credential.Payload["extension"] != json.Number("9007199254740993") {
		t.Fatalf("proof lost: %#v %v", credential, err)
	}
}

func TestManualMethodLifecycle(t *testing.T) {
	for _, mode := range []string{"wait", "cancel", "refused", "fulfil"} {
		t.Run(mode, func(t *testing.T) {
			exact := offer(t, "inflow", "5.00", "USD")
			above := offer(t, "inflow", "5.01", "USD")
			encoded, err := mpp.EncodeCredential(mpp.Credential{Challenge: exact, Payload: map[string]any{"transactionId": transactionID}})
			if err != nil {
				t.Fatal(err)
			}
			var posts, polls, cancels atomic.Int32
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "POST /v1/transactions/mpp":
					posts.Add(1)
					var input struct {
						Challenge mpp.Challenge
						Options   buyer.PaymentOptions
					}
					if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
						t.Error(err)
						return
					}
					want := transactionID
					if mode == "fulfil" {
						want = approvalID
					}
					if input.Challenge.Request != exact.Request || input.Options.InstrumentID != want {
						t.Errorf("unexpected purchase: %+v", input)
					}
					fmt.Fprintf(w, `{"state":"pending","transactionId":%q,"approvalId":%q,"retryAfterSeconds":0}`, transactionID, approvalID)
				case "GET /v1/transactions/" + transactionID + "/mpp":
					polls.Add(1)
					if mode == "refused" {
						fmt.Fprint(w, `{"state":"failed","problem":{"status":403}}`)
						return
					}
					fmt.Fprintf(w, `{"state":"ready","credential":%q}`, encoded)
				case "POST /v1/approvals/" + approvalID + "/cancel":
					cancels.Add(1)
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Error(r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer api.Close()
			client := newClient(t, api, func(o *buyer.Options) {
				o.Methods = []buyer.MethodPolicy{}
				o.OnChallenge = func(context.Context, mpp.Challenge) (bool, error) {
					t.Error("unexpected automatic review")
					return false, nil
				}
			})
			method, err := client.Method("inflow", "charge", buyer.PaymentOptions{InstrumentID: transactionID}, buyer.MethodLimits{MaxAmount: "5", Currencies: []string{"USD"}})
			if err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			override := buyer.WithPaymentOptions(ctx, buyer.PaymentOptions{InstrumentID: approvalID})
			for _, c := range []context.Context{ctx, override, buyer.WithPaymentOptions(ctx, buyer.PaymentOptions{})} {
				if _, err := method.Prepare(c, above); err == nil {
					t.Fatal("over-limit preparation")
				}
				if _, err := method.Fulfil(c, above); err == nil {
					t.Fatal("over-limit fulfilment")
				}
			}
			for _, wrong := range []mpp.Challenge{monthlyOffer(t), cardChallenge(t)} {
				_, err := method.Prepare(ctx, wrong)
				requireCode(t, err, buyer.Unsupported)
			}
			if posts.Load() != 0 {
				t.Fatal("local refusal contacted platform")
			}
			var result mpp.Credential
			if mode == "fulfil" {
				result, err = method.Fulfil(override, exact)
			} else {
				payment, prepareErr := method.Prepare(ctx, exact)
				if prepareErr != nil {
					t.Fatal(prepareErr)
				}
				if payment.ApprovalID() != approvalID || payment.TransactionID() != transactionID || polls.Load() != 0 {
					t.Fatal("expected pending approval before Wait")
				}
				if mode == "cancel" {
					if err := payment.Cancel(ctx); err != nil {
						t.Fatal(err)
					}
				}
				result, err = payment.Wait(ctx)
				if mode == "wait" {
					if _, err := payment.Wait(ctx); err != nil {
						t.Fatal(err)
					}
				}
			}
			switch mode {
			case "cancel":
				requireCode(t, err, buyer.Cancelled)
			case "refused":
				requireCode(t, err, buyer.Failed)
			default:
				if err != nil || result.Challenge.Request != exact.Request {
					t.Fatal(result, err)
				}
			}
			wantPolls, wantCancels := int32(1), int32(0)
			if mode == "cancel" {
				wantPolls = 0
			}
			if mode == "cancel" || mode == "refused" {
				wantCancels = 1
			}
			if posts.Load() != 1 || polls.Load() != wantPolls || cancels.Load() != wantCancels {
				t.Fatal(posts.Load(), polls.Load(), cancels.Load())
			}
		})
	}
}
