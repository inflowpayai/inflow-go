# InFlow Go SDK

Go SDK for accepting and making InFlow payments through MPP and x402.

See the shared [SDK compatibility and support policy](https://github.com/inflowpayai/inflow-specs#sdk-compatibility-and-support)
for supported releases, dependency expectations, and security reporting.

For development checks and reproducible SDK conformance reports, see
[Shared conformance](conformance/README.md).

## Run an example

The [runnable examples](examples/README.md) walk through MPP and x402 payments with separate
buyer and seller programs. They use Sandbox accounts, local HTTP sellers, and the public clients.
Start there for setup commands, required credentials, expected output, subscriptions, and manual
approval waiting or cancellation.

## Using InFlow with the upstream Go SDKs

InFlow Go provides clients for making and accepting payments through InFlow. It uses the
[MPP Go SDK](https://github.com/tempoxyz/mpp-go) and the
[x402 Go SDK](https://github.com/x402-foundation/x402/tree/main/go), but it is not a drop-in
replacement for either library. Adopt the InFlow clients explicitly; changing an import does
not preserve every upstream behavior. You can keep using upstream packages alongside InFlow.

In this guide, **managed payments** are handled through your InFlow account. **External-wallet
payments** are signed by a wallet configured in your application. A **payment credential** or
**payment payload** is the proof your application sends to the seller; obtaining it does not
by itself confirm that the seller accepted the payment. A **hook** is an application callback:
an after-hook runs after a payment payload has been created.

### Adopting the MPP clients

The `mpp/buyer` client asks InFlow to obtain a payment credential rather than signing through
a local wallet. Configure your InFlow account credentials and environment, then use `Fulfil`
to obtain a credential or `Do` to pay an HTTP resource.
The `mpp/seller` client uses an InFlow Seller account to validate and process payments.
See [Managed buyer credentials](#managed-buyer-credentials) or
[Accepting payments](#accepting-payments) for setup and examples.

The following are intentional InFlow behaviors. The comparison applies to `mpp-go v0.13.1`;
[upstream compatibility notes](#upstream-compatibility-notes) link to the relevant source.

| Situation | Upstream MPP Go | InFlow Go | What your application needs to do |
| --- | --- | --- | --- |
| A paid request already uses application authentication | The buyer transport writes the payment credential to the challenge's selected field. | `Do` skips offers whose selected credential field is occupied and rejects the request if no compatible offer remains. | A seller can advertise `Payment-Authorization` to keep application authentication in `Authorization`. |
| A request body cannot be replayed | The transport checks replayability before payment. | `Do` checks replayability before payment. | Supply a working `Request.GetBody` for a request with a body. |
| A seller checks a payment | Intents can expose separate `Validate` and `Broadcast` operations. | The `Method` adapter implements both; Broadcast revalidates before settlement. Direct `Validate`, `Broadcast`, and `Verify` are also available. | Use Validate for an advisory check, then Broadcast to accept payment. A validation result alone does not permit delivery. |
| Your service offers subscriptions | The native helpers can select an intent, but do not call the InFlow request builder for a subscription. | InFlow supports purchasing a subscription and authorizing access under an existing subscription. | Sellers use `seller.Offer.Subscription` with `Protect`. Buyers pass a subscription challenge to `Fulfil`; supply `PaymentOptions.SubscriptionID` only to use an existing subscription rather than purchase one. See [Accepting payments](#accepting-payments) and [Managed buyer credentials](#managed-buyer-credentials). |
| Your application forwards challenges or receipts | Credential echoes cannot represent `description`; receipt formatting omits an empty `extra` object. | InFlow retains its own credential and receipt types. | Use InFlow's codecs when those fields matter. |

To retain upstream HTTP or MCP transports, obtain an InFlow-compatible payment method with
`buyerClient.Method` or `sellerClient.Method`. See [split settlement](#using-upstream-methods-and-split-settlement)
and [MPP over MCP](#mpp-over-mcp) for configuration and behavior differences.

### Composing an x402 client

The `x402` package aliases the upstream V2 payment types, so they can cross the package boundary
without conversion. The `x402/buyer` client adds InFlow-managed payment creation and approval
waiting. It can also use an upstream client supplied through `Options.External` for external-wallet
payments. That client's registered schemes and spending controls remain active.

| Situation | InFlow behavior | What your application needs to do |
| --- | --- | --- |
| Both InFlow and an external wallet can pay | Matching managed requirements take precedence; external signing is the fallback when none match. | Configure `Prefer` for the managed scheme order. Use the upstream client directly for an external-wallet-only flow. |
| An external wallet is supplied to the combined client | Payment selection loads InFlow account capabilities; successful wallet authentication can avoid payment selection. | Supply InFlow authentication for payment fallback; an external wallet does not make combined payment selection anonymous. |
| An application after-hook returns an error | Wrapper hooks propagate it on both payment routes. Upstream x402 Go v2.27.0 discards errors from its own after-hooks. | Register application callbacks through `Options.Hooks` when their errors must reach the caller. Hooks registered on `External` retain upstream behavior. |
| The paid HTTP response is another `402` | `Do` returns it without creating a second payment. It does not run upstream callbacks that update payment state from the seller's response. | Inspect the response before trying another payment. For an external-wallet scheme that requires those callbacks, use the [upstream HTTP client](#application-hooks-and-http-requests) instead of InFlow's `Do`. |

These are wrapper behaviors, not changes to the x402 wire protocol. The upstream after-hook
behavior is visible in its [v2.27.0 client implementation](https://github.com/x402-foundation/x402/blob/go/v2.27.0/go/client.go#L811-L817).
Tracked in [upstream issue #3650](https://github.com/x402-foundation/x402/issues/3650).
See [x402 Buyer](#x402-buyer) for setup and opt-in external-wallet sponsorship.

### Waiting, retrying, and cancelling approvals

An InFlow payment can require a person's approval. `Prepare` creates the payment and returns a
`Payment` object; `Wait` waits for its credential or payload. The two clients intentionally differ in what
a failed wait means. This is an SDK lifecycle choice, not a requirement of MPP or x402.

| Operation | After a failed wait | What your application needs to do |
| --- | --- | --- |
| MPP `Payment.Wait` | The payment object stores the error and attempts approval cancellation for up to five seconds. Later waits return that error. Cancelling any waiter abandons the payment for all waiters. | Do not call `Wait` expecting it to resume. Inspect the outcome before deciding to start another payment. |
| x402 `Payment.Wait` | The approval is not automatically cancelled. A later wait can poll the same transaction. | Keep the handle and call `Wait` with a fresh context to resume, or call `Cancel` to abandon it. Resuming does not guarantee that the server will approve the payment. |
| x402 `Client.Sign` | This one-shot operation attempts approval cancellation for up to five seconds after a failed wait. | Use `Prepare` and `Wait` instead when your application needs to resume waiting. |

For MPP, cancelling the context passed to `Prepare` cancels the payment operation, including
subsequent waiting. Its `WaitTimeout` starts when creation returns, even if `Wait` has not been
called yet. For x402, the preparation context applies only until `Prepare` returns; `WaitTimeout`
starts separately for each new polling attempt. Concurrent x402 waits share the first caller's
polling context. Cancelling a later caller stops only that caller's wait;
cancelling the first stops the shared attempt, but a later
attempt can resume it.

Once an x402 payload is received, the handle retains it and the result of its after-hooks. An
after-hook failure is reported without cancelling the ready payment or rerunning the hook on
another wait. Receiving a payload does not itself prove the seller accepted or settled it.
Neither protocol's cancellation operation reverses a completed payment, and best-effort approval
cleanup can fail. Inspect uncertain outcomes before starting another purchase.

### Checking payment status

Both MPP and x402 Buyer clients expose `PaymentStatus` for a transaction you already created.
Use its original identifier after an uncertain result or when the buyer needs to authenticate a
card. This read is separate from waiting for an MPP credential or an x402 payload: receiving
either does not prove the payment settled.

```go
status, err := client.PaymentStatus(ctx, transactionID, inflow.PaymentStatusOptions{})
if err != nil {
    return err
}
if status.NextAction != nil && status.NextAction.Type == "authenticate_card" {
    // Present this dashboard URL to the buyer without attaching API credentials.
    fmt.Println("Authenticate your card:", status.NextAction.URL)
}
fmt.Println("Payment status:", status.Status)
```

`client` can be either Buyer client; `transactionID` is retained from the original payment.
Each call fetches a fresh snapshot. The SDK returns unfamiliar status and action names unchanged,
does not open action URLs, and does not create, confirm or cancel a payment. Canceling the context
only stops the read. After the buyer finishes authentication, explicitly read the same transaction
again. The absence of `NextAction` does not establish settlement.

There is one HTTP attempt by default. `PaymentStatusOptions{Retries: 1}` allows one retry of the
read; retries are capped at three. Redirects are errors rather than instructions to forward your
credentials. A failed read, including a 404, does not establish whether a prior payment completed
and is not permission to create a replacement purchase. A returned `GENERAL_ERROR` is a successful
status read describing a failed transaction, not an HTTP request failure.

## Package design

One Go module carries one release version. MPP and x402 each have Core, Buyer, and Seller
packages, with shared internal HTTP implementation. Payment clients accept an optional
`http.RoundTripper`; InFlow controls their HTTP redirect and timeout policies. Construction
performs no network activity. Operations load configuration when needed and permit a later
attempt after a failed load.

### TAP Seller verification

Import `github.com/inflowpayai/inflow-go/tap/seller` to verify the InFlow profile of
Visa Trusted Agent Protocol. This optional package uses the Go standard library;
it does not import payment clients or require InFlow account credentials.
Verification recognizes the signing agent. It does not identify the buyer, grant
account access, authorize a purchase, or prove that a payment settled.

```go
verifier := seller.New(seller.Options{})
facts, err := verifier.Verify(ctx, seller.Request{
    Method: request.Method,
    URL: publicRequestURL,
    Headers: request.Header,
    Body: exactBodyBytes,
})
```

`publicRequestURL` is the absolute URL observed by the signer. Build it from trusted
deployment configuration, not arbitrary forwarding headers. Preserve encoded paths,
query order, and exact body bytes. Nil `Body` means absent; a non-nil empty slice
means a supplied empty body and requires signed Content-Digest and Content-Type.
The verifier does not consume an HTTP body stream or modify the supplied request.

`WithVerified(ctx, request, func(Facts) error)` calls the application only after
signature verification and the atomic replay claim succeed. It returns verification,
custom resolver/store, or callback errors to the caller. The application decides
HTTP status and response formatting. See the [runnable HTTP example](examples/tap-seller/)
for body limits, public-origin configuration, successful recognition, and rejection.

The profile accepts one `sig2` Ed25519 signature covering method, authority, path,
and query, plus digest and content type when a body is supplied. It accepts both
`ed25519` and `Ed25519` spellings. Repeated signature parameters use their last value,
in their first position, for both validation and canonical signature reconstruction.
This is not permission to collapse ambiguous repeated HTTP fields or covered components.

Validity is checked when verification starts, with a maximum eight-minute signed
interval. Key retrieval completing after expiration does not cause a second time
check. Cryptographic success precedes replay storage. The default
`MemoryReplayStore` retains key/nonce claims until signature expiry in one process.
Reuse the verifier, and supply a shared atomic `ReplayStore` for multiple processes.
This is not payment idempotency or permanent nonce storage.

`NewVisaKeyResolver` uses Visa's trusted key service, a one-hour fresh cache, a
24-hour outage-fallback window, and a three-second retrieval deadline. Configure
`KeyResolverOptions` to supply a trusted URL, transport, clock, or durations; zero
durations select defaults. A request's key identifier never chooses the URL.
Successful refresh replaces the key set atomically. Unknown keys fail; a failed
refresh can use a matching previously trusted key within the outage window.
Key-set responses are limited to 8 MiB. Returned public-key bytes are independent
copies, so modifying them does not change cached trust.

Concurrent refreshes share one request. As with the Go payment clients' shared
configuration loads, the caller starting it owns its context; cancellation can fail
that refresh for other callers. A waiting caller can cancel without cancelling the
refresh. A later call can retry. Node does not expose this Go context boundary.
Custom resolvers and stores must honor cancellation and support concurrent use.

Inspect `*seller.Error.Code` for `SIGNATURE_INPUT_INVALID`, `CONTENT_DIGEST_INVALID`,
`SIGNATURE_LIFETIME_INVALID`, `SIGNATURE_NOT_YET_VALID`, `SIGNATURE_EXPIRED`,
`KEY_NOT_FOUND`, `KEY_RETRIEVAL_FAILED`, `SIGNATURE_INVALID`, or `NONCE_REPLAYED`.
Context cancellation and custom implementation errors retain their original identity.
Returned facts include the key identifier, normalized algorithm, intent, nonce,
timestamps, and signed component order. Keep any required investigation records
under your application's data-retention policy.

### x402 Core

Import `github.com/inflowpayai/inflow-go/x402` for V2 payment types, InFlow configuration types,
payment identifiers, and sponsorship declarations. Standard payment types are aliases of
`github.com/x402-foundation/x402/go/v2` v2.34.0 types: pass them to upstream APIs without conversions.
Importing this package does not import blockchain signers or framework adapters.

```go
id, err := x402.GeneratePaymentID(x402.DefaultPaymentIDPrefix)
if err != nil {
    return err
}
entry := x402.PaymentIdentifierEntry(x402.DeclarePaymentIdentifier(), id)
payload := x402.PaymentPayload{
    X402Version: x402.Version,
    Extensions: map[string]any{x402.PaymentIdentifier: entry},
}
```

This illustrates the extension field, not a complete signed payment. The declaration advertises
`required: false`. `ReadPaymentIdentifier` and `PaymentIdentifierEntry` return nil for malformed
declarations or invalid identifiers. Entries preserve additional information and schema fields,
without modifying the supplied declaration. Use an empty prefix to generate an unprefixed identifier.

`NormalizeDecimalString` removes insignificant zeroes using string operations; it does not round
amounts or convert them into atomic units. Non-plain notation such as `1e3` is returned unchanged.
The upstream payload and extension maps can contain `json.Number`. InFlow's Buyer preserves exact
JSON numbers when decoding responses and copying values for hooks and callers. Upstream x402 Go
2.34.0's custom JSON decoders convert these numbers to `float64`, even when the caller uses
`json.Decoder.UseNumber`; direct decoding through those types can round large numbers. This is
tracked in [upstream issue #4258](https://github.com/x402-foundation/x402/issues/4258).
String-encoded payment amounts are unaffected.

Managed signing supports exact Solana splits when the platform advertises `extra.maxSplits`
for that network. The limit counts additional recipients beyond the primary, up to eight.
All recipients must have existing token accounts. If no managed offer matches, a configured
external wallet can still sign an eligible offer.

The same upstream version's Solana transaction-version parser rejects `json.Number`, including
valid versions 0 and 1. InFlow converts only those version entries to Go integers before calling
the external signer; other numeric metadata retains its exact representation.
[Upstream PR #4270](https://github.com/x402-foundation/x402/pull/4270) addresses both issues.
When upgrading to a release containing that fix, reassess the two compatibility measures separately:

- Remove the extra number-preserving decoding only after exact-number round-trip tests pass
  without it, including nested payload, extension and requirement metadata.
- Remove the Solana version conversion only after the installed parser accepts `json.Number`
  and the real upstream signer tests pass without the conversion for versions 0 and 1.

Retain the regression tests. A merged upstream PR alone does not establish that the installed
dependency contains its fix.

These types and declarations do not validate signatures, authorize payments, or execute sponsorship.

### x402 Buyer

Import `github.com/inflowpayai/inflow-go/x402/buyer` to obtain managed payments or compose an
external-wallet client from `github.com/x402-foundation/x402/go/v2`. `New` performs no requests.
`Supported` loads the account's supported scheme/network pairs and caches them for one hour.
Concurrent loads share one request; a failed load can be retried.

The combined Buyer client needs an InFlow API key or OAuth access token for that capability lookup:
use [Sandbox](https://sandbox.inflowpay.ai) for testing or [Production](https://app.inflowpay.ai) for
live payments. Supplying an external wallet does not bypass payment selection's lookup. For external-wallet-only
payments without an InFlow account, use the upstream client directly; the opt-in sponsorship
extension below can also be registered on that client.

For wallet-based access to an already-paid resource, register upstream's
`signinwithx.CreateClientExtension(signer)` on the client passed as `External`.
The signer implements upstream `signinwithx.EVMSigner`; it signs authentication messages,
not payments. `Do` invokes registered authentication hooks only when the seller declares their
extension, then makes one authentication request. A successful response avoids payment selection
and approval. If authentication returns another 402, payment selection uses that response's terms
and the configured payment policies. Redirects are not followed. InFlow-managed wallets do not
provide this message signer.

```go
client, err := buyer.New(buyer.Options{
    Options: inflow.Options{
        Environment: inflow.Sandbox,
        APIKey: os.Getenv("INFLOW_API_KEY"),
    },
})
if err != nil {
    return err
}
payment, err := client.Sign(ctx, required, buyer.SignOptions{})
```

`required` is the seller's decoded V2 `PaymentRequired`. `Sign` prefers managed `balance`, then
managed `exact`. Set `Prefer` to change that order. Policies filter candidates before selection.
When several balance assets match, a fresh account balance lookup can select an affordable asset;
an unavailable balance lookup falls back to the first match. InFlow remains the authority on
available funds. Managed signing does not support Permit2.

Circle Gateway offers (`extra.name: "GatewayWalletBatched"`) are excluded from both managed and
external-wallet selection. When every offer requires Gateway, `Sign` and `Do` return a
`*buyer.Error` with code `unsupported-capability` explaining that InFlow does not support Circle Gateway.
`Prepare` rejects a Gateway offer before creating an approval. Other offers in the same response
remain eligible for selection.

For instrument payments, set `buyer.Options.InstrumentID` to an owned card's identifier.
Leave it empty to use the account's primary card. A rejected selection fails without trying a
different card. This option has no effect on balance or blockchain payments. The selection belongs
to the client, as in the Node SDK; create separate clients when callers need different cards.
For automatic selection through `Sign` or `Do`, include `"instrument"` in `Prefer`.
Setting `InstrumentID` alone does not enable that scheme.

Set `External` to a configured upstream client to also pay with a wallet your application
controls. Your application supplies the signer: the wallet's address and functions that produce
signatures, using a local private key or a wallet provider. Registering a signing scheme attaches
it to that upstream client. It does not register a wallet with InFlow, deposit funds, or send
the private key to InFlow. Applications using only InFlow-managed payments do not need it.

`Sign` first selects an InFlow-managed offer. If none matches, it delegates to `External`.
Registering an external signer does not force its use, and a failed managed payment does not
automatically retry with an external wallet. A policy rejection does not bypass the policy by
switching to the external path. `SignOptions.PaymentID` and
`TransactionRequestExtensions` apply to managed signing. The returned `EncodedPayload` preserves
the server's signed encoding; use it directly as `PAYMENT-SIGNATURE`.

#### External-wallet spending controls

The foundation's Go client accepts only tokens recognized by its registered scheme's built-in
token list by default, and caps each payment in those tokens at $1. Recognition uses the network
and token contract, not just its name. These are buyer-client controls, not limits on merchant
prices. They apply to the upstream client supplied as `External`, not to InFlow-managed signing
or `Prepare`. InFlow does not change that client's configuration.

`AllowedAssets` can permit an unlisted token or configure a recognized token explicitly. This
example registers your EVM signer for Arc mainnet and permits its USDC without a spending cap:

```go
import (
    foundation "github.com/x402-foundation/x402/go/v2"
    evm "github.com/x402-foundation/x402/go/v2/mechanisms/evm/exact/client"
)

external := foundation.Newx402Client().
    Register("eip155:5042", evm.NewExactEvmScheme(signer, nil)).
    SetSpendControls(foundation.SpendControls{
        DisableMaxAmountPerPayment: true,
        AllowedAssets: []foundation.SpendControlAsset{
            {
                Network: "eip155:5042",
                Asset: "0x3600000000000000000000000000000000000000",
            },
        },
    })
client, err := buyer.New(buyer.Options{
    Options: inflow.Options{APIKey: apiKey, Environment: inflow.Sandbox},
    External: external,
})
```

Use the `buyer` and `inflow` imports from the managed example above. `signer` is your application's
upstream EVM signer and `apiKey` is your InFlow API key. The combined client still uses InFlow's
capability lookup; for external-wallet-only use without an InFlow account, use the foundation
client directly.

`DisableMaxAmountPerPayment: true` removes the default dollar cap while retaining the token
restriction. Built-in recognized tokens and the listed Arc contract are accepted. To cap that
Arc entry, set its `MaxAmountPerPayment` to `"25000000"`: USDC has six decimal places, so this
is $25. Per-token caps use integer atomic amounts and are optional.

To disable both the token restriction and all foundation spending caps, call
`external.DisableSpendControls()`. `SetSpendControls` replaces the spending-control configuration;
neither method registers a signer or adds support for a payment scheme.

#### Waiting for approval

Use `Select` to choose a managed requirement, then pass a `PaymentRequired` containing that one
requirement to `Prepare`. The returned `Payment` exposes `ApprovalID`, `TransactionID`, `Status`,
`Wait`, and `Cancel`. Preparation creates the transaction once and does not poll.

```go
selected, err := client.Select(ctx, required)
if err != nil {
    return err
}
if selected == nil {
    return errors.New("no InFlow-managed payment option matches this request")
}
selectedRequired := required
selectedRequired.Accepts = []x402.PaymentRequirements{*selected}
pending, err := client.Prepare(ctx, selectedRequired, buyer.SignOptions{})
if err != nil {
    return err
}
waitContext, stopWaiting := context.WithTimeout(ctx, 30*time.Second)
payment, err := pending.Wait(waitContext)
stopWaiting()
```

This example uses `errors`, `time`, and the `x402` package alongside the Buyer client.
`required` is the seller's decoded `PaymentRequired`. A nil selection means no managed option
matches; `Prepare` is for managed payments only. Use `Sign` with a configured `External` client
when you want the external-wallet fallback.

If this wait times out, keep `pending` and call `pending.Wait` with a fresh context to resume the
same approval. To abandon it, call `pending.Cancel` with a live context. A timeout does not imply
that the payment failed or that its approval was cancelled. Each wait attempt has its own
`WaitTimeout` budget, defaulting to fifteen minutes; polling defaults to five seconds.

See [Waiting, retrying, and cancelling approvals](#waiting-retrying-and-cancelling-approvals)
for concurrent waits, after-hook failures, and the difference from MPP's payment lifetime.

#### Application hooks and HTTP requests

Configure application callbacks through `Options.Hooks`. Before-hook errors stop payment creation.
After-hook errors propagate on both managed and external-wallet paths. A failure hook can supply a
replacement payload for one-shot signing, but not for a prepared payment tied to existing approval
and transaction identifiers. Hooks registered directly on the upstream client retain upstream
behavior, including its non-fatal after-hook errors. Callbacks must honor their contexts and support
concurrent operations. Hook inputs are independent copies of payment data.

`Do(request, options)` sends an unpaid request, at most one wallet-authentication retry, and at most
one paid replay. It preserves application
authentication, does not attach InFlow API credentials to the resource request, and never follows
redirects. A nonempty body must have `Request.GetBody`; replayability is checked before signing.
The caller closes the returned response body. `Do` returns a second 402 to the caller rather than
automatically authorizing another payment.

Some external-wallet payment schemes keep state that must be updated after reading the seller's
response. InFlow's `Do` does not call those upstream response callbacks. For those schemes, use
`Newx402HTTPClient(external)` and `WrapHTTPClientWithPayment` from
[`github.com/x402-foundation/x402/go/v2/http`](https://github.com/x402-foundation/x402/blob/go/v2.27.0/go/http/client.go#L148)
instead. That upstream transport calls the scheme's response handlers and applies its own retry
and redirect behavior; InFlow's single-paid-request and no-redirect guarantees do not apply to it.

#### External-wallet sponsorship

EIP-2612 support belongs to the upstream EVM exact signer. Configure its read-contract and typed-data
signing capabilities; the upstream implementation can attach a permit when the seller advertises
EIP-2612 sponsorship and Permit2 allowance is insufficient.

For InFlow's EIP-7702 sponsorship, import the opt-in `x402/buyer/eip7702` package and register its
extension on the upstream client. The main Buyer package does not import its blockchain dependencies.

```go
extension, err := eip7702.New(eip7702.Options{
    Environment: inflow.Sandbox,
    Signer: wallet,
    Consent: confirmDelegation,
})
if err != nil {
    return err
}
external.RegisterExtension(extension)
```

`wallet` implements `eip7702.Signer`; `confirmDelegation` receives the context and delegation
authorization and returns consent or an error. Delegation can persist even if the purchase fails,
so obtain the owner's consent explicitly. The extension only handles advertised exact Permit2
payments. It checks allowance, uses the caller-configured InFlow preparation endpoint, verifies
the exact approval/settlement batch and pinned contracts, and signs only after validating the
operation hash. It never broadcasts. The signer must support concurrent calls and must honor
cancellation. `SignMessage` applies Ethereum's personal-message prefix to the operation hash;
it must not sign the hash as a raw transaction digest.

### x402 Seller

Use `x402/seller` with the upstream x402 `net/http` middleware. InFlow supplies Seller
configuration, priced payment offers, scheme registrations and a facilitator client. The
upstream middleware checks payment, runs your handler and settles a successful response.
You do not need to implement or host a facilitator.

Upstream extensions remain configurable on the resource server: register the Bazaar extension to
enrich discovery metadata, or the Sign-In-With-X extension with application-owned storage to let
previously paid wallets authenticate. Add the corresponding declarations to `RouteConfig.Extensions`.
For request-priced routes, use `RequestPricingServer.Configure` to register extensions and a paywall
provider on the server that handles the request. For example:

```go
Configure: func(server *xhttp.HTTPServer) {
    server.RegisterExtension(bazaar.BazaarResourceServerExtension)
    server.RegisterPaywallProvider(xhttp.NewPaywallBuilder().
        WithNetwork(&xhttp.EVMPaywallHandler{}).
        WithConfig(&xhttp.PaywallConfig{AppName: "Widget Shop"}).Build())
},
```

Here `bazaar` is `github.com/x402-foundation/x402/go/v2/extensions/bazaar`, and `xhttp` is
`github.com/x402-foundation/x402/go/v2/http`. The paywall is a browser-facing payment page, not an
additional payment method. Choose handlers for networks your seller actually accepts.
Builder attribution is opt-in. Sellers use the upstream `buildercode` route declaration.
Managed buyers configure the native extension in buyer options:

```go
client, err := buyer.New(buyer.Options{
    Options: inflow.Options{APIKey: os.Getenv("INFLOW_API_KEY")},
    BuilderCode: buildercode.NewBuilderCodeClientExtension("my_service"),
})
```

Here `buildercode` is `github.com/x402-foundation/x402/go/v2/extensions/buildercode`.
Its constructor accepts up to five service codes containing lowercase letters, digits, or underscores,
each 1–32 characters. Invalid codes panic, so validate user-provided configuration before calling it.
Configure attribution on an external-wallet client with its own `RegisterExtension` method.

Managed payments merge the seller's application code and service codes with the buyer's service
codes before creating approval. Both `Sign` and `Prepare` send that metadata to the payment service;
the returned signed payload is not enriched or re-encoded locally. A payment service that persists
the submitted extensions is required to retain attribution across later retrievals. Older services
that ignore the extensions can still process payments, but do not retain attribution. With no buyer
extension, seller attribution is still forwarded; the SDK never inserts an InFlow buyer code itself.

Exact Solana offers copy `transactionVersions` from the matching network's facilitator capabilities.
The managed buyer forwards those versions unchanged. An external upstream Solana signer negotiates
version 0 or 1 from the advertised list; no field means its version-0 default. Configuring an external
signer does not expand the networks supported by InFlow's managed wallet or facilitator.

Create an InFlow **Seller** account in [Sandbox](https://sandbox.inflowpay.ai) or
[Production](https://app.inflowpay.ai), then create an API key in that dashboard. Set the
matching `Environment`. A Developer account cannot load Seller configuration.

```go
import (
    "context"
    "errors"
    "net/http"
    "os"

    inflow "github.com/inflowpayai/inflow-go"
    "github.com/inflowpayai/inflow-go/x402/seller"
    foundation "github.com/x402-foundation/x402/go/v2"
    xhttp "github.com/x402-foundation/x402/go/v2/http"
    "github.com/x402-foundation/x402/go/v2/http/nethttp"
)

func paidHandler(ctx context.Context, handler http.Handler) (http.Handler, error) {
    options := inflow.Options{Environment: inflow.Sandbox, APIKey: os.Getenv("INFLOW_API_KEY")}
    client, err := seller.New(options)
    if err != nil { return nil, err }
    facilitator, err := seller.NewFacilitator(options)
    if err != nil { return nil, err }
    route, err := client.Route(ctx, seller.RouteOptions{
        AcceptsOptions: seller.AcceptsOptions{Price: seller.PriceSpec{Amount: "$0.01"}},
    })
    if err != nil { return nil, err }
    if len(route.Accepts) == 0 { return nil, errors.New("no payment offers match this route") }
    registrations, err := client.SchemeRegistrations(ctx, seller.RegistrationOptions{})
    if err != nil { return nil, err }
    server := xhttp.Newx402HTTPResourceServer(
        xhttp.RoutesConfig{"GET /api/data": route},
        foundation.WithFacilitatorClient(facilitator),
    )
    for _, registration := range registrations {
        server.Register(registration.Network, registration.Server)
    }
    if err := server.Initialize(ctx); err != nil { return nil, err }
    return nethttp.PaymentMiddlewareFromHTTPServer(
        server, nethttp.WithSyncFacilitatorOnStart(false),
    )(handler), nil
}
```

This protects `GET /api/data`; unmatched routes still reach your handler without payment.
Initialize before starting your HTTP server. The explicit initialization returns configuration
errors to your application instead of delegating startup error handling to the middleware.
Supply a startup context with a deadline. The middleware buffers handler responses and is not a
streaming adapter. It does not settle ordinary authorization payments after a handler error or
panic, and it withholds successful content if settlement fails. It cannot undo work your handler
already performed, so make side effects idempotent using the payment identifier where appropriate.

`New` performs no requests. `Config` loads configuration on demand and caches it for one hour;
`RefreshConfig` forces a refresh. `SignerAddresses` uses the supported-capabilities cache and
matches an exact network before its namespace wildcard. `RefreshSupported` refreshes that cache.
Concurrent loads share a request; cancelling a joining caller stops only its wait. Cancelling
the caller that started the request fails that shared load, and another call can try again.
Returned configuration is independent of the cache. Refreshing configuration does not rebuild
an existing middleware instance: rebuild its offers and registrations when adopting changes.

`Accepts` constructs payment offers without sponsorship declarations. `Route` also checks
sponsorship eligibility. `PriceSpec.Amount` accepts `$0.01`, `0.01 USDC`, or `0.01` with an
explicit `Currency`. `Currency` overrides a currency in the amount string. `USD` selects all
configured stablecoins for balance and blockchain offers. Instrument offers require explicit
`Schemes: []string{"instrument"}` and a USD price. They accept USD 0.50–92233720368547758.07
in whole cents; their wire amount retains the scale advertised by the Seller configuration.
They do not expand USD into stablecoin offers. Amounts allow at most eight decimal places;
conversion rejects nonzero precision loss. `Schemes` and `Networks` filters intersect; nil permits
the default schemes (not instrument or metered `upto`), while an empty slice selects nothing.
The default payment lifetime is 300 seconds.

#### Request-time x402 pricing

Use `seller.ProtectRequest` on an individual protected route when pricing depends on the
request. Reuse facilitator clients and scheme registrations and return a fresh `xhttp.RouteConfig`:

```go
serverOptions := []foundation.ResourceServerOption{foundation.WithFacilitatorClient(facilitator)}
for _, registration := range registrations {
    serverOptions = append(serverOptions, foundation.WithSchemeServer(registration.Network, registration.Server))
}
protected, err := seller.ProtectRequest(seller.RequestPricingServer{Options: serverOptions},
    inflow.RequestPricingOptions{},
    func(r *http.Request, body []byte) (xhttp.RouteConfig, error) {
        price := "0.01 USDC"
        if r.URL.Query().Get("bundle") == "large" { price = "0.02 USDC" }
        return client.Route(r.Context(), seller.RouteOptions{
            AcceptsOptions: seller.AcceptsOptions{Price: seller.PriceSpec{Amount: price}},
        })
    }, handler)
if err != nil { return err }
mux.Handle("GET /api/widgets", protected)
```

The callback resolves once per request, including paid retries. Its complete route retains
metadata, extensions and payment-flow settings. An empty offer list fails closed. Verification,
handler buffering and settlement use upstream `net/http` middleware. Upstream middleware options
can be passed after `handler`. Each request gets an isolated resource server, initialized using
the shared facilitator client's cached capabilities. `RequestPricingServer.Configure` installs
custom payment and HTTP hooks on that server before initialization. Configuration callbacks and
shared scheme implementations must be safe for concurrent requests. Validate a representative
route at startup, as shown in the seller example, to catch configuration errors before serving traffic.
Set `RequestPricingServer.RoutePattern` for Bazaar discovery or route-aware hooks. It uses upstream
x402 syntax, such as `GET /widgets/:id`, rather than Go's `GET /widgets/{id}`. Unmatched requests
return `404` without executing the paid handler. Without a pattern, all requests reaching the
handler are protected; advertising Bazaar without a pattern returns a configuration error.
Handle browser preflight requests in application middleware outside the protected handler.
See [request-pricing input and errors](#request-pricing-input-and-errors) for bounded body access.

### Authorization or upfront payment

`AcceptsOptions.PaymentFlow` selects when the upstream HTTP middleware settles a payment.
Omit it, or use `foundation.PaymentFlowAuthorization`, for the authorization default:
verify payment, run the handler, settle a successful response, then release that response.
Choose this when a failed handler should not incur a payment. Settlement can still fail after
your handler has done work; buffering its response does not undo database writes or other effects.

Choose `foundation.PaymentFlowUpfront` when payment must complete before work starts, such as
an expensive fixed-price computation:

```go
route, err := client.Route(ctx, seller.RouteOptions{
    AcceptsOptions: seller.AcceptsOptions{
        Price:       seller.PriceSpec{Amount: "$0.01"},
        PaymentFlow: foundation.PaymentFlowUpfront,
    },
})
```

Upfront advertises `extra.paymentFlow: "upfront"`. The middleware waits for successful settlement
before calling the handler. Rejection, exhausted pending retries, and an uncertain result prevent
handler execution. It does not call a separate verification endpoint first: InFlow settlement
performs payment verification. Buyers preserve the advertised flow through selection and signing;
they do not need an upfront toggle.

Supported upfront offers are fixed-price `exact` on EVM with EIP-3009 or Permit2, fixed-price
`exact` on Solana, and InFlow `balance` or `instrument` on `inflow:1`. Seller configuration must
advertise the corresponding capability. Instrument remains explicitly selected through `Schemes`.
Metered `upto`, unknown transfer methods, and other networks are not enabled for upfront. Selecting
an unsupported combination returns an error, including when it appears among otherwise valid offers.

After successful upfront settlement, a handler error does not refund the payment. The middleware
preserves the payment receipt on an error response and does not settle a second time for that
execution. A panic is rethrown; if you want an HTTP error response, install recovery outside the
payment middleware and preserve its receipt header. Without recovery, the HTTP server may close
the connection rather than deliver the receipt.

Retries reuse the payment and its identifier. Payment deduplication is not fulfillment deduplication:
a repeated paid request can run your handler again. Make fulfillment idempotent and retain the
payment identifier and application result so a retry does not create another purchase or duplicate
work. Do not automatically buy another payment after a timeout or handler error.

For a route offering MPP and x402, select the matching protocol handler as an alternative; do not
stack two payment middlewares so that both payments are required. This option controls only x402.
The [runnable x402 seller](examples/x402-seller/README.md) supports both flows.

#### Metered payments

Metered `upto` payments require explicit selection. Import the upstream implementation only in
applications that need it; fixed-price sellers do not compile Ethereum packages through InFlow's
seller package. This is a Go setup difference from Node's dynamically loaded optional EVM package.

```go
import upto "github.com/x402-foundation/x402/go/v2/mechanisms/evm/upto/server"

offers, err := client.Accepts(ctx, seller.AcceptsOptions{
    Price: seller.PriceSpec{Amount: "0.10 USDC"},
    Schemes: []string{"upto"},
})
if err != nil { return err }
registrations, err := client.SchemeRegistrations(ctx, seller.RegistrationOptions{
    Schemes: []string{"upto"},
    MeteredScheme: upto.NewUptoEvmScheme(),
})
if err != nil { return err }
```

Use `offers` as the route's `Accepts`, and register the returned schemes as in the full example.
Check for no offers before starting. Configuration must advertise the asset's Permit2 capability
and the network's metered proxy and facilitator address. Selecting an available metered scheme
without supplying `MeteredScheme` returns an error rather than silently skipping its registration.

The advertised price is the buyer's authorized maximum. In your handler, call
`nethttp.SetSettlementOverrides(w, &foundation.SettlementOverrides{Amount: "123"})` before writing
the response to charge 123 atomic units of the selected asset. Choose an integer amount between
zero and the authorized maximum; without an override, settlement uses that maximum. This path
uses an external blockchain wallet, not InFlow-managed Permit2 signing.

#### Payment response caching

The upstream x402 HTTP middleware owns payment-response cache headers. In x402 Go v2.28.0,
its helper can mistake `private` inside a quoted extension value such as
`example="a, private, b"` for a real directive, leaving a receipt response without the intended
private cache policy. See [upstream issue #3747](https://github.com/x402-foundation/x402/issues/3747).
Explicitly include an unqualified `private` directive in `Cache-Control` on affected handler
responses. InFlow does not replace the upstream cache parser.

#### Sponsorship and facilitator access

Set `RouteOptions.AssetTransferMethod` to `"permit2"` to select compatible Permit2 offers.
Balance offers remain available unless filtered out. `Route` declares EIP-2612 sponsorship only
when every Permit2 offer supplies the required token metadata and the refreshed facilitator
capabilities agree. Otherwise it checks explicit InFlow EIP-7702 sponsorship support. Missing
capability information never implies support. Use separate routes for incompatible tokens.
For multiple facilitators, put InFlow first for routes whose sponsorship it advertises; the
upstream middleware selects the first facilitator claiming a scheme/network pair.

`NewFacilitator` requires an API key and implements upstream `FacilitatorClient` directly.
`NewAnonymousFacilitator` explicitly sends no credentials, even if options contain them. Anonymous
facilitation does not load Seller configuration and cannot settle InFlow balance payments.
`Verify` and `Settle` accept the upstream interface's JSON byte slices. Verification does not
settle. False verification or settlement results remain false results; unrelated HTTP failures
remain `inflow.APIError`. Only the recognized Permit2 allowance response is normalized from
HTTP 412 into a verification result.

The facilitator decodes `EXTENSION-RESPONSES` into upstream's `ExtensionResponses` field for
seller hooks, including the recognized HTTP 412 response. Missing or malformed metadata is
ignored without changing verification or settlement results. This metadata is excluded from
serialized buyer receipts; it is separate from the receipt's ordinary `Extensions` field.

The facilitator preserves a valid payment identifier or derives one from the transaction ID,
serialized transaction or signature. If none exists, it hashes the compact JSON payment data;
retain the same payload bytes for verification and settlement in that fallback case. Requests
preserve unknown payload fields and extensions. Only HTTP 409 `idempotency_pending` retries:
five total attempts, reusing the same request, with a cancellable delay of up to five seconds.
Other failures do not trigger automatic payment retries. Cancellation stops waiting; it does
not prove that an already submitted payment was reversed.

### Shared configuration and errors

The protocol clients accept `inflow.Options`. Set `Environment: inflow.Sandbox` for testing;
the default is production. `BaseURL` overrides the environment address for a private deployment
or local testing. Configure one of `APIKey`, an `APIKeyProvider` callback, or an `AccessToken`
callback. Omit all three for anonymous requests to endpoints that permit them.
`APIKeyProvider` returns the API key to send in `X-API-Key`; its result is not cached.
The callback receives the request context,
runs for each attempt, and must support concurrent calls and cancellation. Its errors return
unchanged to the caller.

`Timeout` defaults to 30 seconds per attempt, including token retrieval and response-body reading.
An earlier deadline on the operation's context takes precedence. Custom transports must honor
that context and must not follow redirects; the SDK does not forward requests to redirect targets.
API request and response bodies are limited to 8 MiB.

Use `errors.As` to inspect `*inflow.APIError` for the server's error code, message, HTTP status,
request identifier, and diagnostic response. Credential headers and recognized credential fields
are redacted from error diagnostics. Transport failures have HTTP status zero; cancellation and
deadlines support `errors.Is`. Error diagnostics can still contain application data and are not
a substitute for an application's logging policy.

HTTP request methods are internal. Protocol operations choose their retry policy explicitly;
the shared transport performs no retries by default. Cancelling a request context stops local
work, but does not itself cancel a server-side approval or reverse a payment.

## MPP integration design

The integration uses `github.com/tempoxyz/mpp-go` protocol primitives, with InFlow-owned HTTP handling and payment lifecycle orchestration. It does not fork the upstream library.

### Payment data and codecs

Import `github.com/inflowpayai/inflow-go/mpp` to read payment challenges, credentials, and receipts.
For a protected resource's response, pass `response.Header.Values("WWW-Authenticate")` to
`mpp.ParseChallenges`. It accepts repeated and combined headers, preserves challenge order, and
ignores unrelated authentication schemes such as Bearer. A malformed Payment challenge returns
`*mpp.CodecError`; it is not silently removed from the result.

`Challenge.Request` and `Challenge.Opaque` retain the issuer's encoded strings. Keep those values
unchanged when echoing a challenge in a credential: decoding and re-encoding them can change the
seller's challenge binding. Optional challenge fields use pointers so omission and an explicitly
empty value remain distinct.

```go
request := mpp.ChargeRequest{
    Amount: "10.5",
    Currency: "USDC",
    MethodDetails: &mpp.InflowMethodDetails{Rail: "balance"},
}
if err := request.Validate(); err != nil {
    return err
}
encodedRequest, err := mpp.Encode(request)
```

`ChargeRequest`, `SubscriptionRequest`, `TempoRequest`, and `TempoPayload` provide native shape
validation. This does not establish that an account supports a currency or rail, or that a proof
is valid. Amounts are strings: InFlow amounts use decimal units; Tempo amounts use integer base
units. Request encoding sorts keys and omits null object members, matching InFlow's request
encoding. Use strings for exact monetary values; general numeric inputs use binary64 semantics.

`DecodeCredential` and `EncodeCredential` preserve payload values, including nulls and large
integers decoded as `json.Number`. `DecodeReceipt` and `EncodeReceipt` preserve InFlow settlement
fields and arbitrary top-level method extensions in `Receipt.Extensions`. Extensions cannot
overwrite the receipt's named fields. These functions take or return the base64url value alone,
without a `Payment ` prefix. Decoding checks structure, not payment validity or settlement.

Codecs accept at most 64 KiB of encoded data per value or header. Errors identify the invalid
artifact without copying credential contents into the message. The MPP package compiles only the
upstream protocol-primitives package and the Go standard library; it does not import the upstream
server, blockchain clients, or Redis integration.

### Managed buyer credentials

Use `mpp/buyer` to obtain a credential for a seller's challenge. The client supports InFlow
charge and subscription challenges and Tempo charge challenges. `Fulfil` and `Prepare` send
payment requests to InFlow; they do not sign locally or send the credential to the seller's resource.

```go
client, err := buyer.New(buyer.Options{
    Options: inflow.Options{
        Environment: inflow.Sandbox,
        APIKey: os.Getenv("INFLOW_API_KEY"),
    },
})
if err != nil {
    return err
}
credential, err := client.Fulfil(ctx, challenge, buyer.PaymentOptions{})
```

Import `github.com/inflowpayai/inflow-go/mpp/buyer` alongside the root `inflow` package.
The challenge comes from `mpp.ParseChallenges`. Keep its encoded request and opaque fields intact.
For an InFlow instrument charge, `PaymentOptions.InstrumentID` selects an owned card; leave it empty
to use the primary card. A rejected selection fails without choosing another card. For access under an existing
InFlow subscription, supply `PaymentOptions.SubscriptionID`; that calls subscription authorization
instead of creating another purchase. Tempo requires no per-call selector.

For a separate creation and waiting step, call `Prepare`, then `payment.Wait(ctx)` or
`payment.Cancel(ctx)`. `TransactionID()` and `ApprovalID()` expose the initial response identifiers.
Concurrent waits share one polling sequence and result; each successful wait receives its own
decoded credential. Cancelling a wait abandons that payment for every waiter, not other payments
using the same client. A completed result remains available on the handle.

`PollInterval` defaults to five seconds; the server's `retryAfterSeconds` takes precedence, including
zero. `WaitTimeout` defaults to fifteen minutes after creation returns. It includes time before
`Wait` and time spent making polling requests. The context passed to `Prepare` owns the operation;
keep it alive until waiting or cancellation finishes.

When an unfinished payment fails or is cancelled, the SDK attempts cancellation of its known
approval and waits up to five seconds for that attempt. This cleanup uses a separate context so an
already-cancelled payment context does not prevent it. Cleanup failure never replaces the payment
error. Explicit `Cancel` returns the cleanup error, or its own caller context error if that caller
stops waiting. No approval can be cancelled when creation ends without receiving its identifier.
Cancelling subscription authorization does not cancel the subscription, and cancelling a completed
payment does not reverse it.

Use `errors.As` with `*buyer.Error` for payment failures. Its `Code` distinguishes cancellation,
pending timeout, platform rejection, expiry, malformed responses or credentials, and unsupported
methods. `Problem` retains the platform's problem JSON. Cancellation and timeout support
`errors.Is` with the corresponding context error. HTTP failures retain `*inflow.APIError`.
Creation, authorization, polling, and cleanup requests make one attempt each; the SDK does not
replay a payment workflow after an uncertain network outcome.

### Payment-aware HTTP requests

`client.Do(request, paymentOptions)` sends a resource request. On a `402`, it selects the first
eligible MPP challenge in the server's order. After approval it sends one paid retry. Use `Fulfil` or
`Prepare` when your application needs to choose a particular challenge itself. Close the returned
response body, just as with `http.Client.Do`. InFlow API authentication is not sent to the resource.

```go
request, err := http.NewRequestWithContext(ctx, http.MethodGet, resourceURL, nil)
if err != nil {
    return err
}
request.Header.Set("X-AEP-API-Key", serviceAPIKey)
response, err := client.Do(request, buyer.PaymentOptions{})
if err != nil {
    return err
}
defer response.Body.Close()
```

To review each purchase, configure the client once. This example accepts only one-time InFlow
charges up to 5 USDC or 5 USDT. Supply your application's `review` function to decide whether
to request a credential from InFlow.

```go
client, err := buyer.New(buyer.Options{
    Options: inflow.Options{Environment: inflow.Sandbox, APIKey: os.Getenv("INFLOW_API_KEY")},
    Methods: []buyer.MethodPolicy{{
        Method: mpp.MethodInflow, Intent: mpp.IntentCharge,
        Limits: buyer.MethodLimits{Currencies: []string{"USDC", "USDT"}, MaxAmount: "5.00"},
    }},
    OnChallenge: func(ctx context.Context, offer mpp.Challenge) (bool, error) {
        return review(ctx, offer)
    },
})
if err != nil { return err }
```

`Do` skips unlisted method and intent pairs and offers outside their [limits](#optional-buyer-method-limits).
If no offer passes the policy, `Do` returns a `buyer.Unsupported` error without asking for approval.
If the seller offers 6 USDC and then 4.50 USDT, only the second reaches `OnChallenge`.
Return `false, nil` to receive the original unpaid 402 with its body open. No other offer is tried.
An error stops the request. Returning `true, nil` continues through InFlow approval. Free requests
and approval polls never prompt. The callback receives a copy and may run concurrently.

Omit `Methods` to allow all supported pairs. An empty slice allows none. List each pair once,
with or without limits. Allow `inflow/subscription` separately without charge limits and supply
`PaymentOptions.SubscriptionID` to authorize an existing subscription. The client copies the
policy at construction. Omitting `OnChallenge` skips application review.

MPP sends its credential in the challenge's selected header, defaulting to `Authorization`.
A seller can advertise `header="Payment-Authorization"` while application authentication stays
in `Authorization`. `Do` skips offers whose credential field is already occupied; if no supported
offer avoids the conflict, it returns `ErrAuthorizationConflict` before payment. URL credentials
also conflict with an offer using `Authorization`. Separate application headers and cookies are
preserved. Ordinary non-402 responses pass through without a payment attempt. The SDK does not
move application credentials to another header.

A request with a body must supply a working `GetBody` before payment starts. `http.NewRequest`
provides it for `strings.Reader`, `bytes.Reader`, and `bytes.Buffer` inputs. The SDK does not buffer
an arbitrary streaming body. It closes an intermediate `402` body without draining it and does
not modify the caller's headers or `GetBody`. The resource transport is `Options.Transport`;
`Options.Timeout` applies to each resource exchange, including response-body reading.

Neither the initial nor the paid request follows redirects. A paid response of `401`, `402`,
or another failure status is returned as-is; it does not initiate another payment. A network
failure after submitting a credential can leave the payment outcome unknown. The SDK does not
retry that request or attempt to reverse payment. Inspect the result before retrying in your
application. `Payment-Receipt`, when supplied by the seller, remains on the response for decoding
with `mpp.DecodeReceipt`.

### Accepting payments

Import `github.com/inflowpayai/inflow-go/mpp/seller` and create a client with an API key from an
InFlow **Seller** account: [Sandbox](https://sandbox.inflowpay.ai) for testing or
[Production](https://app.inflowpay.ai) for live payments. A Developer key does not authorize
Seller configuration, validation, or broadcast.

```go
client, err := seller.New(inflow.Options{
    Environment: inflow.Sandbox,
    APIKey: os.Getenv("INFLOW_API_KEY"),
})
if err != nil {
    return err
}
handler, err := client.Protect(seller.Route{
    Realm: "api.example.com",
    SecretKey: os.Getenv("MPP_SECRET_KEY"),
    Offers: []seller.Offer{{Charge: &mpp.ChargeRequest{
        Amount: "0.01",
        Currency: "USDC",
    }}},
}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
    w.Write([]byte("paid response"))
}))
if err != nil {
    return err
}
mux.Handle("/paid", handler)
```

Use a private, high-entropy `MPP_SECRET_KEY`, separate from the InFlow API key. Changing
the signing key without an overlap invalidates outstanding challenges. `Realm` identifies
the protected service. `Lifetime` defaults to five minutes.

For routine rotation, keep the old `Route.SecretKey` and set `Route.PreviousSecretKey`
to the new key on every instance first. Once all instances accept both keys,
roll out the new `SecretKey` with the old key in `PreviousSecretKey` for verification.
Only `SecretKey` signs challenges. After the last old signer stops, wait until all
its challenges expire, then clear `PreviousSecretKey`.

An `Offer` selects exactly one of `Charge`, `Subscription`, or `Tempo`. Use multiple offers to
advertise alternative prices or payment methods. InFlow offers obtain their recipient from the
Seller account and select an advertised currency/rail combination. If multiple rails are available,
set `MethodDetails.Rail`; required instrument identifiers must also be provided. Subscription
requests include their recurring terms. Tempo requests specify the token address and recipient;
their method details default to `feePayer: false` and `supportedModes: ["pull"]`.

`Protect` returns an ordinary `http.Handler`. Without a payment it returns a `402` challenge.
It verifies the echoed challenge signature, expiry, realm, opaque data, and configured offer before
requesting platform validation or broadcast. It then sets `Payment-Receipt` and runs the
application handler. Payment happens **before** the handler: a handler failure does not reverse it.
The response is not buffered, so the handler can stream normally after payment succeeds.

If validation or broadcast returns a payment problem with an HTTP error status,
`Protect` returns that status and Problem Details body with `Cache-Control: no-store`.
It does not serve paid content, emit a successful receipt, or offer a new purchase.
For example, pending settlement can return `503`; keep the original transaction and
credential when checking its status or retrying. Malformed problems and other
verification errors return a generic `502` without issuing another payment challenge.

Instrument receipts must identify the `inflow` method and the original challenge. A mismatched
receipt prevents the paid handler from running; it does not reverse a payment or authorize a retry.

Paid responses include `Cache-Control: private` so shared caches must not reuse them for other
users. `Protect` preserves your handler's other cache directives and adds `private` when necessary.
This does not prohibit browser-local caching; set `Cache-Control: no-store` in your handler when
responses must not be stored.

Place application authentication outside this handler. Set `Route.Header` to `"Payment-Authorization"`
when application authentication uses `Authorization`; leaving it empty uses `Authorization` for
payment. The selected header is signed into each challenge and checked on receipt. `CanOffer` filters
which configured offers are advertised. It is not access control and does not revoke credentials
already issued for a matching offer. Optional `Opaque` is an encoded value signed into the
challenge; use distinct values when otherwise identical offers must not be interchangeable across
routes. `Protect` does not bind the HTTP request body to payment. Use body-aware request pricing
when the credential must be bound to the submitted bytes.

#### Request-time MPP pricing

`client.ProtectRequest` resolves a fresh `Route` once per request before validating payment:

```go
handler, err := client.ProtectRequest(inflow.RequestPricingOptions{},
    func(r *http.Request, body []byte) (seller.Route, error) {
        price := "0.01"
        if r.URL.Query().Get("bundle") == "large" { price = "0.02" }
        return seller.Route{
            Realm: "api.example.com", SecretKey: os.Getenv("MPP_SECRET_KEY"),
            Offers: []seller.Offer{{Charge: &mpp.ChargeRequest{Amount: price, Currency: "USDC"}}},
        }, nil
    }, paidHandler)
if err != nil { return err }
mux.Handle("GET /api/widgets", handler)
```

The returned route supports the same offers, opaque binding and lifetime as `Protect`.
A credential for a different resolved price is not validated or broadcast. Keep pricing stable
between an unpaid request and its paid retry; volatile quotes need application-managed stability.
With `MaxBodyBytes` enabled, the challenge also binds the exact body bytes using MPP's digest.

#### Request-pricing input and errors

MPP and x402 callbacks receive a cloned request for metadata and an optional body byte slice.
The default `MaxBodyBytes: 0` leaves the body unread; set a positive limit, such as `2 << 20`,
to inspect it. The original bytes remain available to the application handler. An oversized
body returns `413`; a body-read error returns `400`. Pricing or route-construction errors return
a generic `500` with no payment challenge or handler execution. `OnError` can receive the
original error for application diagnostics; the SDK does not log it or expose it to buyers.

Callbacks must honor `r.Context()` and be safe for concurrent requests. Return fresh route values
instead of mutating shared offers. x402 body access supplies pricing
input, not a cryptographic body binding. The selected x402 scheme still governs payment proof.

#### Direct MPP operations

For custom integrations, `Prepare` resolves a typed offer without minting a challenge. `Validate`
performs the non-consuming platform check, `Broadcast` performs the terminal payment operation,
and `Verify` validates then broadcasts. These direct methods do not establish that a credential
belongs to your HTTP route: that local signature and route check belongs to `Protect`, or to your
own protocol integration. Inspect `*seller.Error` for capability failures or rejected payment;
`Problem` preserves the platform's problem JSON. Transport and account-role failures remain
`*inflow.APIError`.

Configuration loads on demand. `Load(ctx)` performs an explicit startup check; concurrent callers
share the active load and successful results remain cached. A failed load permits a later attempt.
The caller initiating a shared load owns its request context; cancellation can fail that shared
attempt, while another call can retry. Cancelling a waiting caller does not cancel the owner's load.

Configuration and validation allow up to three transient retries. Broadcast retries are enabled
only when configuration advertises idempotency keys, and reuse one key throughout that operation.
Pass a stable key to `Broadcast` when explicitly retrying an uncertain outcome; an empty key
generates a fresh one. Without advertised idempotency support, broadcast makes one attempt.
Never retry the entire protected application request solely because its response was lost.

### Accepting Stripe Shared Payment Tokens

Use `seller.Offer{Stripe: &seller.StripeOffer{Amount: "1.25"}}` with the same `Prepare`
and `Protect` APIs. `Amount` is a decimal USD string: the SDK converts `"1.25"` to
`"125"` cents without rounding. Supported prices range from USD 0.50 to 999999.99.

Your InFlow Seller account must have Stripe connected and advertise Stripe charge support.
The authenticated Seller configuration supplies the business profile and accepted payment methods
(such as card and Link). The application does not supply a Stripe secret key or override those
settings. See the [runnable Stripe example](examples/mpp-seller/README.md#stripe-shared-payment-tokens).

An external Buyer supplies a Shared Payment Token. The InFlow Go Buyer does not create these
tokens; this is Seller acceptance, not Buyer token creation or subscription support. A payer need
not have an InFlow identity. The SDK preserves a supplied source and sends an empty source when
it is omitted, as required by the InFlow API.

`ExternalID` is optional; use a pointer to distinguish an omitted reference from an empty one.
When supplied by the Seller, the credential must repeat it exactly. `Metadata` allows up to
45 string entries, with nonblank keys of at most 40 characters and values of at most 500.
Keys cannot contain brackets or use the reserved names `externalId`, `inflowMppTransactionId`,
`mppChallengeId`, `mppIntent`, `mppMethod`, or `stripeNetworkProfile`. `Description` and `Recipient`
are optional request fields; they do not replace the configured Stripe business profile.

`Protect` checks the signed challenge and route terms before forwarding the token to InFlow.
Validation does not consume the payment; broadcast performs processing. Only a successful receipt
for the same Stripe challenge releases the handler. Pending processing and rejected or mismatched
receipts remain failures. The SDK neither decrypts tokens nor calls Stripe directly.

InFlow's Stripe Seller integration delegates processing to InFlow and does not add a Stripe
library. General MPP transport and lifecycle differences are listed below.

### Visa CARD payments

CARD is a one-time USD payment using an encrypted Visa credential. It is not a Stripe Shared
Payment Token, nor the `inflow` instrument rail. The Seller accepts it with:

```go
offer := seller.Offer{Card: &seller.CardOffer{Amount: "1.25"}}
```

Pass this offer to `Prepare` or `Protect`. The price is decimal USD, from 0.50 to 999999.99;
the wire challenge contains integer cents. Authenticated Seller configuration must advertise
CARD and supplies the merchant, recipient, accepted networks and public encryption key. Route
options cannot replace these settings. `Description`, `ExternalID` and `BillingRequired` are
optional pointers; an empty reference and an explicit false billing requirement are preserved.

The Buyer supplies the purchase merchant and optionally a linked card:

```go
response, err := client.Do(request, buyer.PaymentOptions{
    Merchant: &buyer.CardMerchant{
        Name: "Example Store", URL: "https://store.example", CountryCode: "US",
    },
    InstrumentID: linkedCardID,
})
```

Supplying `Merchant` selects CARD offers rather than falling back to another payment method.
Omit `InstrumentID` to use the account's primary instrument. InFlow checks ownership, Visa
eligibility and a valid USD allowance; the SDK does not select another card when those checks fail.
The merchant context does not override the signed challenge or registered merchant details.
`Prepare` and `Fulfil` accept the same options. CARD does not support subscription authorization.

The Buyer obtains an encrypted credential through the ordinary approval and polling flow, checks
the complete returned challenge, and forwards the credential unchanged. Readiness is not settlement.
The Seller checks its signed route terms, validates through InFlow, then broadcasts; only a successful
CARD receipt for that challenge permits delivery. Neither side decrypts the payload. Optional billing
fields, extensions and source are preserved. An omitted source becomes an empty string only in the
Seller's platform request, so an external payer does not need an InFlow identity.

See the [CARD Seller example](examples/mpp-seller/README.md#visa-card) and
[CARD Buyer example](examples/mpp-buyer/README.md#visa-card). InFlow Go forwards encrypted CARD
credentials to InFlow for verification and settlement; the application does not need a
card-processing dependency.

### Upstream compatibility notes

These notes apply to [mpp-go v0.13.1](https://github.com/tempoxyz/mpp-go/tree/v0.13.1).
InFlow can supply payment methods to upstream HTTP and MCP transports. Its existing `Do`,
`Fulfil`, `Validate`, `Broadcast`, and `Protect` entry points remain available.

1. **Credential fields.** InFlow keeps its own `Challenge` and `Credential` types because upstream's
   `ChallengeEcho` cannot hold `description`. The buyer method forwards the original description to
   InFlow when requesting approval. A credential returned through the upstream interface cannot echo
   that description; use InFlow's own credential APIs when retaining it is required. Encoded request
   and opaque values, payload numbers, and source are preserved at the adapter boundary.
   [Upstream types](https://github.com/tempoxyz/mpp-go/blob/v0.13.1/pkg/mpp/challenge.go).

2. **Authentication headers.** Omit `header` to use `Authorization`, or advertise `Payment-Authorization`
   explicitly. Other explicit values are invalid on both buyer paths. InFlow preserves the selected
   header through its codecs, platform requests, and upstream adapters. `Do` uses it without replacing existing
   application credentials. Configure `Route.Header` for InFlow's seller middleware, or the native
   header option when using upstream middleware.

3. **Subscription entry points.** Upstream `Charge`, its HTTP middleware, and MCP `Charge` can select
   an explicit intent. For a subscription they build a generic request instead of using the prepared
   InFlow subscription offer, so setting `ChargeParams.Intent` is not enough. An InFlow subscription
   method supports upstream's explicit credential lifecycle. Use `Protect` with `Offer.Subscription` to advertise a
   subscription over HTTP. Buyers select `Method("inflow", "subscription", options)`; an existing
   subscription is selected with `PaymentOptions.SubscriptionID`.
   The [upstream request builder](https://github.com/tempoxyz/mpp-go/blob/v0.13.1/pkg/server/server.go#L630)
   omits the billing period and expiry for subscriptions. [mpp-go #430](https://github.com/tempoxyz/mpp-go/issues/430)
   requests a way for methods to supply those terms over HTTP and MCP.

4. **Transport behavior belongs to the selected transport.** InFlow's `Do` makes one paid retry.
   Upstream HTTP defaults to three; select `WithMaxRetries(1)` for one payment attempt. Upstream MCP
   allows up to three paid retries and reuses credentials for the same challenge except following an
   invalid-payload rejection. Its `OnPaymentRequired` callback can decline a payment before an InFlow
   approval is created. A different payable challenge can start another approval unless the transport
   stops for reconciliation or the caller declines it. An `invalid-challenge` problem returned after
   payment stops the native retry rather than paying a fresh offer; MCP returns a `ReconciliationError`
   carrying the submitted credential. Neither transport makes application fulfillment idempotent.

5. **Payment followed by a handler error.** Both seller integrations settle before running the protected
   handler. An application error cannot undo that payment. InFlow's `Protect` includes the receipt on
   the error response; upstream HTTP middleware emits it only for a successful 2xx response. Upstream
   handlers can read `server.ReceiptFromContext` and retain the settlement reference for recovery.
   Do not interpret a missing receipt on an error response as proof that no payment occurred.
   [Upstream middleware](https://github.com/tempoxyz/mpp-go/blob/v0.13.1/pkg/server/middleware.go).

6. **Spending controls.** InFlow `buyer.MethodLimits` interprets amounts by payment method: InFlow
   currency units, Tempo base units, or CARD cents. Native `WithMaxPayment` and `WithAuthorize`
   are separate transport options that read an atomic integer amount and a currency from the
   challenge. In mpp-go v0.13.1, an InFlow price of `"1.01"` fails before authorization and
   `"1"` counts as one raw unit. Keep InFlow decimal prices unchanged and use `MethodLimits`.
   If the first HTTP offer exceeds `WithMaxPayment`, mpp-go can pay a later offer within
   the limit. TypeScript's `mppx` stops instead. See [mpp-go #426](https://github.com/tempoxyz/mpp-go/issues/426).
   For upstream MCP, use registered method limits and `OnPaymentRequired`.

7. **Offer ordering.** Native HTTP Seller middleware considers `Accept-Payment` when ordering its
   offers. InFlow `Protect` advertises offers in the configured order after applying `CanOffer`.
   Set that order explicitly if the first offer matters to your Buyer.
   [mpp-go #429](https://github.com/tempoxyz/mpp-go/issues/429) requests a public way to apply
   the same Buyer preferences to challenges created outside the native middleware.

### Using upstream methods and split settlement

Given initialized InFlow buyer and seller clients, create upstream-compatible methods:

```go
buyerMethod, err := buyerClient.Method(mpp.MethodInflow, mpp.IntentCharge, buyer.PaymentOptions{})
if err != nil { return err }
httpClient, err := mppclient.NewHTTPClient(
    []mppclient.Method{buyerMethod},
    mppclient.WithMaxRetries(1),
)
if err != nil { return err }
_ = httpClient // Use Do/Get for paid HTTP requests.

sellerMethod, err := sellerClient.Method(ctx, seller.Offer{
    Charge: &mpp.ChargeRequest{Amount: "0.01", Currency: "USDC"},
})
if err != nil { return err }
payment, err := mppserver.New(sellerMethod, "shop.example", secretKey)
if err != nil { return err }
```

Pass `mppclient.WithOrderChallenges` to the upstream HTTP client when your application needs to
filter or reorder payable offers. Its callback receives candidates after method matching, including
InFlow's configured method limits. Returning no candidates declines payment; returning an error
stops the request before creating an approval. For example, returning `candidates[1:]` prefers the
second candidate when at least two are available. Use the ordinary, unpaid `http.Client` for a
request that must inspect a 402 without authorizing payment.

Here `mppclient` and `mppserver` refer to `github.com/tempoxyz/mpp-go/pkg/client` and
`github.com/tempoxyz/mpp-go/pkg/server`. `secretKey` is a stable signing secret of at least 32 bytes,
not the InFlow API key. `Method(ctx, offer)` loads seller configuration and fixes the offer's payment
terms. Create a method for each priced offer. Pass only transport information such as `Description`,
`Body`, `Meta`, and `MppxScope` in upstream `ChargeParams`; price, currency, recipient, external-ID,
and Tempo payment overrides are rejected rather than silently ignored.

For a buyer request that needs a particular instrument, attach payment options to its context:

```go
ctx := buyer.WithPaymentOptions(request.Context(), buyer.PaymentOptions{
    InstrumentID: instrumentID,
})
response, err := httpClient.Do(request.WithContext(ctx))
```

`instrumentID` is the selected InFlow instrument's UUID. The same helper accepts `Merchant` for
CARD requests or `SubscriptionID` for an existing subscription. Without this helper, the method's
constructor options apply. Supplying options replaces the entire default value; an empty
`buyer.PaymentOptions{}` clears all defaults. Merchant values are copied when attached, and
concurrent requests keep independent options. Invalid options fail before payment creation.
Cancellation and deadlines use the request context. `Client.Do`, `Client.Prepare`, and `Client.Fulfil`
calls use their explicit options argument instead of this context value.

### Optional buyer method limits

Attach limits to each payment method when registering it with the upstream client:

```go
buyerMethod, err := buyerClient.Method(mpp.MethodInflow, mpp.IntentCharge,
    buyer.PaymentOptions{}, buyer.MethodLimits{
        MaxAmount: "0.50",
        Currencies: []string{"USDC"},
        ExpectedRecipients: []string{sellerID},
    },
)
if err != nil { return err }
```

`sellerID` is the intended InFlow seller's UUID. This method accepts charges up to 0.50 USDC
from that seller. The upstream client skips offers outside those limits. The method checks again
before creating a credential, including when called without the HTTP transport. These are
per-payment limits, not cumulative budgets or limits on a recurring subscription.

| Method | Amount limits | Other restrictions |
|--------|---------------|--------------------|
| InFlow charge | `MaxAmount` in decimal currency units; requires `Currencies` | `Currencies`, `ExpectedRecipients` (seller UUIDs) |
| CARD charge | `MaxAmount` in USD, or `MaxAtomicAmount` in cents | Amount limits only |
| Tempo charge | `MaxAtomicAmount` in token base units, or `MaxAmount` with `MaxAmountDecimals`; either requires `Currencies` | Token addresses in `Currencies`, `AllowedChainIDs`, `ExpectedRecipients` including every split recipient |

Amounts are strings and compared exactly without floating-point conversion. For example, Tempo
`MaxAmount: "0.50"` with six decimals permits 500000 base units. Tempo addresses are compared
case-insensitively. If both amount caps are supplied, both must pass.

Omitting limits imposes no local cap. An empty amount string leaves that cap unset; `"0"` permits
only zero. Nil allowlists impose no restriction; non-nil empty lists permit no values. Missing
currency, recipient or chain information fails a configured restriction. Configuration is copied
when constructing the method, and request-specific payment options cannot relax it.

Use the same `buyer.Method` for manual payments with an `mpp.Challenge`. Call
`buyerMethod.Fulfil(ctx, challenge)` to wait for the credential in one step. To retain the
payment handle, call `Prepare` and then `Wait` or `Cancel`:

```go
payment, err := buyerMethod.Prepare(ctx, challenge)
if err != nil { return err }
credential, err := payment.Wait(ctx)
if err != nil { return err }
```

Both paths enforce the method's limits before contacting InFlow, even when
`buyer.WithPaymentOptions` replaces the instrument or clears the defaults.
`Client.Do` uses its own `Options.Methods` and `Options.OnChallenge`. Manual calls do
not invoke that callback. `Client.Prepare` and `Client.Fulfil` take explicit options
and apply no method limits. InFlow approval requirements apply to every path.

**Source compatibility.** `Client.Method` returns `buyer.Method`, which embeds upstream
`client.Method` and `client.ChallengeMatcher`. Pass it directly to upstream HTTP and MCP
clients. If your interface or function type declares the constructor's exact signature,
use `(buyer.Method, error)` as its return types.

### Seller split settlement

Use `mppserver.ChargeMiddleware(payment, params)` for combined validation and settlement. For a
split workflow, call `payment.ValidateCredential(ctx, credential)` first. It does not consume payment
and does not check whether the credential belongs to the current route or request body.

For an HTTP charge, finish with `payment.Charge` using the actual request's Authorization header,
route scope, and body. It checks those bindings before calling Broadcast, which revalidates through
InFlow before settling. For example, after parsing `credential` and reading the request's raw bytes
into `body` with an application-appropriate size limit:

```go
if _, err := payment.ValidateCredential(ctx, credential); err != nil { return err }
// Perform application checks here, without delivering the paid result.
result, err := payment.Charge(ctx, mppserver.ChargeParams{
    Authorization: r.Header.Get("Authorization"),
    MppxScope:     mppserver.ScopeFromHTTPRequest(r, ""),
    Body:          body,
})
if err != nil { return err }
if result.Receipt == nil { return errors.New("payment has not settled") }
// Deliver the paid result only after successful settlement.
```

Use the same scope and body-binding rules when issuing the challenge and accepting payment. If the
challenge includes application `Meta`, supply the expected metadata from the current operation too.
Do not obtain the expected scope, body, or metadata from the credential being checked. Applications
using route templates must supply the same route template to `ScopeFromHTTPRequest` in both stages
(or ensure `r.Pattern` is populated consistently), rather than mixing a template with a concrete URL path.

Direct `payment.BroadcastCredential(ctx, credential)` verifies the signed challenge, expiry, realm,
and payment terms, but has no current-request argument. Use it only after independently checking
the credential's route, body digest, and any application metadata against the operation being fulfilled.
For HTTP charges, prefer the `Charge` completion above so upstream performs these checks.

Only a successful receipt permits delivery. A pending or uncertain outcome must not trigger delivery
or a fresh purchase. The method
preserves platform problem statuses, and the existing broadcast operation retains its idempotency-key
and retry behavior. Calling Validate once does not make its result a permanent authorization.

Buyer methods support `inflow/charge`, `inflow/subscription`, `tempo/charge`, and `card/charge`.
CARD requires the same merchant options as `Fulfil`. Seller methods accept the same offers as
`Prepare`, including Stripe and CARD; they delegate payment processing to InFlow, not local wallets.

### MPP over MCP

Replace `mcpclient.Wrap(client, config)` with
`client.AddSendingMiddleware(buyer.MCPMiddleware(config))`. Install this payment
middleware **once** on a fresh client. Installing both handlers nests independent
payment loops. An inner handler could pay before the outer approval callback runs.
Keep your existing `mcpclient.Config`, including the methods, preferences,
origin checks and `OnPaymentRequired` callback.

The InFlow middleware allows one purchase per tool invocation. It can resend the
same credential once when the seller explicitly repeats the identical unexpired
challenge. A hash or Zone credential already represents a broadcast payment and
is sent once. A resend cannot guarantee that the tool runs only once.

On an uncertain paid response, use `errors.As` to recover
`*mcpclient.ReconciliationError`. Reconcile its `Credential` before starting
another purchase. The `Cause` preserves the transport error or JSON-RPC error.
For payment-required tool results, the cause is a `*jsonrpc.Error` whose
`Data` contains the payment-required metadata. Treat credentials as sensitive.

Direct upstream `mcpclient.Wrap` can request a new credential after a replacement offer
or rejected payload. Its three paid attempts combine new payments and resends. A $5
per-payment limit can admit two $4 requests for the same report.
[mpp-go #427](https://github.com/tempoxyz/mpp-go/issues/427) tracks separate controls.
`buyer.Method` enforces its own limits but cannot count retries across a tool invocation.
For manual `Method.Prepare` or `Method.Fulfil`, the caller controls delivery and reconciliation.

```go
client := mcp.NewClient(&mcp.Implementation{Name: "buyer", Version: "1"}, nil)
config := mcpclient.Config{Methods: []mppclient.Method{buyerMethod}}
client.AddSendingMiddleware(buyer.MCPMiddleware(config))
// Connect client using the MCP Go SDK, then call a paid tool through its session.

// Inside an MCP tool handler, req is *mcp.CallToolRequest.
result, err := mcpserver.Charge(ctx, payment, req,
    mppserver.ChargeParams{Description: "Paid report", MppxScope: "tool:report"})
if err != nil { return nil, err }
if result.IsChallenge() { return nil, result.Challenge }
return result.WithReceipt(&mcp.CallToolResult{
    Content: []mcp.Content{&mcp.TextContent{Text: "Report contents"}},
}), nil
```

The `mcp` import is `github.com/modelcontextprotocol/go-sdk/mcp`; `mcpclient` and `mcpserver` are
`github.com/tempoxyz/mpp-go/pkg/mcp/client` and `github.com/tempoxyz/mpp-go/pkg/mcp/server`.
`WithReceipt` preserves the tool's other metadata. Use a distinct scope for each protected tool.
Managed Tempo payments require a positive amount in base units. A zero-amount charge
asks for wallet ownership proof. The shared treasury cannot identify an individual Buyer.
For proofs use an independently controlled wallet and upstream's guarded `mcpclient.Connect` transport.
Untrusted or origin-less sessions cannot obtain a proof by default. Do not bypass those origin checks.

### Receipt compatibility

InFlow keeps its own `mpp.Receipt` type. Its `ExternalID` pointer distinguishes an absent reference
from an explicitly empty one. `Timestamp` is an RFC 3339 string, and method extensions are
`json.RawMessage` values. Use `mpp.EncodeReceipt` and `mpp.DecodeReceipt` for wire headers; ordinary
`json.Marshal` also retains the top-level extensions. Reserved fields cannot be overwritten by extensions.

The upstream method adapters return upstream receipt values because their interfaces require them.
The bridge preserves absent, empty, and nonempty `externalId` values and the original timestamp
text when forwarding an InFlow receipt. Upstream still omits an empty `extra` object and formats
fractional timestamps to milliseconds on receipts constructed directly as upstream values.
Use InFlow's own APIs when those exact wire representations matter.

## Development

Requires Go 1.26.11 or later and Make. Run `make verify` for formatting, module tidiness, compilation,
static analysis, race-enabled tests, package documentation, and a build from a separate consumer
module. `make format` formats Go source files.

CI runs on Go 1.26 and 1.27. Local tests require at least 99% statement coverage in every source
file. Codecov evaluates 99% project and changed-line targets without tolerance. Its line-based
measurements differ from Go's statement coverage; aim for 100% on both.

The consumer check builds and runs a separate Go module against the local checkout. It checks
configuration and error types independently of payment behavior.

### Node interoperability

The `Node interoperability` workflow runs real HTTP exchanges in both directions: a Go Buyer
against Node Seller middleware and a Node Buyer against Go Seller middleware. It covers MPP
charges, subscription purchases, existing-subscription authorization, Tempo charges, and x402
balance and exact payments. Cases include success, pending approvals where applicable, rejected
validation, failed settlement, and failed application handlers. Assertions check payment data,
receipts, platform credential isolation, and handler/settlement ordering.

The payment platform is a loopback simulator. These tests do not sign real transactions, move
money, or certify blockchain settlement. The Node MPP fetch client is configured for one payment
attempt (`maxPaymentRetries: 1`); this prevents its automatic retries from purchasing again after
a rejected paid request. Existing-subscription authorization returns a credential directly and
does not have a pending-purchase case.

For a local run, use Node 24 and a clean `inflow-node` checkout at the revision in
`interop/node.lock.json`. In that checkout run `pnpm install --frozen-lockfile` and `pnpm build`,
then run this command from the Go repository:

```sh
node scripts/interoperability.mjs /path/to/inflow-node /tmp/inflow-interoperability.json
```

Choose an unused report filename; the runner refuses to overwrite an existing report. Reports
record SDK revisions, toolchain versions, Go dependencies, and each case's platform requests.
Hosted reports are available from the workflow's artifacts. The peer programs live in `interop/`
and are test tooling, not SDK packages intended for application use.

### Releases

Go versions come from immutable Git tags such as `v0.1.0`; there is no separate version constant
to update. Install a release with `go get github.com/inflowpayai/inflow-go@v0.1.0`, replacing the
example version with the release you want. All packages in this repository share that version.
The SDK user-agent reads the installed module version. Local `replace` builds report `devel`.

Maintainers use [Actions → Release](https://github.com/inflowpayai/inflow-go/actions/workflows/release.yml):

1. Select **Run workflow**, choose **main**, and enter a stable version without `v`.
2. Leave **dry_run** checked. The workflow runs the repository checks, a separate local consumer,
   shared conformance, and Node interoperability. Download `inflow-go-release-evidence` from the
   completed run to inspect the reports. A dry run does not create a tag or GitHub release.
3. After reviewing the evidence and approving publication, run the workflow from **main** with the
   same version and **dry_run** unchecked. It verifies the selected commit again, creates an
   annotated tag, installs that version through `proxy.golang.org` in a separate consumer module
   without a local replacement, and publishes the GitHub release with its verification reports.

No registry account, API key, or repository secret is required. The workflow uses GitHub's provided
token. Merging a PR or pushing a tag does not trigger publication. Release-workflow PRs exercise
the dry-run path automatically, using `0.1.0` only as a validation example.

Before version 1.0, use a minor increment for incompatible public API changes and a patch increment
for compatible fixes. From version 1.0, use semantic versioning. This module path supports major
versions 0 and 1; version 2 requires a `/v2` module path and a separate migration.

If publication fails after creating the tag, keep the tag: consumers may already have downloaded
it. Re-run the failed workflow jobs on the same commit after resolving the failure. The workflow
accepts an existing tag only when it points to that exact commit and refuses to replace an existing
GitHub release. If the code must change, choose a new version. Go proxy propagation can delay the
published-consumer check; do not delete or move a tag to retry it.

Release evidence records the source commit, contract and Node revisions, toolchain, dependency
versions, report checksums, and workflow run. These are traceability records, not signed build
attestations. The tests simulate payment processing and do not certify live settlement.
