package solanasplits

import (
	"testing"

	"github.com/gagliardetto/solana-go"
	"github.com/inflowpayai/inflow-go/x402"
)

func TestValidate(t *testing.T) {
	network := "solana:EtWTRABZaYq6iMfeYKouRu166VU2xqa1"
	primary := solana.NewWallet().PublicKey().String()
	var splits []map[string]any
	for i := 0; i < 9; i++ {
		splits = append(splits, map[string]any{"amount": "1", "payTo": solana.NewWallet().PublicKey().String()})
	}
	for _, tc := range []struct {
		name  string
		count int
		limit any
		allow bool
	}{
		{"eight", 8, 8, true},
		{"nine", 9, 10, false},
		{"lower limit", 3, 2, false},
		{"at limit", 2, 2, true},
		{"absent", 1, nil, false},
		{"disabled", 1, 0, false},
		{"string limit", 1, "2", false},
		{"fraction", 1, 1.5, false},
		{"no splits", 0, nil, true},
		{"other scheme", 1, nil, true},
		{"protocol", 1, 1, false},
		{"network", 1, 1, false},
		{"scheme", 1, 1, false},
		{"primary account", 1, 1, false},
		{"secondary account", 1, 1, false},
		{"duplicate", 1, 1, false},
		{"no remainder", 1, 1, false},
		{"null", 1, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := x402.PaymentRequirements{Scheme: "exact", Network: network, PayTo: primary, Amount: "9", Extra: map[string]any{"splits": splits[:tc.count]}}
			kind := x402.SupportedKind{X402Version: 2, Scheme: "exact", Network: network, Extra: map[string]any{"ataCreationSponsored": true}}
			if tc.limit != nil {
				kind.Extra["maxSplits"] = tc.limit
			}
			switch tc.name {
			case "protocol":
				kind.X402Version = 1
			case "network":
				kind.Network = "solana:other"
			case "scheme":
				kind.Scheme = "upto"
			case "other scheme":
				r.Scheme = "upto"
			case "primary account":
				r.Extra["ataCreationRequired"] = true
			case "secondary account":
				r.Extra["splits"] = []map[string]any{{"payTo": splits[0]["payTo"], "amount": "1", "ataCreationRequired": true}}
			case "duplicate":
				r.PayTo = splits[0]["payTo"].(string)
			case "no remainder":
				r.Amount = "1"
			case "null":
				r.Extra["splits"] = nil
			}
			if err := Validate(r, kind); (err == nil) != tc.allow {
				t.Fatalf("allowed %v, error %v", tc.allow, err)
			}
		})
	}
}
