package seller_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	inflow "github.com/inflowpayai/inflow-go"
	"github.com/inflowpayai/inflow-go/mpp"
	"github.com/inflowpayai/inflow-go/mpp/seller"
)

func TestRouteSigningKeyRotation(t *testing.T) {
	var validations, broadcasts atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/mpp/config":
			fmt.Fprint(w, configJSON)
		case "/v1/mpp/validate":
			validations.Add(1)
			writeValidation(w, r)
		case "/v1/mpp/broadcast":
			broadcasts.Add(1)
			fmt.Fprint(w, receiptJSON())
		default:
			t.Error(r.URL.Path)
		}
	}))
	defer api.Close()
	client := clientFor(t, api)
	route := seller.Route{Realm: "seller.example", SecretKey: "old", Offers: []seller.Offer{chargeOffer()}}
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	handler, err := client.ProtectRequest(inflow.RequestPricingOptions{MaxBodyBytes: 32}, func(*http.Request, []byte) (seller.Route, error) { return route, nil }, next)
	if err != nil {
		t.Fatal(err)
	}
	call := func(body, credential string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest("POST", "/report", strings.NewReader(body))
		if credential != "" {
			r.Header.Set("Authorization", "Payment "+credential)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want || (want == 204 && w.Header().Get("Payment-Receipt") == "") {
			t.Fatalf("status %d, want %d with receipt on success", w.Code, want)
		}
		return w
	}
	issue := func() string {
		t.Helper()
		c := pricingChallenge(t, call("report", "", 402))
		encoded, err := mpp.EncodeCredential(mpp.Credential{Challenge: c, Payload: map[string]any{"transactionId": "test"}})
		if err != nil {
			t.Fatal(err)
		}
		return encoded
	}
	prior := issue()
	route.Lifetime = time.Nanosecond
	expired := issue()
	route.Lifetime = 0
	route.PreviousSecretKey = "new"
	staged := issue()
	route.SecretKey, route.PreviousSecretKey = "new", "old"
	current := issue()
	afterRetirement := issue()
	call("report", expired, 402)
	call("changed", prior, 402)
	route.Offers[0].Charge.Amount = "2"
	call("report", prior, 402)
	route.Offers[0].Charge.Amount = "1"
	call("report", prior, 204)
	route.SecretKey, route.PreviousSecretKey = "old", ""
	call("report", current, 402)
	route.PreviousSecretKey = "new"
	call("report", current, 204)
	route.SecretKey, route.PreviousSecretKey = "new", ""
	call("report", staged, 402)
	call("report", prior, 402)
	call("report", afterRetirement, 204)
	if validations.Load() != 3 || broadcasts.Load() != 3 {
		t.Fatalf("validations %d, broadcasts %d", validations.Load(), broadcasts.Load())
	}
}
