package buyer_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inflowpayai/inflow-go/mpp"
	"github.com/inflowpayai/inflow-go/mpp/buyer"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	fc "github.com/tempoxyz/mpp-go/pkg/client"
	mc "github.com/tempoxyz/mpp-go/pkg/mcp/client"
	foundation "github.com/tempoxyz/mpp-go/pkg/mpp"
)

type restrictedOrigin struct{ buyer.Method }

func (restrictedOrigin) ValidateOrigin(origin *url.URL, _ *foundation.Challenge) error {
	if origin == nil {
		return errors.New("missing transport origin")
	}
	return nil
}

func TestMCPRetry(t *testing.T) {
	for _, scenario := range []string{
		"success", "repeat", "again", "rpc", "concurrent", "multiple", "ambiguous",
		"amount", "id", "method", "recipient", "expiry", "description", "expired",
		"invalid", "lost", "rejected", "create", "poll", "server", "malformed",
		"verification", "invalid-payload", "alternative", "hash", "zone", "wrong-status",
		"decline", "origin", "override",
	} {
		t.Run(scenario, func(t *testing.T) {
			var creates, polls, approvals, sends, runs atomic.Int32
			var sentMu sync.Mutex
			var submitted []any
			hash := "0x" + strings.Repeat("3", 64)
			push := scenario == "hash" || scenario == "zone"
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" {
					polls.Add(1)
					panic(http.ErrAbortHandler)
				}
				creates.Add(1)
				if scenario == "create" {
					panic(http.ErrAbortHandler)
				}
				if scenario == "poll" {
					json.NewEncoder(w).Encode(map[string]any{"state": "pending", "transactionId": transactionID})
					return
				}
				var body struct{ Challenge mpp.Challenge }
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				payload := map[string]any{"transactionId": transactionID}
				if push {
					payload["type"] = scenario
					payload["hash"] = hash
				}
				encoded, err := mpp.EncodeCredential(mpp.Credential{Challenge: body.Challenge, Payload: payload})
				if err != nil {
					t.Error(err)
				}
				json.NewEncoder(w).Encode(map[string]any{"state": "ready", "credential": encoded})
			}))
			defer api.Close()
			name := "inflow"
			if push {
				name = "tempo"
			}
			method, err := newClient(t, api, nil).Method(name, "charge", buyer.PaymentOptions{})
			if err != nil {
				t.Fatal(err)
			}
			c := limitedChallenge(t, "inflow", mpp.ChargeRequest{Amount: "4", Currency: "USDC", Recipient: "seller"})
			if push {
				c = limitedChallenge(t, "tempo", mpp.TempoRequest{Amount: "1", Currency: "0x" + strings.Repeat("a", 40), Recipient: "0x" + strings.Repeat("b", 40), MethodDetails: &mpp.TempoMethodDetails{ChainID: new(int64(4217)), SupportedModes: []string{"push"}}})
			}
			if scenario == "expired" {
				c.Expires = time.Now().Add(time.Second).UTC().Format(time.RFC3339Nano)
			}
			changed := c
			switch scenario {
			case "id", "invalid":
				changed.ID = "other"
			case "method":
				changed.Method = "tempo"
			case "amount":
				changed = limitedChallenge(t, "inflow", mpp.ChargeRequest{Amount: "5", Currency: "USDC", Recipient: "seller"})
			case "recipient":
				changed = limitedChallenge(t, "inflow", mpp.ChargeRequest{Amount: "4", Currency: "USDC", Recipient: "other"})
			case "description":
				changed.Description = "different report"
			case "expiry":
				changed.Expires = "2099-01-01T00:00:00Z"
			}
			server := mcp.NewServer(&mcp.Implementation{Name: "seller", Version: "1"}, nil)
			server.AddTool(&mcp.Tool{Name: "report", InputSchema: map[string]any{"type": "object"}}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				data := map[string]any{"challenges": []foundation.Challenge{c}}
				if scenario == "multiple" || scenario == "ambiguous" {
					other := c
					other.Description = "another offer"
					if scenario == "multiple" {
						other.ID = "another"
					}
					data["challenges"] = []foundation.Challenge{c, other}
				}
				if value, ok := req.Params.Meta[foundation.MCPCredentialMetaKey]; ok {
					sentMu.Lock()
					submitted = append(submitted, value)
					sentMu.Unlock()
					n := sends.Add(1)
					if scenario == "success" || scenario == "concurrent" || scenario == "lost" || (scenario == "repeat" || scenario == "rpc" || scenario == "multiple") && n == 2 {
						runs.Add(1)
						return &mcp.CallToolResult{Content: []mcp.Content{}}, nil
					}
					data["challenges"] = []foundation.Challenge{changed}
					switch scenario {
					case "malformed":
						return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{}, Meta: mcp.Meta{foundation.MCPPaymentRequiredMetaKey: "bad"}}, nil
					case "expired":
						expiry, _ := time.Parse(time.RFC3339Nano, c.Expires)
						time.Sleep(time.Until(expiry))
					case "wrong-status":
						data["httpStatus"] = 403
					case "server":
						data["httpStatus"] = 500
					case "alternative":
						data["challenges"] = []foundation.Challenge{c, c}
					case "invalid-payload":
						data["problem"] = map[string]any{"type": "https://paymentauth.org/problems/invalid-payload"}
					case "verification":
						raw, _ := json.Marshal(data)
						return nil, &jsonrpc.Error{Code: foundation.MCPPaymentVerificationFailedCode, Data: raw, Message: "rejected"}
					}
					if scenario == "invalid" || scenario == "rejected" {
						data["problem"] = map[string]any{"type": "https://paymentauth.org/problems/invalid-challenge"}
					}
				}
				if scenario == "rpc" || scenario == "invalid" {
					raw, _ := json.Marshal(data)
					return nil, &jsonrpc.Error{Code: -32042, Data: raw, Message: "payment required"}
				}
				return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{}, Meta: mcp.Meta{foundation.MCPPaymentRequiredMetaKey: data}}, nil
			})
			client := mcp.NewClient(&mcp.Implementation{Name: "buyer", Version: "1"}, nil)
			if scenario == "lost" {
				client.AddSendingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
					return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
						result, err := next(ctx, method, req)
						if p, ok := req.GetParams().(*mcp.CallToolParams); ok && p.Meta[foundation.MCPCredentialMetaKey] != nil {
							return nil, context.DeadlineExceeded
						}
						return result, err
					}
				})
			}
			var selected fc.Method = method
			if scenario == "origin" {
				selected = restrictedOrigin{method}
			}
			client.AddSendingMiddleware(buyer.MCPMiddleware(mc.Config{Methods: []fc.Method{selected}, OnPaymentRequired: func(context.Context, *foundation.Challenge) (bool, error) {
				approvals.Add(1)
				return scenario != "decline", nil
			}}))
			ct, st := mcp.NewInMemoryTransports()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			ss, err := server.Connect(ctx, st, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer ss.Close()
			cs, err := client.Connect(ctx, ct, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer cs.Close()
			if scenario == "override" {
				ctx = mc.WithOnPaymentRequired(ctx, func(context.Context, *foundation.Challenge) (bool, error) { return false, nil })
			}
			invoke := func() error { _, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "report"}); return err }
			wantCreates, wantSends, wantRuns := int32(1), int32(1), int32(0)
			if scenario == "concurrent" {
				ch := make(chan error, 1)
				go func() { ch <- invoke() }()
				err = invoke()
				err = errors.Join(err, <-ch)
				wantCreates = 2
				wantSends = 2
			} else {
				err = invoke()
			}
			wantApprovals := wantCreates
			switch scenario {
			case "origin", "decline", "override":
				wantCreates, wantSends = 0, 0
				if scenario != "decline" {
					wantApprovals = 0
				}
				if scenario == "origin" {
					if err == nil || !strings.Contains(err.Error(), "missing transport origin") {
						t.Fatal(err)
					}
				} else if !errors.Is(err, fc.ErrPaymentDeclined) {
					t.Fatal(err)
				}
			case "create", "poll":
				wantSends = 0
				var failure *buyer.Error
				if err == nil || scenario == "poll" && (polls.Load() == 0 || !errors.As(err, &failure) || failure.TransactionID != transactionID) {
					t.Fatal(err, polls.Load())
				}
			case "repeat", "rpc", "success", "concurrent", "multiple":
				if err != nil {
					t.Fatal(err)
				}
				wantRuns = wantCreates
				if scenario != "success" {
					wantSends = 2
				}
			default:
				var outcome *mc.ReconciliationError
				if !errors.As(err, &outcome) || outcome.Credential.Payload["transactionId"] != transactionID {
					t.Fatal(err)
				}
				if push && outcome.Credential.Payload["hash"] != hash {
					t.Fatal("missing broadcast reference")
				}
				if scenario == "rejected" || scenario == "invalid" {
					var rpc *jsonrpc.Error
					if !errors.As(outcome.Cause, &rpc) || !strings.Contains(string(rpc.Data), "invalid-challenge") {
						t.Fatal("missing rejection details", outcome.Cause)
					}
				}
				if scenario == "again" {
					wantSends = 2
				}
				if scenario == "lost" {
					if !errors.Is(err, context.DeadlineExceeded) {
						t.Fatal(err)
					}
					wantRuns = 1
				}
			}
			sentMu.Lock()
			defer sentMu.Unlock()
			if wantSends == 2 && scenario != "concurrent" && (len(submitted) != 2 || !reflect.DeepEqual(submitted[0], submitted[1])) {
				t.Fatal("resend changed the credential")
			}
			if creates.Load() != wantCreates || approvals.Load() != wantApprovals || sends.Load() != wantSends || runs.Load() != wantRuns {
				t.Fatalf("creation %d approval %d sends %d runs %d", creates.Load(), approvals.Load(), sends.Load(), runs.Load())
			}
		})
	}
}
