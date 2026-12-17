package buyer

import "context"

type paymentOptionsKey struct{}

// WithPaymentOptions replaces a Method's defaults for this request.
// An empty value clears all defaults. Values are copied; cancellation remains
// controlled by ctx. Client.Do, Client.Prepare and Client.Fulfil use explicit options.
func WithPaymentOptions(ctx context.Context, options PaymentOptions) context.Context {
	return context.WithValue(ctx, paymentOptionsKey{}, copyPaymentOptions(options))
}

func copyPaymentOptions(options PaymentOptions) PaymentOptions {
	if options.Merchant != nil {
		merchant := *options.Merchant
		options.Merchant = &merchant
	}
	return options
}
