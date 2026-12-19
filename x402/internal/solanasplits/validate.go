// Package solanasplits checks managed payment terms against the platform's supported kind.
package solanasplits

import (
	"errors"
	"strings"

	"github.com/inflowpayai/inflow-go/x402"
	"github.com/x402-foundation/x402/go/v2/mechanisms/svm"
)

// Validate leaves ordinary transfers alone and never authorizes account creation.
func Validate(r x402.PaymentRequirements, kind x402.SupportedKind) error {
	if r.Scheme != x402.SchemeExact || !strings.HasPrefix(r.Network, "solana:") {
		return nil
	}
	if create, ok := r.Extra["ataCreationRequired"]; ok && create != false {
		return errors.New("managed Solana payments require existing token accounts")
	}
	if splits, ok := r.Extra["splits"]; ok && splits == nil {
		return errors.New("Solana splits must be an array")
	}
	if !svm.UsesSplitTerms(r) {
		return nil
	}
	if kind.X402Version != x402.Version || kind.Scheme != r.Scheme || kind.Network != r.Network {
		return errors.New("no matching Solana split capability")
	}
	legs, err := svm.ParsePaymentLegs(r)
	if err != nil {
		return err
	}
	caps := svm.GetSplitCapabilities(kind.Extra)
	caps.AtaCreationSponsored = false
	return svm.AssertWithinCapabilities(legs, caps)
}
