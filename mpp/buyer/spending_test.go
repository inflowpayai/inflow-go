package buyer_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/inflowpayai/inflow-go"
	"github.com/inflowpayai/inflow-go/mpp"
	"github.com/inflowpayai/inflow-go/mpp/buyer"
	fc "github.com/tempoxyz/mpp-go/pkg/client"
	foundation "github.com/tempoxyz/mpp-go/pkg/mpp"
)

func offer(t *testing.T, method, amount, currency string) mpp.Challenge {
	t.Helper()
	c := challenge()
	c.ID = method + "-" + amount
	c.Method = method
	var request any = mpp.ChargeRequest{Amount: amount, Currency: currency, Recipient: "seller"}
	if method == "tempo" {
		request = mpp.TempoRequest{Amount: amount, Currency: currency, Recipient: "seller", MethodDetails: &mpp.TempoMethodDetails{ChainID: new(int64(4217))}}
	}
	if method == "card" {
		c = cardChallenge(t)
		c.Opaque = nil
		c.Description = nil
		c.ID = "card-" + amount
		card, err := mpp.DecodeCardRequest(c.Request)
		if err != nil {
			t.Fatal(err)
		}
		card.Amount = amount
		request = card
	}
	var err error
	c.Request, err = mpp.Encode(request)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func monthlyOffer(t *testing.T) mpp.Challenge {
	t.Helper()
	c := challenge()
	c.ID = "monthly"
	c.Intent = "subscription"
	var err error
	c.Request, err = mpp.Encode(map[string]any{"amount": "4", "currency": "USDC", "recipient": transactionID, "periodUnit": "month", "periodCount": 1, "subscriptionExpires": "2099-01-01T00:00:00Z"})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func offerServer(t *testing.T, offers ...mpp.Challenge) *httptest.Server {
	t.Helper()
	var headers []string
	for _, c := range offers {
		headers = append(headers, challengeHeader(t, c))
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/free" || r.Header.Get("Authorization") != "" || r.Header.Get("Payment-Authorization") != "" {
			w.WriteHeader(204)
			return
		}
		for _, h := range headers {
			w.Header().Add("WWW-Authenticate", h)
		}
		w.WriteHeader(402)
		fmt.Fprint(w, "unpaid")
	}))
	t.Cleanup(server.Close)
	return server
}

func TestManagedMethodPolicy(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("unexpected platform request")
		w.WriteHeader(500)
	}))
	defer api.Close()
	inflow := buyer.MethodPolicy{Method: "inflow", Intent: "charge", Limits: buyer.MethodLimits{Currencies: []string{"USDC", "USDT"}, MaxAmount: "5", ExpectedRecipients: []string{"seller"}}}
	sub := buyer.MethodPolicy{Method: "inflow", Intent: "subscription"}
	tempo := buyer.MethodPolicy{Method: "tempo", Intent: "charge"}
	token := "0x" + strings.Repeat("a", 40)
	limited := tempo
	limited.Limits = buyer.MethodLimits{Currencies: []string{token}, MaxAmount: "5", MaxAmountDecimals: new(6), AllowedChainIDs: []int64{4217}}
	card := buyer.MethodPolicy{Method: "card", Intent: "charge", Limits: buyer.MethodLimits{MaxAmount: "1.25"}}
	for _, methods := range [][]buyer.MethodPolicy{{{}}, {inflow, inflow}, {{Method: "tempo", Intent: "subscription"}}, {{Method: "inflow", Intent: "subscription", Limits: inflow.Limits}}} {
		if _, err := buyer.New(buyer.Options{Options: sdk.Options{APIKey: "synthetic", BaseURL: api.URL}, Methods: methods}); err == nil {
			t.Fatal("invalid configuration accepted")
		}
	}
	exact := offer(t, "inflow", "5.00", "USDC")
	high := offer(t, "inflow", "10", "USDC")
	cheap := offer(t, "inflow", "4.50", "USDT")
	monthly := monthlyOffer(t)
	large := offer(t, "tempo", "10000000", token)
	other := exact
	other.Request, _ = mpp.Encode(mpp.ChargeRequest{Amount: "1", Currency: "USDC", Recipient: "other"})
	wrongChain := limited
	wrongChain.Limits.AllowedChainIDs = []int64{1}
	for _, tc := range []struct {
		name    string
		methods []buyer.MethodPolicy
		offers  []mpp.Challenge
		want    string
	}{
		{"proof only", nil, []mpp.Challenge{offer(t, "tempo", "0", token)}, ""},
		{"proof then paid", []buyer.MethodPolicy{tempo}, []mpp.Challenge{offer(t, "tempo", "00", token), offer(t, "tempo", "1", token)}, "tempo-1"},
		{"empty", []buyer.MethodPolicy{}, []mpp.Challenge{exact}, ""},
		{"order", []buyer.MethodPolicy{inflow}, []mpp.Challenge{offer(t, "inflow", "6.00", "USDC"), cheap, exact}, cheap.ID},
		{"over", []buyer.MethodPolicy{inflow}, []mpp.Challenge{high, offer(t, "inflow", "5.01", "USDC")}, ""},
		{"currency and recipient", []buyer.MethodPolicy{inflow}, []mpp.Challenge{other, offer(t, "inflow", "1", "EUR")}, ""},
		{"unlisted", []buyer.MethodPolicy{inflow}, []mpp.Challenge{high, large}, ""},
		{"explicit", []buyer.MethodPolicy{inflow, tempo}, []mpp.Challenge{high, large}, large.ID},
		{"listed last", []buyer.MethodPolicy{inflow}, []mpp.Challenge{large, monthly, exact}, exact.ID},
		{"charge only", []buyer.MethodPolicy{inflow}, []mpp.Challenge{high, monthly}, ""},
		{"subscription only", []buyer.MethodPolicy{sub}, []mpp.Challenge{exact, monthly}, monthly.ID},
		{"chain", []buyer.MethodPolicy{wrongChain}, []mpp.Challenge{offer(t, "tempo", "1", token)}, ""},
		{"tempo", []buyer.MethodPolicy{limited}, []mpp.Challenge{offer(t, "tempo", "5000001", token), offer(t, "tempo", "5000000", token)}, "tempo-5000000"},
		{"card", []buyer.MethodPolicy{card}, []mpp.Challenge{offer(t, "card", "126", "usd"), offer(t, "card", "125", "usd")}, "card-125"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resource := offerServer(t, tc.offers...)
			calls := 0
			client := newClient(t, api, func(o *buyer.Options) {
				o.Methods = tc.methods
				o.OnChallenge = func(ctx context.Context, c mpp.Challenge) (bool, error) {
					calls++
					if c.ID != tc.want {
						t.Errorf("selected %s", c.ID)
					}
					return false, nil
				}
			})
			options := buyer.PaymentOptions{}
			if tc.name == "card" {
				options = cardOptions()
			}
			req, _ := http.NewRequest("GET", resource.URL, nil)
			resp, err := client.Do(req, options)
			if tc.want == "" {
				requireCode(t, err, buyer.Unsupported)
				if calls != 0 {
					t.Fatal(calls)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil || string(body) != "unpaid" || resp.StatusCode != 402 || calls != 1 {
				t.Fatal(err, string(body), calls)
			}
		})
	}
}

func TestManagedApproval(t *testing.T) {
	for _, tc := range []struct {
		mode                  string
		prompts, posts, polls int32
	}{
		{"free", 0, 0, 0},
		{"approve", 4, 4, 4},
		{"refused", 1, 1, 1},
		{"subscribe", 1, 1, 1},
		{"existing", 1, 1, 0},
		{"cancel before review", 0, 0, 0},
		{"cancel", 1, 0, 0},
		{"error", 1, 0, 0},
		{"expire", 1, 0, 0},
	} {
		mode := tc.mode
		t.Run(mode, func(t *testing.T) {
			c := offer(t, "inflow", "5", "USDC")
			if mode == "existing" || mode == "subscribe" {
				c = monthlyOffer(t)
			}
			c.Description = new("report")
			c.Header = new("Payment-Authorization")
			c.Expires = new("2099-01-01T00:00:00Z")
			options := buyer.PaymentOptions{}
			if mode == "existing" {
				options.SubscriptionID = subscriptionID
			}
			if mode == "expire" {
				c.Expires = new(time.Now().Add(250 * time.Millisecond).UTC().Format(time.RFC3339Nano))
			}
			resource := offerServer(t, c)
			encoded, err := mpp.EncodeCredential(mpp.Credential{Challenge: c, Payload: map[string]any{"transactionId": transactionID}})
			if err != nil {
				t.Fatal(err)
			}
			var prompts, posts, polls atomic.Int32
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "POST" {
					posts.Add(1)
					var body struct{ Challenge mpp.Challenge }
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !reflect.DeepEqual(body.Challenge, c) {
						t.Error("challenge changed", err)
					}
					if mode == "existing" {
						if r.URL.Path != "/v1/subscriptions/"+subscriptionID+"/authorize" {
							t.Error(r.URL.Path)
						}
					} else {
						if r.URL.Path != "/v1/transactions/mpp" {
							t.Error(r.URL.Path)
						}
						fmt.Fprintf(w, `{"state":"pending","transactionId":%q,"retryAfterSeconds":0}`, transactionID)
						return
					}
				} else {
					polls.Add(1)
					if r.URL.Path != "/v1/transactions/"+transactionID+"/mpp" {
						t.Error(r.URL.Path)
					}
					if mode == "refused" {
						fmt.Fprint(w, `{"state":"failed"}`)
						return
					}
				}
				fmt.Fprintf(w, `{"state":"ready","credential":%q}`, encoded)
			}))
			defer api.Close()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			sentinel := errors.New("review failed")
			methods := []buyer.MethodPolicy{{Method: "inflow", Intent: c.Intent}}
			if c.Intent == "charge" {
				methods[0].Limits = buyer.MethodLimits{Currencies: []string{"USDC"}, MaxAmount: "5"}
			}
			client := newClient(t, api, func(o *buyer.Options) {
				o.Methods = methods
				o.OnChallenge = func(got context.Context, copy mpp.Challenge) (bool, error) {
					prompts.Add(1)
					if got != ctx {
						t.Error("lost request context")
					}
					*copy.Description = "changed"
					*copy.Header = "Authorization"
					*copy.Expires = "2000-01-01T00:00:00Z"
					switch mode {
					case "cancel":
						cancel()
					case "error":
						return true, sentinel
					case "expire":
						expiry, _ := time.Parse(time.RFC3339Nano, *c.Expires)
						time.Sleep(time.Until(expiry))
					}
					return true, nil
				}
			})
			if c.Intent == "charge" {
				methods[0].Limits.Currencies[0] = "EUR"
			}
			methods[0].Method = "tempo"
			path := "/" + mode
			run := func() {
				req, _ := http.NewRequestWithContext(ctx, "POST", resource.URL+path, strings.NewReader("report"))
				replay := &trackedBody{Reader: strings.NewReader("report")}
				req.GetBody = func() (io.ReadCloser, error) {
					if mode == "cancel before review" {
						cancel()
					}
					return replay, nil
				}
				resp, err := client.Do(req, options)
				if resp != nil {
					resp.Body.Close()
				}
				if err != nil && replay.closes.Load() != 1 {
					t.Error("replay body not closed")
				}
				switch mode {
				case "cancel before review", "cancel":
					if !errors.Is(err, context.Canceled) {
						t.Error(err)
					}
				case "error":
					if !errors.Is(err, sentinel) {
						t.Error(err)
					}
				case "expire":
					requireCode(t, err, buyer.Expired)
				case "refused":
					requireCode(t, err, buyer.Failed)
				default:
					if err != nil || resp.StatusCode != 204 {
						t.Error(err, resp)
					}
				}
			}
			run()
			if mode == "approve" {
				var wg sync.WaitGroup
				for range 3 {
					wg.Go(run)
				}
				wg.Wait()
			}
			if got := [3]int32{prompts.Load(), posts.Load(), polls.Load()}; got != [3]int32{tc.prompts, tc.posts, tc.polls} {
				t.Fatalf("prompts, posts, polls: %v", got)
			}
		})
	}
}

func TestNativeSpending(t *testing.T) {
	token := "0x" + strings.Repeat("a", 40)
	for _, tc := range []struct {
		method, currency, amount, above string
		units                           int64
	}{
		{"inflow", "USD", "1", "1.01", 1},
		{"card", "usd", "125", "126", 125},
		{"tempo", token, "5000000", "5000001", 5000000},
	} {
		t.Run(tc.method, func(t *testing.T) {
			exact := offer(t, tc.method, tc.amount, tc.currency)
			above := offer(t, tc.method, tc.above, tc.currency)
			var calls, authorized atomic.Int32
			encoded, err := mpp.EncodeCredential(mpp.Credential{Challenge: exact, Payload: map[string]any{"transactionId": transactionID}})
			if err != nil {
				t.Fatal(err)
			}
			opts := buyer.PaymentOptions{}
			network := tc.method
			if tc.method == "tempo" {
				network = "eip155:4217"
			}
			if tc.method == "card" {
				opts = cardOptions()
				encoded = cardCredential(t, exact)
			}
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				var body struct{ Challenge mpp.Challenge }
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Challenge.ID != exact.ID {
					t.Error(err, body.Challenge.ID)
				}
				fmt.Fprintf(w, `{"state":"ready","credential":%q}`, encoded)
			}))
			defer api.Close()
			method, err := newClient(t, api, func(o *buyer.Options) {
				o.Methods = []buyer.MethodPolicy{}
				o.OnChallenge = func(context.Context, mpp.Challenge) (bool, error) { t.Error("managed callback"); return false, nil }
			}).Method(tc.method, "charge", opts)
			if err != nil {
				t.Fatal(err)
			}
			limit := fc.AssetLimit{Network: network, Asset: tc.currency, Amount: big.NewInt(tc.units)}
			client := fc.New([]fc.Method{method}, fc.WithMaxPayment(limit), fc.WithAuthorize(func(_ context.Context, r fc.Requirement, _ *foundation.Challenge) error {
				authorized.Add(1)
				if r.Amount.Cmp(big.NewInt(tc.units)) != 0 {
					t.Error(r.Amount)
				}
				return nil
			}))
			denied := offerServer(t, above)
			resp, err := client.Get(t.Context(), denied.URL)
			if resp != nil {
				resp.Body.Close()
			}
			if err == nil || authorized.Load() != 0 || calls.Load() != 0 {
				t.Fatal("unexpected payment", err)
			}
			if tc.method == "inflow" {
				if !strings.Contains(err.Error(), "not an atomic integer") {
					t.Fatal(err)
				}
			} else {
				var limitErr *fc.PaymentLimitExceededError
				if !errors.As(err, &limitErr) || limitErr.Reason != "amount" {
					t.Fatal(err)
				}
			}
			eligible := offerServer(t, above, exact)
			resp, err = client.Get(t.Context(), eligible.URL)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != 204 || authorized.Load() != 1 || calls.Load() != 1 {
				t.Fatal(resp.StatusCode, authorized.Load(), calls.Load())
			}
		})
	}
}
