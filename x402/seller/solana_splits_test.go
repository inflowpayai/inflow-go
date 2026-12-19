package seller

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/gagliardetto/solana-go"
	inflow "github.com/inflowpayai/inflow-go"
	"github.com/inflowpayai/inflow-go/x402"
	foundation "github.com/x402-foundation/x402/go/v2"
	xhttp "github.com/x402-foundation/x402/go/v2/http"
	"github.com/x402-foundation/x402/go/v2/http/nethttp"
	"github.com/x402-foundation/x402/go/v2/mechanisms/svm"
)

func TestSolanaSplitRoute(t *testing.T) {
	for _, scenario := range []string{"supported", "absent", "disabled", "creation"} {
		t.Run(scenario, func(t *testing.T) {
			address := func() string { return solana.NewWallet().PublicKey().String() }
			network := "solana:EtWTRABZaYq6iMfeYKouRu166VU2xqa1"
			kind := x402.SupportedKind{Scheme: "exact", Network: network, X402Version: 2, Extra: map[string]any{"transactionVersions": []int{0, 1}}}
			if scenario != "absent" {
				kind.Extra["maxSplits"] = 1
			}
			if scenario == "disabled" {
				kind.Extra["maxSplits"] = 0
			}
			config := x402.ConfigResponse{
				Wallets:   []x402.WalletInfo{{Blockchain: "SOLANA", Address: address(), FeePayer: address()}},
				Assets:    []x402.AssetInfo{{Blockchain: "SOLANA", Network: network, AssetID: svm.USDCDevnetAddress, AssetName: "USDC", Currency: "USDC", Decimals: 6}},
				Supported: []x402.SupportedKind{kind},
			}
			split := map[string]any{"payTo": address(), "amount": "40000"}
			if scenario == "creation" {
				split["ataCreationRequired"] = true
			}
			splits := []any{split}
			check := func(r x402.PaymentRequirements) {
				if r.Amount != "500000" || r.PayTo != config.Wallets[0].Address || !reflect.DeepEqual(r.Extra["splits"], splits) {
					t.Errorf("changed distribution: %+v", r)
				}
			}
			var verify, settle, served atomic.Int32
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/x402/config":
					json.NewEncoder(w).Encode(config)
				case "/v1/x402/supported":
					json.NewEncoder(w).Encode(x402.SupportedResponse{Kinds: config.Supported})
				case "/v1/x402/verify", "/v1/x402/settle":
					var body struct {
						PaymentPayload      x402.PaymentPayload
						PaymentRequirements x402.PaymentRequirements
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					check(body.PaymentRequirements)
					check(body.PaymentPayload.Accepted)
					if r.URL.Path == "/v1/x402/verify" {
						verify.Add(1)
						json.NewEncoder(w).Encode(x402.VerifyResponse{IsValid: true})
						return
					}
					settle.Add(1)
					json.NewEncoder(w).Encode(x402.SettleResponse{Success: true, Transaction: "tx", Network: foundation.Network(network)})
				default:
					t.Error(r.URL.Path)
				}
			}))
			defer api.Close()
			options := inflow.Options{BaseURL: api.URL, APIKey: "test"}
			client, err := New(options)
			if err != nil {
				t.Fatal(err)
			}
			facilitator, err := NewFacilitator(options)
			if err != nil {
				t.Fatal(err)
			}
			route, err := client.Route(t.Context(), RouteOptions{AcceptsOptions: AcceptsOptions{Price: PriceSpec{Amount: "$0.50"}}})
			if err != nil {
				t.Fatal(err)
			}
			route.Accepts[0].Extra["splits"] = splits
			registrations, err := client.SchemeRegistrations(t.Context(), RegistrationOptions{})
			if err != nil {
				t.Fatal(err)
			}
			server := xhttp.Newx402HTTPResourceServer(xhttp.RoutesConfig{"GET /paid": route}, foundation.WithFacilitatorClient(facilitator), foundation.WithSchemeServer(registrations[0].Network, registrations[0].Server))
			if err = server.Initialize(t.Context()); err != nil {
				t.Fatal(err)
			}
			handler := nethttp.PaymentMiddlewareFromHTTPServer(server, nethttp.WithSyncFacilitatorOnStart(false))(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { served.Add(1); w.WriteHeader(200) }))
			unpaid := httptest.NewRecorder()
			handler.ServeHTTP(unpaid, httptest.NewRequest("GET", "http://seller.example/paid", nil))
			header := unpaid.Header().Get(x402.HeaderPaymentRequired)
			if scenario != "supported" {
				if header != "" || served.Load() != 0 || verify.Load() != 0 || settle.Load() != 0 {
					t.Fatal("unsupported split offered or executed", unpaid.Code)
				}
				return
			}
			raw, err := base64.StdEncoding.DecodeString(header)
			var required x402.PaymentRequired
			if err != nil || json.Unmarshal(raw, &required) != nil || len(required.Accepts) != 1 || unpaid.Code != 402 {
				t.Fatalf("missing split challenge: %d %s", unpaid.Code, unpaid.Body)
			}
			check(required.Accepts[0])
			req := httptest.NewRequest("GET", "http://seller.example/paid", nil)
			payment := x402.PaymentPayload{X402Version: 2, Accepted: required.Accepts[0], Payload: map[string]any{"transaction": "synthetic"}}
			req.Header.Set(x402.HeaderPaymentSignature, base64.StdEncoding.EncodeToString(encode(t, payment)))
			paid := httptest.NewRecorder()
			handler.ServeHTTP(paid, req)
			if paid.Code != 200 || verify.Load() != 1 || settle.Load() != 1 || served.Load() != 1 {
				t.Fatalf("status %d %s verify %d settle %d served %d", paid.Code, paid.Body, verify.Load(), settle.Load(), served.Load())
			}
		})
	}
}
