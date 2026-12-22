# dominaite-go

Server-side Go client for the Dominaite merchant API. One call from your backend opens a
hosted checkout session; a two-line script tag renders the payment widget on your page; a
signed webhook tells you when the money actually arrived. Card details go straight from your
customer's browser into the payment widget - they never touch your server, which keeps your
PCI scope minimal (SAQ A).

Go 1.21 or newer. Zero dependencies: `crypto/hmac`, `crypto/sha256`, `net/http`,
`encoding/json`, all standard library.

## Install

```bash
go get github.com/dominaite/merchant-sdk-go
```

```go
import dominaite "github.com/dominaite/merchant-sdk-go"
```

To work on the SDK itself:

```bash
go vet ./...
go test ./...      # includes the offline signing and webhook vectors
```

## Credentials

You get two values from the Dominaite dashboard, **Website integration** tab, when you generate
an API key (shown once - store them like passwords):

- `dmk_...` - your API key id. Identifies you; not secret by itself.
- `dms_...` - your API secret. Server-side only: environment variable or a config file outside
  the web root. Never in a browser, never in git, never in logs.

Every request is signed with the secret (HMAC-SHA256) and timestamped. Keep your server clock
on NTP - signatures older than 5 minutes are rejected with `TIMESTAMP_OUT_OF_RANGE`.

If the key has an IP allowlist, calls from anywhere else fail with `IP_NOT_ALLOWED`. The
allowlist is managed on the same dashboard tab.

A webhook endpoint has a **third** secret, separate from the two above: `whsec_...`, shown once
when you create the endpoint on the **Webhooks** tab or with `CreateWebhookEndpoint`. It signs
deliveries to you rather than requests from you, so it is never sent anywhere - see
[Webhooks](#webhooks).

## What we switch on for your account

Every key with the `payments` scope (a payments key) can create sessions, save and revoke cards,
read statuses, refund, and manage plans and agreements. The features below need a step from us
first, so ask us: contact Dominaite support. The dashboard has no switch for the first four.

- **[Saved-card charges](#stored-payment-methods-recurring).** Without the switch,
  `ChargePaymentMethod` answers 503 `PAYMENT_METHOD_CHARGES_DISABLED`.
- **[Subscription sessions](#agreements).** Without the switch, `CreateCheckoutSession` with
  `AgreementID` answers `success: false` with `SUBSCRIPTIONS_NOT_ENABLED`.
- **[Scheduled charges](#agreements).** Without the switch, the platform runs no scheduled charge
  and no retry, even when the subscription session works.
- **[Verify-only sessions](#verify-only-sessions).** Without the switch, `CreateCheckoutSession`
  with `VerifyOnly` answers 403 `VERIFY_ONLY_NOT_ENABLED`.
- **[Card fields](#card-fields).** We enable card fields per merchant on request.
- **[Terminal payments](#register-payments-terminal-payments).** An Owner or Admin of your
  account switches them on per location, in the location's settings. Without it,
  `CreateTerminalPayment` answers 403 `TERMINAL_PAYMENTS_NOT_ENABLED`, returned as an `*AuthError`.

`ListTransactions` and the webhook endpoint routes need a reporting key: a second key next to your
payments key. It holds the `transactions:read` or the `webhooks:manage` scope. A payments key
always gets HTTP 403 `INSUFFICIENT_SCOPE` on these routes. The reporting key is for your whole
account. It cannot be bound to a storefront. If your dashboard has no reporting key section, ask
us for the key.

A register key (a terminal key) holds the `terminal-payments` scope alone. It calls
`CreateTerminalPayment`, `GetTerminalPayment` and `WaitForTerminalPayment`, plus `Ping`,
`GetIntegrationContract` and the three refund methods (`CreateRefund`, `GetRefund` and
`ListRefunds`). Every other route answers it 403
`INSUFFICIENT_SCOPE`, and a payments key gets the same 403 on the terminal payment routes. See
[Register payments](#register-payments-terminal-payments).

## Quickstart (zero to a paid order)

Everything below is copy-paste. It assumes an empty directory and nothing installed.

A complete integration is three moving parts, and you want all three:

1. **Create a session** from your backend, and render the widget with what it returns.
2. **Receive a webhook** when the payment resolves. This is how you learn you were paid.
3. **Reconcile on a schedule**, because no webhook system delivers everything forever.

Steps 1 and 2 are below. Step 3 is not optional; see
[Reconciliation is still mandatory](#reconciliation-is-still-mandatory).

```bash
mkdir my-checkout && cd my-checkout
go mod init example.com/my-checkout
go get github.com/dominaite/merchant-sdk-go
```

Set your credentials and the environment you are pointing at:

```bash
export DOMINAITE_KEY_ID=dmk_...      # Website integration tab
export DOMINAITE_SECRET=dms_...      # shown once when you generated the key
export DOMINAITE_WEBHOOK_SECRET=whsec_...  # shown once when you created the endpoint
# Required. The sandbox, or https://api.dominaite.com/payments for production:
export DOMINAITE_BASE_URL=https://api.staging.dominaite.com/payments
```

Ping before your first mint. It is one signed GET that creates nothing, so anything that
fails here is your credentials, your signing or your clock:

```go
client, err := dominaite.New(
	os.Getenv("DOMINAITE_KEY_ID"),
	os.Getenv("DOMINAITE_SECRET"),
	dominaite.WithBaseURL(os.Getenv("DOMINAITE_BASE_URL")), // required
)
if err != nil {
	log.Fatal(err)
}

ping, err := client.Ping(context.Background())
if err != nil {
	log.Fatal(err)
}
log.Printf("merchant %s, clock skew %ds", ping.MerchantID, ping.ClockSkewSeconds)
```

Watch `ClockSkewSeconds`: the gateway rejects requests once it passes 300, so a number that
keeps growing is your cue to fix NTP before payments start failing.

### Step 1: create a session

`main.go`:

```go
package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	dominaite "github.com/dominaite/merchant-sdk-go"
)

func main() {
	client, err := dominaite.New(
		os.Getenv("DOMINAITE_KEY_ID"),
		os.Getenv("DOMINAITE_SECRET"),
		dominaite.WithBaseURL(os.Getenv("DOMINAITE_BASE_URL")), // required
	)
	if err != nil {
		panic(err)
	}

	// Required. Derived from the order, never random: a reload or a retry for the
	// same order and amount replays the session already open instead of opening
	// a second payment. "checkout-order-1042-2500-EUR".
	key, err := dominaite.OrderIdempotencyKey("checkout", "order-1042", 2500, "EUR")
	if err != nil {
		panic(err)
	}

	session, err := client.CreateCheckoutSession(context.Background(), dominaite.CreateCheckoutSessionParams{
		Amount:         2500,          // minor units: 2500 = 25.00 EUR
		Currency:       "EUR",
		OrderReference: "order-1042",  // your own order id, shows up in your dashboard
		IdempotencyKey: key,
		Customer: &dominaite.Customer{
			// Pass everything you already know - prefilled fields are hidden from the
			// payer, so the checkout form stays short.
			FirstName: "Ana",
			LastName:  "Kirova",
			Email:     "ana@example.com",
			// Billing address too, when your checkout already has it: Address,
			// City, PostalCode and State (US, Canada and Australia only).
		},
		Language: "bg",   // widget UI language
		Theme:    "dark",
		// Optional. Payer fields the widget must not ask for, even when you did not
		// send them in Customer. Email cannot be skipped on a card payment.
		SkipPayerFields: []dominaite.SkipPayerField{dominaite.SkipPayerFieldPhone},
	})
	if err != nil {
		var refusal *dominaite.RefusalError
		var apiErr *dominaite.APIError
		var transport *dominaite.TransportError
		switch {
		case errors.As(err, &refusal):
			// Machine-readable: refusal.ErrorCode - codes listed below.
			fmt.Println("Payment unavailable:", refusal.ErrorCode)
		case errors.As(err, &apiErr) && apiErr.ErrorCode == dominaite.ErrorCodeStorefrontNotWhitelisted:
			// HTTP 409: this site's domain is not whitelisted with the payment
			// provider yet. Not retryable until it is - see Storefront errors.
			fmt.Println("Checkout is not enabled for this site yet")
		case errors.As(err, &transport):
			// Network blip - safe to retry with the same idempotency key.
			fmt.Println("Payment temporarily unavailable")
		default:
			panic(err)
		}
		return
	}

	// Store session.TransactionID against your order, then hand CashierKey +
	// CashierToken to the page that renders the widget.
	fmt.Printf("%+v\n", session)
}
```

```bash
go run .
```

A successful run prints `TransactionID`, `OrderID`, `CashierKey`, `CashierToken`, `Amount`,
`Currency`, `ExpiresAt`. Render the widget with the two cashier values:

```html
<div id="checkout"></div>
<script src="https://bp-checkout.dominaite.com/v2/launcher"
        data-cashier-key="CASHIER_KEY_FROM_SESSION"
        data-cashier-token="CASHIER_TOKEN_FROM_SESSION"></script>
```

`CashierKey` and `CashierToken` are per-payment session values, not credentials - but
HTML-escape them when you template them into the page (`html/template` does it for you).

There is a runnable version of the above in `examples/create-session/main.go` in this repo - it
mints a session and reads the status back, using the same environment variables:

```bash
go run ./examples/create-session
```

### Step 2: receive the webhook

The payer finishes on the widget, not on your site, so the session call cannot tell you the
order was paid. A webhook does. Register an endpoint on the dashboard's **Webhooks** tab,
subscribe to `payment.succeeded`, and handle it:

```go
func handleWebhook(w http.ResponseWriter, r *http.Request) {
	// The RAW bytes, before any decoding. The signature covers exactly these,
	// so decoding and re-encoding first will break verification.
	body, err := io.ReadAll(r.Body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	event, err := dominaite.VerifyWebhook(
		body,
		r.Header.Get(dominaite.WebhookSignatureHeader),
		os.Getenv("DOMINAITE_WEBHOOK_SECRET"),
	)
	if err != nil {
		// Log the reason for yourself; never tell the caller why it failed.
		log.Printf("rejected webhook: %v", err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	// Delivery is at-least-once, so the same event.ID will sometimes arrive
	// twice. Dedupe on it, in your database, before doing anything with money.
	if inserted := recordDelivery(event.ID); !inserted {
		w.WriteHeader(http.StatusOK)
		return
	}

	if event.Type == dominaite.EventPaymentSucceeded {
		// Queue the work. Do not fulfil the order on this goroutine.
		enqueueFulfilment(event.Data.TransactionID, event.Data.IdempotencyKey)
	}

	// Answer fast. A slow 2xx is counted as a failed delivery and retried.
	w.WriteHeader(http.StatusOK)
}
```

A runnable version, with every event type handled, is in
`examples/webhook-handler/main.go`:

```bash
export DOMINAITE_WEBHOOK_SECRET=whsec_...
go run ./examples/webhook-handler
```

That is the whole integration: the session call, the script tag, the webhook, and your domain
bound to your checkout by Dominaite during onboarding.

## Webhooks

`VerifyWebhook` authenticates a delivery and returns the parsed event. It verifies **before**
it parses, and a `WebhookEvent` cannot be obtained any other way, so an unverified payload
cannot reach your business logic by accident.

```go
event, err := dominaite.VerifyWebhook(payload, signatureHeader, secret, opts...)
```

| Argument | What |
|---|---|
| `payload` | The raw request body, byte for byte as received. Not a re-encoded struct. |
| `signatureHeader` | The `X-Webhook-Signature` value, also available as `dominaite.WebhookSignatureHeader`. |
| `secret` | The endpoint's `whsec_...` secret. |

Options: `WithWebhookTolerance(d)` changes the freshness window from its 300 second default
(`dominaite.DefaultWebhookTolerance`), and `WithWebhookClock(fn)` replaces the clock so tests
can verify a recorded delivery at a fixed instant.

There is no way to switch the freshness check off. `WithWebhookTolerance(0)` is the strictest
setting, not an off switch: it requires `t` to equal your clock to the second, which rejects
anything that spent time in flight. A negative duration is refused with `INVALID_TOLERANCE`.

### Getting the raw body right

This is the one thing that reliably goes wrong. The signature covers the exact bytes that were
sent, so anything that reserialises the body invalidates it. Read the body first, verify, then
parse. If a framework or middleware has already decoded the body for you, reach for its
raw-body escape hatch rather than re-marshalling the decoded value.

### The signature scheme

The header is `t={unix_seconds},v1={lowercase_hex}`. `v1` is HMAC-SHA256 over the ASCII
concatenation `"{t}.{raw_body}"`, keyed with the UTF-8 bytes of the `whsec_` secret. The SDK
compares in constant time and then checks that `|now - t|` is within tolerance.

The timestamp is checked **after** the MAC, deliberately: `t` is covered by the signature, so
until the MAC passes there is no reason to trust it. That ordering also means a stale but
genuine replay reports `TIMESTAMP_OUT_OF_TOLERANCE` while a forgery reports
`SIGNATURE_MISMATCH`, instead of the two failure modes blurring together.

If deliveries start failing with `TIMESTAMP_OUT_OF_TOLERANCE`, your server clock has drifted.
Fix NTP rather than widening the tolerance.

### Rejections

Every failure is a `*WebhookVerificationError` with a `Reason`. Nothing else comes out and
nothing panics, so a hostile header is an ordinary rejection path:

```go
var verr *dominaite.WebhookVerificationError
if errors.As(err, &verr) {
	log.Printf("rejected: %s", verr.Reason)
	w.WriteHeader(http.StatusBadRequest)
	return
}
```

| `Reason` | Meaning |
|---|---|
| `MALFORMED_SIGNATURE` | Header missing, empty, or not `t=...,v1=...`. Nothing could be checked. |
| `SIGNATURE_MISMATCH` | The MAC did not match. Wrong secret, or the payload is not what was signed. |
| `TIMESTAMP_OUT_OF_TOLERANCE` | MAC valid, timestamp too old or too far ahead. A replay, or clock drift. |
| `MALFORMED_PAYLOAD` | Signature good, body not valid JSON. Surprising - log it rather than dropping it. |

Answer a rejected delivery with `400` and no detail. Never echo the reason back: whoever sent
an unverified request does not get to learn whether the secret or the timestamp was the problem.

### The event

The envelope is flat. There is no `ApiResponse` wrapper and no `success` field, so do not
branch on one.

```go
event.ID                     // delivery id, and YOUR DEDUPE KEY
event.Type                   // one of the Event* constants
event.APIVersion             // dated payload version, e.g. "2026-09-25"; empty from older gateways
event.CreatedAt              // ISO 8601 UTC instant of the transition, not of delivery
event.Data.TransactionID
event.Data.OrderReference    // your own order reference: match deliveries to orders on it
event.Data.OrderID           // hosted checkout order id; empty on refunds and cancellations
event.Data.Description       // what you sent on create session; empty when none
event.Data.PaymentMethod     // payment.* and verification.*: one of the PaymentMethod* constants; empty when null
event.Data.WalletType        // which wallet when PaymentMethod is "wallet", one of the WalletType* constants
event.Data.PaymentMethodBrand  // lower-cased card brand once a card was tried; empty otherwise
event.Data.PaymentMethodLast4  // last four card digits, same conditions as the brand
event.Data.Status            // wire status, one of the Status* constants
event.Data.PreviousStatus    // empty when the wire sent null
event.Data.Amount            // MINOR units: what you are PAID
event.Data.GrossAmount       // MINOR units: what the card was charged
event.Data.SurchargeAmount   // *int64, nil when no surcharge is known
event.Data.Currency
event.Data.OriginalTransactionID  // parent, on refunds and reversals
event.Data.IdempotencyKey    // your own mint key, when the gateway knows it
event.Data.PSPReference      // processor reference on payment.* events; empty until known
event.Data.StoredPaymentMethod  // *StoredPaymentMethod on payment.* events; nil when none
event.Data.VerifyOnly        // true on every event of a verify-only session
event.Data.DeclineClass      // on payment.failed, verification.failed and charge.*; can be empty
event.Data.Sequence          // per-object order on agreement.* and charge.*; 0 when absent
event.Data.Charge            // *ChargeWebhookData on charge.* events; nil on every other event
event.Data.Agreement         // *AgreementWebhookData on agreement.* events; nil on every other event
event.Data.Raw               // the data object, for fields not modelled above
event.Raw                    // the verified bytes, for anything not modelled above
```

`Charge` and `Agreement` are also nil when the data does not fit their struct. The event still
verifies; read `event.Data.Raw` then.

`APIVersion` is the dated version of the payload shape. Fields are only ever added under a
version, never renamed or removed, so ignore fields you do not recognise. A retry resends the
bytes of the first attempt, so a redelivered event keeps its `APIVersion`.

`Amount` and `GrossAmount` are not the same number when a surcharge applies: `Amount` is what
you are paid, `GrossAmount` is what moved on the card. Credit orders from `Amount`.

`SurchargeAmount` is a pointer so that "no surcharge information" stays distinct from "a
surcharge of zero".

`IdempotencyKey` is the cheapest way to match a delivery back to your own order without a
lookup. It is empty when the gateway does not know it, which today includes every refund.

Every `payment.*` event carries the identification fields `TransactionID`, `OrderReference`,
`OrderID`, `PSPReference`, `Description`, `PaymentMethodBrand`, `PaymentMethodLast4`,
`IdempotencyKey` and `OriginalTransactionID`. Match deliveries to your orders on
`OrderReference`: refund and cancel events carry the original payment's reference, with the
refunded payment in `OriginalTransactionID`. A null on the wire reads as an empty string.

`StoredPaymentMethod` is the card a `SaveCard` session stored: the same `StoredPaymentMethod`
type `GetStatus` returns, so its `ID` is what `ChargePaymentMethod` takes. It is set on
`payment.succeeded` (and `payment.requires_capture` for an authorization) when the card was
stored together with the approval, and `nil` when no card was saved and on every other event.
It can also be `nil` when a card **was** saved: on server-to-server sales that succeeded
synchronously and on sales settled by the background sweep, the card is stored after the
approval was announced. `GetStatus` is the source of truth, so on a `SaveCard` session whose
event has `StoredPaymentMethod == nil`, read the status to pick the card up. `charge.*` events
carry the stored payment method id instead, on `Data.Charge.StoredPaymentMethodID`.

`PaymentMethod` says how the payer paid on `payment.*` and `verification.*` events, one of
`PaymentMethodCategories`. `WalletType` is set when it is `wallet`. On a `charge.*` event
`paymentMethod` is an object instead, so `Data.PaymentMethod` stays empty there and the card is
on `Data.Charge.PaymentMethod`.

`Data.Charge` types the `charge.*` payload: `ChargeID`, `TransactionID`,
`StoredPaymentMethodID`, `AgreementID`, `Outcome` (one of the `ChargeOutcome*` constants),
`PeriodNumber` and `AttemptNumber` (pointers, nil on a one-off charge), `Amount`, `Currency`,
`PaymentMethod` (brand and last four, nil when unknown), `DeclineClass`, `DeclineCode`,
`NextAttemptAt`, `NextChargeAt` and `Sequence`. `Data.Agreement` types the `agreement.*`
payload: `ID`, `PlanID`, `Status`, `PreviousStatus`, the amount and interval, `NextChargeAt`,
`ActivatedAt`, `CancelledAt`, `Version` and `Sequence`. Both keep their own `Raw`. A null on the
wire reads as an empty string or a nil pointer.

On a payment taken on a terminal that you started with `CreateTerminalPayment`,
`payment.succeeded` and `payment.failed` carry `Data.TerminalPayment` (`ID`, `TerminalReference`
and `Reference`, empty when you sent none). It is `nil` on every other event, so check it before
you read it. Data that does not fit leaves it `nil` and stays on `Data.Raw`.

`DeclineClass` is one of `DeclineClasses` on `payment.failed`, `verification.failed`,
`charge.failed` and `charge.retrying`. It can be empty, for example when nobody declined the
payment. An empty class is not `hard`. `VerifyOnly` is true on every event of a verify-only
session.

### Event catalog

| Group | Event types |
|---|---|
| Payments | `payment.succeeded`, `payment.failed`, `payment.requires_capture`, `payment.cancelled`, `payment.abandoned`, `payment.refunded`, `payment.disputed` |
| Subscriptions and saved-card charges | `agreement.activated`, `agreement.past_due`, `agreement.cancelled`, `charge.succeeded`, `charge.failed`, `charge.retrying` |
| Verify-only sessions | `verification.succeeded`, `verification.failed` |

All of them are exported as the `Event*` constants. Endpoint registration accepts these types
and refuses any other. The match is case-sensitive.

- `payment.succeeded` is the **only** signal that means money is in hand.
- `payment.refunded` fires once per refund, from the refund row - never from the parent
  payment's status flip.
- `payment.requires_capture` includes approved pre-auth holds. It is not an unpaid order.
- `payment.cancelled` is a pre-completion void only.
- `payment.abandoned` is the terminal sweep verdict on a checkout that was never paid.
- `agreement.past_due` means that the platform gave up on the current period on this card. The
  agreement stays `past_due` until the period is paid on another card, or until you cancel it.
  Nothing cancels it automatically.
- `charge.failed` means that nothing more is tried for this charge. For a one-off charge it can
  arrive again for the same `chargeId` with a new decline class: keep the latest one.
- `charge.retrying` means that an agreement period was declined softly, and the platform tries
  the same card again. The agreement stays `active`.
- A verify-only session never fires `payment.*` events. `verification.failed` fires when the
  issuer declined or the payer abandoned the checkout. No card is saved.

`pending` and `processing` are deliberately not webhooked. Poll session status if you want to
drive in-flight UX off them.

Treat a `Type` you do not recognise as a no-op and still answer `2xx`. The catalog can grow,
and a 400 on an unknown type will trip the circuit breaker on your endpoint.

### Ordering agreement and charge events

`agreement.*` and `charge.*` deliveries carry `data.sequence`, parsed into `event.Data.Sequence`.

> Deliveries can arrive out of order. Keep the highest sequence you have processed per object
> and discard any event whose sequence is not higher; when you need current state, read the
> object by id. createdAt can repeat across events, so order by sequence, not createdAt. A
> sequence of 0 only comes from events recorded before the counter existed; treat it as older
> than any positive number.

The object is:

| Event | Object key |
|---|---|
| `agreement.*` | the agreement, `data.id` |
| `charge.*` placed by the platform for an agreement | the agreement period, `data.agreementId` + `data.periodNumber` |
| `charge.*` for a one-off charge you initiated | `data.chargeId` |

Read the key from the typed payload:

```go
var key string
switch {
case event.Data.Agreement != nil:
	key = event.Data.Agreement.ID
case event.Data.Charge != nil && event.Data.Charge.AgreementID != "" && event.Data.Charge.PeriodNumber != nil:
	key = fmt.Sprintf("%s/%d", event.Data.Charge.AgreementID, *event.Data.Charge.PeriodNumber)
case event.Data.Charge != nil:
	key = event.Data.Charge.ChargeID
}

// In the same transaction as the work itself:
if event.Data.Sequence <= lastSequence(key) {
	return nil // stale or repeated, answer 2xx and drop it
}
```

`payment.*` events carry no sequence; `event.Data.Sequence` is 0 for them.

### Delivery semantics

Delivery is **at-least-once**. Dedupe on `event.ID`, persistently - an in-memory set loses on
restart, and retries can arrive hours apart.

Respond `2xx` quickly and queue the real work. A slow response counts as a failed delivery.

Failed deliveries are retried up to the endpoint's `RetryCount` (default 3, max 10, 0 disables)
at 1m, 5m, 30m, 2h, 12h. An endpoint whose initial attempt and every configured retry fail
consecutively is auto-disabled; a later successful delivery re-enables it. An endpoint you
disabled by hand in the dashboard is never re-enabled automatically.

A merchant can have at most 25 active endpoints.

### Reconciliation is still mandatory

Webhooks complement the reconciliation sweep, they do not replace it. There is no publish
outbox, and chains parked against a disabled endpoint are simply lost, so there are windows in
which a delivery never arrives at all. Keep a scheduled job that reads back the status of every
order you believe is still open and settles it from the API.

If you do only one of the two, do reconciliation. It is the one that cannot silently lose money.

### Rotating a secret

Regenerating an endpoint's secret replaces it: the old secret stops verifying immediately.
There is no overlap window, and `VerifyWebhook` rejects a header carrying more than one `v1`
rather than trying candidates in turn. Update the secret in your configuration as part of the
same change that regenerates it.

### Managing endpoints from code

You can register endpoints on the **Webhooks** tab, or from code. The **Webhooks** tab needs no
key. From code, the webhook endpoint routes need a
[reporting key](#what-we-switch-on-for-your-account) with the `webhooks:manage` scope.

```go
reporting, err := dominaite.New(reportingKeyID, reportingSecret, dominaite.WithBaseURL(baseURL))
endpoint, err := reporting.CreateWebhookEndpoint(ctx, dominaite.CreateWebhookEndpointParams{
	URL:            "https://shop.example/hooks/dominaite",
	Events:         []string{dominaite.EventPaymentSucceeded, dominaite.EventPaymentRefunded},
	IdempotencyKey: "webhook-orders-2026", // a fresh key for each new endpoint
})
// endpoint.Secret == "whsec_...": store it now, it is never shown again
```

`Secret` is in the first answer only. A replay of the same key, the list and every other answer
leave it empty. Lost the secret? Delete the endpoint and create it again. Printing a
`WebhookEndpoint` never shows the secret, but `Raw` of the first answer holds it: never log
`Raw`.

`IdempotencyKey` is required and signed. After no answer, a timeout or a 5xx, retry with the
**same** key. When the first attempt never finished, the retry replaces the endpoint it left and
answers a new id and a new secret. When the endpoint was registered and only its answer was
lost, the retry answers that endpoint with an empty `Secret`: delete it with
`DeleteWebhookEndpoint`, then create it again with a new key. One key never holds two
endpoints. A 503 can last a while: retry for about five minutes, then check
`ListWebhookEndpoints` and delete any endpoint you never got a secret for. The same key with
other URL or events is refused with `IDEMPOTENCY_KEY_REUSED`. A key used again more than a day
later, while its endpoint still exists, is refused with `WEBHOOK_ALREADY_REGISTERED`:

```go
var apiErr *dominaite.APIError
if errors.As(err, &apiErr) && apiErr.ErrorCode == dominaite.ErrorCodeWebhookAlreadyRegistered {
	var envelope struct {
		Error struct {
			Params struct {
				WebhookID string `json:"webhookId"`
			} `json:"params"`
		} `json:"error"`
	}
	_ = json.Unmarshal(apiErr.Raw, &envelope) // envelope.Error.Params.WebhookID is the endpoint
}
```

`ListWebhookEndpoints` returns your endpoints, newest first, without secrets: every active
endpoint and your newest 1000 inactive ones. `DeleteWebhookEndpoint` stops the deliveries at
once. An id that is unknown or already deleted answers a 404 `*APIError` with `ErrorCode`
`WEBHOOK_NOT_FOUND`: after a lost answer to a delete, treat that as done.

Coded refusals are an `*APIError` with `HTTPStatus` and `ErrorCode`. Nothing was registered
under any of them:

| Code | HTTP | Meaning |
|---|---|---|
| `WEBHOOK_URL_REJECTED` | 400 | The URL is not https, is malformed, does not resolve, or points at a private host. |
| `WEBHOOK_LIMIT_REACHED` | 409 | You already have the maximum of 25 active endpoints. Delete one first. |
| `WEBHOOK_ALREADY_REGISTERED` | 409 | This key registered an endpoint more than a day ago. Use a fresh key. |
| `WEBHOOK_NOT_FOUND` | 404 | `DeleteWebhookEndpoint`: no endpoint with this id under your account. |
| `IDEMPOTENCY_KEY_REUSED` | 422 | The key was first used for other URL or events. |
| `DUPLICATE_REQUEST` | 409 | A request with this key is in progress. Retry with the **same** key after a second. |

### Testing your handler

The suite in this repo pins the canonical cross-SDK vector, byte for byte, along with tamper,
wrong-secret, stale-timestamp and malformed-header cases. Every Dominaite SDK pins the same
vector, so the recipe cannot drift between languages. Run `go test ./...` before you point a
real endpoint at your handler.

To test your own handler against a fixed delivery, sign a body yourself and pin the clock:

```go
event, err := dominaite.VerifyWebhook(
	body,
	header,
	secret,
	dominaite.WithWebhookClock(func() time.Time { return time.Unix(1755700000, 0) }),
)
```

## Client options

`dominaite.New(keyID, secret, opts...)` takes functional options. `WithBaseURL` is required:

| Option | What |
|---|---|
| `WithBaseURL(url)` | Required. `dominaite.SandboxBaseURL` or `dominaite.ProductionBaseURL`, or your own value. Without it, or with an empty or whitespace value, `New` returns a `*ValidationError`. Must be `https://`; plain `http://` is accepted only for `localhost`, `127.0.0.1` and `::1`, and `New` returns a `*ValidationError` for anything else. |
| `WithTimeout(d)` | Per-request timeout on the default HTTP client. Defaults to 45s (serverless cold starts can take 10+s). |
| `WithHTTPClient(c)` | Your own `*http.Client`: proxy-aware transport, custom TLS, a test double. Replaces `WithTimeout`. |
| `WithUserAgent(s)` | Appends your identifier to the SDK's User-Agent, which helps when support reads the access logs. The SDK sends `dominaite-go/<version> (go <go version>) <your suffix>`. A suffix with a control character makes `New` return a `*ValidationError`. |
| `WithLogger(l)` | A `*slog.Logger` for the SDK's warnings and debug lines. See [Logging and warnings](#logging-and-warnings). |
| `WithMaxRetries(n)` | How many times the client retries a failed call after the first attempt. Defaults to 2; 0 turns retries off. A negative value makes `New` return a `*ValidationError`. See [Automatic retries](#automatic-retries). |

`DefaultBaseURL` is removed in 0.6.0. Use `ProductionBaseURL`.

Every call takes a `context.Context`. A context deadline shorter than the client timeout wins,
and cancelling the context returns a `*TransportError` wrapping `context.Canceled`. The timeout
applies to each attempt, so with retries one call can take longer than the timeout; see
[Automatic retries](#automatic-retries).

## Logging and warnings

The SDK logs warnings at `slog.LevelWarn`. Without `WithLogger` they go to `slog.Default()`.
It warns about three things:

- The API sends a `Dominaite-Sdk-Notice` response header when your SDK version is deprecated.
  The SDK warns once for each distinct value, for example
  `dominaite-go 0.6.0 is deprecated; upgrade to 0.7.0 (sunset 2027-01-31). https://...`.
  Without the header, nothing happens.
- The client warns before each retry, with the call, the error code or type, and the attempt
  number.
- `Ping` warns when the clock skew is above 60 seconds. Requests fail at 300.

The debug log is off by default. Pass your own logger with `WithLogger`, and let its handler
show `slog.LevelDebug`. The SDK then logs one line per request:

```
dominaite-go: POST /merchant-api/checkout/sessions 201 142ms request_id=... idempotency_key=...
```

The line holds the method, the signed path, the status (`error` when the network failed), the
time in milliseconds, the request id and the idempotency key you sent. Each retry gets its own
line. The request id is the `Dominaite-Request-Id` response header, or `metadata.requestId` in
the body when the header is absent. Give the request id to support when you ask about a call. The default logger never gets
debug lines.

No warning and no debug line holds your secret, the signature, the cashier token, a query
string or a request or response body. A handler that panics does not fail the request.

```go
logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
client, err := dominaite.New(keyID, secret,
	dominaite.WithBaseURL(dominaite.SandboxBaseURL),
	dominaite.WithLogger(logger),
)
```

## Amounts are minor units

`Amount` is always an integer in the currency's minor unit: `2500` is 25.00 EUR. The field is an
`int64`, so a float will not compile; non-positive values are rejected before anything reaches
the network. The one exception is a [verify-only session](#verify-only-sessions), whose amount
is 0. The amount is locked server-side - what you pass here is what gets charged; nothing
in the browser can change it.

Prices usually live as decimals in your catalog. Convert them with `ToMinorUnits`, which does it
exactly on the digits, never through a float, by the exponent the **gateway** uses for the
currency:

```go
amount, err := dominaite.ToMinorUnits("0.30", "EUR") // 30
amount, err = dominaite.ToMinorUnits("1500", "JPY")   // 1500 (no minor unit)
amount, err = dominaite.ToMinorUnits("1500", "HUF")   // 1500 (whole forints, see below)
amount, err = dominaite.ToMinorUnits("1.250", "KWD")  // 1250 (three decimals)
```

It knows EUR, USD, GBP, CAD, AUD, CHF, BGN, RON, PLN, CZK, SEK, DKK, NOK (2 decimals), JPY and
HUF (0), and BHD and KWD (3); `CurrencyExponent` exposes the table. HUF is whole forints on the
gateway, although ISO 4217 gives it 2 decimals: send `1500` for 1500 Ft, not `150000`. ISK, KRW,
OMR, JOD and TND are refused as not supported, because ISO 4217 and the gateway disagree on
them and either reading would be off by 10x or 100x. An unknown currency, a malformed amount
(sign, comma, thousands separator) or more decimals than the currency allows, zeros included
(`"25.000"` EUR, `"100.0"` JPY), is a `*ValidationError`, never a silent rounding.

## Retries and double-charges

Every `CreateCheckoutSession` and `ChargePaymentMethod` call needs an `IdempotencyKey`. The SDK
never makes one up: an empty or blank key is a `*ValidationError` and nothing is sent. Derive
the key from the order with `OrderIdempotencyKey`:

```go
key, err := dominaite.OrderIdempotencyKey("checkout", order.ID, amount, "EUR")
// "checkout-{orderId}-{amountMinor}-{CURRENCY}", e.g. "checkout-order-1042-2500-EUR"
```

Why order-derived: your payment page will be re-entered (reload, Back button, a second tab, a
retry after a timeout). The same order at the same amount gives the same key, and the gateway
answers a replayed key with the session that is already open: same `TransactionID`, same cashier
handles, render the widget again. A random key per call opens a new session on every view
instead, and the order ends up pointing at the wrong one. When the amount or currency changes
(the cart was edited), the helper gives a new key and you get a fresh session; replaying the old
key with the new amount would be refused with `IDEMPOTENCY_KEY_REUSED`.

`scope` is a fixed label for the call site (`"checkout"`, `"renewal"`) so two kinds of payment
for one order never share a key. `SaveCard` is part of a session's identity too: if the payer can
flip it after a session was opened, use a different scope per choice (for example
`"checkout-save"`). Keys are case-insensitive on the gateway, and the helper uppercases the
currency. A key is 1 to 100 visible ASCII characters (`0x21` to `0x7E`): no spaces, no control
characters, no non-ASCII letters. The helper checks its output against that rule, so an order id
with a space or a Cyrillic letter is a `*ValidationError`, not a silently rewritten key.

When the earlier attempt already moved money, ended, or cannot be handed back yet, the replay
comes back as a `*RefusalError` (`ALREADY_PROCESSED`, `PRIOR_ATTEMPT_FAILED`,
`DUPLICATE_REQUEST`). Recover through `RefusalError.TransactionID` and `GetStatus` - see
[Recovering from a replay refusal](#recovering-from-a-replay-refusal) below.

### Automatic retries

The client retries a failed call on its own, with your key on every attempt. One policy covers
every read (GET) and every POST that carries an idempotency key: sessions, charges, refunds,
terminal payments, plans and agreements.

- **What is retried:** a `*TransportError` (a network failure, a timeout or a 5xx, including
  `MERCHANT_API_UNAVAILABLE` and `INTERNAL_ERROR`) and `PAYMENT_PROCESSING_UNAVAILABLE`, both
  the 503 and the HTTP 200 session refusal. After the last attempt you get the last error back.
- **Terminal payments:** a create is retried only with the same key and body. A 503
  `IDENTITY_UNAVAILABLE` is the route's own answer (the request was cancelled and a retry needs a
  new key), so it is not retried. A 503 `SERVICE_UNAVAILABLE` is retried with the same key. A 409
  such as `TERMINAL_BUSY` is never retried by the client.
- **What is not retried:** a 429 (`*RateLimitError`, with `RetryAfterSeconds` kept for you), any
  4xx, any other refusal, `CHARGE_OUTCOME_UNKNOWN`, `CHARGE_FAILED` and the charge route's 503
  `PAYMENT_METHOD_CHARGES_DISABLED`. They will not change on a retry, and retrying into a full
  queue only makes it longer. `PAYMENT_METHOD_CHARGES_DISABLED` holds until saved-card charges
  are switched on for your account, so retry it yourself later with the same idempotency key.
- **Not covered:** `CreateWebhookEndpoint` is never retried, whatever the budget, because a
  retry can answer the endpoint without its secret. DELETE and PATCH calls
  (`RevokePaymentMethod`, `DeletePlan`, `CancelAgreement`, `DeleteWebhookEndpoint`,
  `UpdatePlan`) are not retried either.
- **Same request every time:** each attempt sends the same idempotency key and the same body.
  Only the timestamp and the signature over it change.
- **Budget:** `WithMaxRetries(n)` sets how many retries follow the first attempt. The default is
  2, so a call is sent at most 3 times. `WithMaxRetries(0)` sends every call once.
- **Waits:** the wait before retry n (0 for the first) is a random time between 0 and
  500ms x 2^n, capped at 8 seconds. A cancelled context stops the wait at once.

> **The timeout is per attempt.** With `WithTimeout(t)` and `WithMaxRetries(n)`, one call can
> take up to (n + 1) x t plus the waits between attempts: at the defaults, 3 x 45s plus up to
> 1.5s of waits. Put a deadline on the context when a caller waits on the answer.

```go
client, err := dominaite.New(keyID, secret,
	dominaite.WithBaseURL(dominaite.ProductionBaseURL),
	dominaite.WithMaxRetries(2), // the default; 0 turns retries off
)
```

`CreateCheckoutSessionWithRetry` and `RetryOptions` are deprecated: `CreateCheckoutSession`
retries on its own now. The method still works with its own budget: `Attempts` is the total
number of attempts (zero uses the client's budget) and `BaseDelay` replaces the 500ms base.

## Sessions expire

A session is valid for 2 hours. If the payer comes back later, re-POST `CreateCheckoutSession`
with the same order-derived idempotency key: within a few minutes of expiry that answers
`DUPLICATE_REQUEST` (retry the same key shortly), and past that it succeeds with a fresh
session. See [Recovering from a replay refusal](#recovering-from-a-replay-refusal).

## Card fields

Card fields put the card form in your own page instead of the hosted widget. They are enabled
per merchant on request: ask Dominaite support. On an account without them,
`IntegrationFields` is a 400 `INVALID_SELECTION` `*APIError`.

Ask for them when you create the session:

```go
session, err := client.CreateCheckoutSession(ctx, dominaite.CreateCheckoutSessionParams{
	Amount:         2500,
	Currency:       "EUR",
	OrderReference: "order-1042",
	IdempotencyKey: key,
	Integration:    dominaite.IntegrationFields, // empty = IntegrationWidget
})
```

`session.Integration` echoes what the session was created for. A fields session also carries
`ClientSecret`, the browser credential for that one session. Hand `TransactionID`,
`Integration`, `CashierKey`, `CashierToken` and `ClientSecret` to the payment page, escaped like
any templated value, and never log the secret. `Integration` is part of the idempotency
identity: the same key with a different integration is `IDEMPOTENCY_KEY_REUSED`.

```html
<div id="checkout"></div>
<script src="https://pay.dominaite.com/v1/checkout.js"></script>
<script>
  const checkout = Dominaite.checkout({
    transactionId: "TRANSACTION_ID_FROM_SESSION",
    integration: "fields",
    cashierKey: "CASHIER_KEY_FROM_SESSION",
    cashierToken: "CASHIER_TOKEN_FROM_SESSION",
    clientSecret: "CLIENT_SECRET_FROM_SESSION",
  })
  checkout.on("success", () => { /* show the thank-you screen */ })
  checkout.mount("#checkout")
</script>
```

Browser events are for the payer's screen only. Mark the order paid only from the
`payment.succeeded` webhook or a `GetStatus` read, exactly as with the widget.

## Stored payment methods (recurring)

Set `SaveCard: dominaite.Bool(true)` when you create a session and, once that payment is approved, the gateway
keeps the card on file. You never see the card number or the provider token: `GetStatus` returns a
`StoredPaymentMethod` with an opaque `ID` (`pm_` + 32 hex characters), the `Brand`, the `Last4` and
the expiry, and that `ID` is what you charge and revoke with. Store it against your customer. (The
`PaymentMethod` field on the same status is something else: the string category of how the payer
paid, `card`, `wallet` and so on. See [Status polling](#status-polling-fallback-and-the-reconciliation-sweep).)

`SaveCard` is a `*bool` with three states. Build it with `dominaite.Bool`.

- `nil` (not set): the checkout shows its own save-card checkbox where it offers one.
- `dominaite.Bool(false)`: a one-off payment. The checkbox is hidden, so the payer is never offered card saving.
- `dominaite.Bool(true)`: you assert that the cardholder agreed on your page. The checkbox is pre-ticked and hidden.

Saving a card works on every account. We switch saved-card charges on per account: ask us. Until
then, `ChargePaymentMethod` answers a 503 `*ChargeError` with `ErrorCode`
`PAYMENT_METHOD_CHARGES_DISABLED`. It also answers this code when we pause charges for a short
time. The code is the same in both cases. If we never switched saved-card charges on for your
account, a retry does not help: ask us. If they are on, retry later with the same idempotency key.

```go
key, err := dominaite.OrderIdempotencyKey("checkout-save", "sub-8817-first", 2500, "EUR")
session, err := client.CreateCheckoutSession(ctx, dominaite.CreateCheckoutSessionParams{
	Amount:         2500,
	Currency:       "EUR",
	OrderReference: "sub-8817-first",
	SaveCard:       dominaite.Bool(true),
	IdempotencyKey: key,
})
// ... the payer completes the hosted checkout ...
status, err := client.GetStatus(ctx, session.TransactionID)
if status.Status == dominaite.StatusSucceeded && status.StoredPaymentMethod != nil &&
	status.StoredPaymentMethod.Status == dominaite.StoredPaymentMethodStatusActive {
	db.SaveCard(customerID, status.StoredPaymentMethod.ID) // pm_...
}

// Later, off-session, no payer present:
charge, err := client.ChargePaymentMethod(ctx, paymentMethodID, dominaite.ChargePaymentMethodParams{
	Amount:         2500,
	Currency:       "EUR",
	OrderReference: "sub-8817-2026-10",
	Description:    "Monthly plan, October",
	IdempotencyKey: "sub-8817-2026-10", // derive it from the billing period, never random per attempt
})
var chargeErr *dominaite.ChargeError
if errors.As(err, &chargeErr) {
	switch chargeErr.ErrorCode {
	case dominaite.ChargeErrorOutcomeUnknown:
		// 502: the provider gave no verdict, the charge MAY have happened. Never retry
		// under a new key: poll the transaction the gateway attached instead.
		return pollUntilSettled(ctx, chargeErr.TransactionID)
	case dominaite.ChargeErrorChargesDisabled:
		// Nothing was charged. Saved-card charges never switched on for your account: a retry
		// does not help, ask us. Switched on: retry later with the SAME idempotency key.
	case dominaite.ChargeErrorDuplicateRequest, dominaite.ChargeErrorProcessingUnavailable:
		// Nothing was charged; retry later with the SAME idempotency key.
	case dominaite.ChargeErrorPaymentMethodNotActive:
		// Revoked, expired or retired: bring the customer back for a hosted session with SaveCard.
	case dominaite.ChargeErrorFailed:
		// 502, nothing was charged. chargeErr.Charge is set when a row exists.
	case dominaite.ChargeErrorIdempotencyKeyReused:
		// Same key, different body or method: a bug on your side.
	}
	return err
}
if err != nil {
	return err // not yours (404), validation, auth, rate limit, transport - see Errors
}

switch charge.Status {
case dominaite.ChargeStatusSucceeded:
case dominaite.ChargeStatusPending:
	// Not terminal. Poll GetStatus(charge.TransactionID), or wait for the webhook.
case dominaite.ChargeStatusFailed:
	// HTTP 402 from the gateway, but not an error: branch on the class, log the code.
	// An empty class is not hard: if you retry, retry as for DeclineClassSoftOther.
	// DeclineClassHard            - give up on this card, ask the customer for another one
	// DeclineClassSoftFunds       - insufficient funds, retry later (not in a loop)
	// DeclineClassSoftSCARequired - the issuer wants the customer present: send them through a
	//                               hosted session with SaveCard and charge the new method
	// DeclineClassSoftOther       - transient, one retry later is reasonable
	handleDecline(charge.DeclineClass, charge.DeclineCode)
case dominaite.ChargeStatusCancelled:
	// An authorization voided before capture; no money moved.
}

// When the customer removes the card:
err = client.RevokePaymentMethod(ctx, paymentMethodID) // 204, returns nil; 204 again if already revoked
var revokeErr *dominaite.RevokeError
if errors.As(err, &revokeErr) && revokeErr.ErrorCode == dominaite.RevokeErrorMerchantAPIUnavailable {
	// 503: nothing changed, retry later.
} else if revokeErr != nil {
	// 502 UPSTREAM_CONTRACT_ERROR: the provider refused for good, nothing changed. Contact support with the id.
}
```

A charge is signed exactly like a session and carries an `Idempotency-Key`, so a retry after a
timeout with the **same** key never charges the card twice: the gateway replays its first answer,
HTTP status included. The HTTP status is the contract on this route: 201 (or 200 on a replay)
returns the charge, 402 returns the charge too (`Status` `failed`), and 409,
422, 502 and 503 return a `*ChargeError` with `ErrorCode`, `HTTPStatus`, the gateway's message
and, when the gateway attached the charge row, `Charge` and `TransactionID`. Only authentication
(401/403), an id that is not yours (404, `*APIError` with `ErrorCode` `PAYMENT_METHOD_NOT_FOUND`),
validation (400, `*APIError`), rate limiting (429) and network failures or a 5xx without a code
keep their generic errors. `DeclineClass` and `DeclineCode` are empty unless the charge failed.
`DeclineClass` can be empty, for example when nobody declined the payment. An empty class is not
`hard`; if you retry, retry as for `soft_other`.

Set `AgreementID` to charge under an [agreement](#subscriptions-plans-and-agreements). The charge
must then be on the agreement's terms: its payment method, its consent, its currency and its
amount rule. A charge off those terms is refused with a 422 `*ChargeError` whose `ErrorCode`
names the rule. An agreement that is not yours is a 404 `*APIError` with `ErrorCode`
`AGREEMENT_NOT_FOUND`.

Revoking signs an empty key and an empty body, like `GetStatus`. A revoke that fails with
`*RevokeError` changed nothing: `MERCHANT_API_UNAVAILABLE` (503) is retryable,
`UPSTREAM_CONTRACT_ERROR` (502) is not. After a revoke the status read keeps the
`StoredPaymentMethod` with `Status` `revoked`, and a charge against it is refused with
`PAYMENT_METHOD_NOT_ACTIVE`. An id that is not yours is an `*APIError` with `HTTPStatus` 404.

## Verify-only sessions

A verify-only session saves the payer's card without a payment. Use it to put a card on file
before the first charge, for example at sign-up.

Verify-only sessions are off by default. We switch it on for your account. Until then, a
verify-only session is refused with a 403 `*AuthError` with `ErrorCode`
`VERIFY_ONLY_NOT_ENABLED`. Nothing is created, and the idempotency key is not spent.

```go
session, err := client.CreateCheckoutSession(ctx, dominaite.CreateCheckoutSessionParams{
	// Amount stays 0: the platform sets the verification amount.
	Currency:       "EUR",
	OrderReference: "card-check-customer-8817",
	VerifyOnly:     true,
	IdempotencyKey: "verify-customer-8817", // derive it from the customer, never per call
})
```

1. The checkout places a small authorization to check the card, and saves the card.
2. The platform releases the authorization within about 15 minutes. You and the payer are never
   charged.
3. `GetStatus` shows the result, with `VerifyOnly` true. A non-nil `StoredPaymentMethod` says
   that the card is verified. `Status` stays the raw status: `requires_capture`, then
   `cancelled` when the authorization is released.
4. The session sends a `verification.succeeded` or `verification.failed` webhook event. It never
   sends `payment.*` events.

`Amount` must be 0. `SaveCard` is implied. `Integration` must be empty or `IntegrationWidget`, and
`AgreementID` must be empty. The SDK refuses a negative amount before it sends anything. The API
refuses the other combinations with a 400.

## Subscriptions: plans and agreements

A plan is a price and a billing interval you sell. An agreement subscribes one customer to a
plan. The plan and agreement routes need a key with the `payments` scope. We switch subscription
sessions on for your account. Scheduled charges are a separate switch. Ask us for both.

### Plans

```go
plan, err := client.CreatePlan(ctx, dominaite.CreatePlanParams{
	Name:           "Gold",
	Amount:         2500, // per period, in minor units
	Currency:       "EUR",
	IntervalUnit:   dominaite.IntervalUnitMonth,
	IntervalCount:  3, // every 3 months; 0 sends nothing and the API uses 1
	TrialDays:      14,
	CancelURL:      "https://shop.example/account/cancel",
	IdempotencyKey: "plan-gold-quarterly", // derive it from YOUR plan record
})
// plan.ID == "plan_...": store it exactly as it is, it is case-sensitive
```

`IdempotencyKey` is required and signed. The same key with the same body answers the same plan
(HTTP 200 instead of 201), so a create whose answer you lost is safe to repeat. The same key
with a different body is refused with `IDEMPOTENCY_KEY_REUSED`.

Amount, currency and interval never change. To change a price, create a new plan, archive the
old one, and move your customers deliberately. `UpdatePlan` changes only the name, the trial
for agreements created from now on, and the cancel page. A nil field keeps its value:

```go
name, noCancelPage := "Gold plus", ""
plan, err = client.UpdatePlan(ctx, plan.ID, dominaite.UpdatePlanParams{
	Name:      &name,
	CancelURL: &noCancelPage, // "" removes the cancel page
})
```

`UpdatePlan` sends no idempotency key: the route takes none. `DeletePlan` archives the plan: it
accepts no new agreements, and its agreements continue unchanged. Deleting an archived plan
succeeds again. `ListPlans` returns at most 200 plans, active first, then newest first. It has
no pages: read a plan by id with `GetPlan`.

A plan that is not yours is a 404 `*APIError` with `ErrorCode` `PLAN_NOT_FOUND`. A field the
API refused is a 400 `*APIError`, and `Raw` carries `error.validationErrors`. A 5xx is a
`*TransportError`: nothing was created, so retry with the same key.

### Agreements

An agreement subscribes one customer to an active plan. It is created `pending`, and nothing is
charged:

```go
agreement, err := client.CreateAgreement(ctx, dominaite.CreateAgreementParams{
	PlanID:            plan.ID,
	CustomerReference: "customer-8817", // your own id for the customer
	IdempotencyKey:    "subscription-8817-gold",
})
// agreement.ID == "agr_...", agreement.Status == dominaite.AgreementStatusPending
```

The subscription session takes the first payment, saves the card and activates the agreement.
It is `CreateCheckoutSession` with `AgreementID` and `Consent`:

```go
session, err := client.CreateCheckoutSession(ctx, dominaite.CreateCheckoutSessionParams{
	Amount:         agreement.Amount, // exactly the agreement's amount on a plan without a trial
	Currency:       agreement.Currency,
	OrderReference: "subscription-8817-first",
	AgreementID:    agreement.ID,
	Consent: &dominaite.Consent{
		TextVersion: dominaite.ConsentTextVersionRecurring202609, // the platform text your page showed
		AcceptedAt:  "2026-10-01T09:30:00Z",
		IP:          customerIP,
	},
	IdempotencyKey: "subscription-8817-first",
})
```

On a plan without a trial, the session's payment is the first period. On a plan with a trial,
the session charges the amount you send. With scheduled charges on, the first scheduled charge
comes when the trial ends. The session saves the card whatever `SaveCard` says. A session refusal
is a `*RefusalError` with one of the `SubscriptionSessionRefusalCodes`. Until we switch
subscription sessions on, `CreateCheckoutSession` with `AgreementID` answers
`SUBSCRIPTIONS_NOT_ENABLED`. The agreement then stays `pending`.

With scheduled charges on, the platform charges the card each period after activation. It sends a
`charge.*` webhook event for each of those charges. Follow the agreement with the `agreement.*`
webhook events, or read it with `GetAgreement`. `GetStatus` on the session's transaction shows the
agreement as `Agreement`: its `ID`, `Status` and `NextChargeAt`. `Status` stays `pending` after a
declined or abandoned session, which means that the subscription did not start.

`CreateAgreement` also takes `StoredPaymentMethodID`, the `pm_` id of a card the customer
already saved.
`Consent` is then required: your own label for the wording the customer accepted, when, and from
which IP address. A variable-amount subscription (seat plus usage) sets `MaxAmountPerPeriod`, the
most one charge may be. It also requires `Consent`. A subscription session cannot take the first
payment of a variable agreement: it refuses with `AGREEMENT_VARIABLE_AMOUNT_UNSUPPORTED`.

`CancelAgreement` cancels from `pending`, `active` or `past_due`: no further charge is
scheduled, and a charge already placed is not reversed. Cancelling a cancelled agreement
succeeds again. The platform never cancels an agreement on its own: a `past_due` agreement stays
`past_due` until the period is paid on another card or you cancel it. `PastDueReason` says why
it is past due.

Coded refusals of the plan and agreement routes are an `*APIError` with `HTTPStatus` and
`ErrorCode`. None of them changes on a retry:

| Code | HTTP | Meaning |
|---|---|---|
| `PLAN_NOT_FOUND` | 404 | No plan with this id under your account. |
| `PLAN_NOT_ACTIVE` | 409 | `CreateAgreement`: the plan is archived. |
| `AGREEMENT_NOT_FOUND` | 404 | No agreement with this id under your account. |
| `AGREEMENT_ENDED` | 409 | `CancelAgreement`: the agreement already completed or failed. |
| `PAYMENT_METHOD_NOT_FOUND` | 404 | No stored payment method with this id under your account. |
| `PAYMENT_METHOD_NOT_ACTIVE` | 409 | The stored card is revoked, expired or retired. |
| `PAYMENT_METHOD_CURRENCY_MISMATCH` | 422 | The card was saved from a payment in another currency than the plan's. |
| `PAYMENT_METHOD_CURRENCY_UNKNOWN` | 422 | The currency of the card cannot be established. |
| `MAX_AMOUNT_BELOW_PLAN_AMOUNT` | 422 | `MaxAmountPerPeriod` is below the plan's amount. |
| `AGREEMENT_CONSENT_REQUIRED` | 422 | A stored card or a `MaxAmountPerPeriod` without `Consent`. |
| `IDEMPOTENCY_KEY_REUSED` | 422 | The key was first used for a different plan or agreement. |

A field the API refused is a 400 `*APIError`, and `Raw` carries `error.validationErrors`.

## Refunds

`CreateRefund` refunds a payment of your own account, in full or in part. With a payments key,
`transactionID` is the id `CreateCheckoutSession` or `ChargePaymentMethod` returned. The amount
is in minor units of the payment's currency, so convert with `ToMinorUnits` (HUF has 0
decimals):

```go
amount, err := dominaite.ToMinorUnits("1500", "HUF") // 1500
refund, err := client.CreateRefund(ctx, transactionID, dominaite.CreateRefundParams{
	Amount:         &amount, // nil refunds everything still refundable
	Reason:         "Returned item",
	IdempotencyKey: "refund-credit-note-77", // derive it from YOUR refund, never per attempt
})
// refund.RefundID == "re_...", refund.Status == dominaite.RefundStatusPending
```

A payments key refunds online (card-not-present) payments. A terminal key refunds a sale you
started with `CreateTerminalPayment`: pass `Transaction.ID` of the terminal payment as
`transactionID`. Each key gets 404 `PAYMENT_NOT_FOUND` for a payment of the other kind: a
payments key for a terminal sale, a terminal key for an online payment. Until
`GetTerminalPayment` shows `Transaction`, the refund of a terminal sale answers the same 404. A
key bound to one location refunds only the sales of its location. Whoever holds a key can refund
up to the paid amount of the payments that key sees, so keep the key on your server.

`IdempotencyKey` is required and signed, exactly as on a charge. Derive it from your return or
credit-note id: the same key always answers the same refund and never refunds twice, so on a
timeout retry with the **same** key. The same key with a different amount, reason or payment is
refused with `IDEMPOTENCY_KEY_REUSED`.

Leave `Amount` nil for a full refund: the SDK then sends no `amount` at all. It is a pointer so
that a partial refund that computed to zero is refused as a `*ValidationError` instead of turning
into a full refund. Partial refunds add up, and the amount may not exceed what is left after
earlier refunds and refunds still in progress. `Reason` is optional, at most 500 characters.

The gateway answers 202: the refund is **queued, not done**. Read it back with `GetRefund`, or
wait for `payment.refunded`, which fires once the money has moved. On that event
`Data.TransactionID` is the refund's own transaction, `Data.Amount` is the amount of that refund
and `Data.OriginalTransactionID` is the payment you refunded. A failed refund fires **no**
webhook, so poll `GetRefund` if you need to know about failures.

```go
refund, err := client.GetRefund(ctx, transactionID, refundID) // the RefundID you stored
if dominaite.IsRefundTerminal(refund.Status) {
	// succeeded: *refund.Amount is what was refunded
	// failed: refund.FailureCode says why
}
```

`Status` is `pending` (queued), `processing` (with the payment provider), `succeeded` or `failed`
(exported as the `RefundStatus*` constants); the last two are final. `Amount` is the amount
requested on `pending` (`nil` for a full refund), the amount being refunded on `processing` (`nil`
until a full refund has been sized), the amount actually refunded on `succeeded`, and always `nil`
on `failed`. `FailureCode` is set on `failed` only: `REFUND_AMOUNT_EXCEEDED`,
`PAYMENT_NOT_REFUNDABLE` or `REFUND_FAILED` (the `RefundFailure*` constants); treat a value you
do not recognise as `REFUND_FAILED`. A failed refund is final for its key: a new attempt needs a
new key. `CompletedAt` is set once the refund is final.

`ListRefunds` reads all refunds of one payment that were created through this API, and the
amounts that decide the next refund:

```go
list, err := client.ListRefunds(ctx, transactionID)
// list.RefundableAmount: what a new refund can take right now
// list.RefundedAmount: refunded so far, from every source
// list.Refunds: pending first, then processing, then succeeded and failed, newest first
```

A refund made in the dashboard or at the provider is not in `Refunds`, but `RefundedAmount`
counts it. A new refund appears in the list at the same moment `GetRefund` stops answering
`REFUND_NOT_FOUND`. `ListRefunds` signs an empty key and an empty body, like `GetRefund`, and
returns the same errors.

Coded refusals are a `*RefundError` with `HTTPStatus`, `ErrorCode` (the `RefundError*`
constants) and `Retryable`:

| Code | HTTP | Meaning | Retryable |
|---|---|---|---|
| `PAYMENT_NOT_FOUND` | 404 | No payment of the kind your key refunds with this id under your account: a payments key sees online payments only, a terminal key sees terminal sales only (and only once the terminal payment shows `Transaction`). | no |
| `REFUND_NOT_FOUND` | 404 | `GetRefund` only: not picked up yet right after the 202. Poll for up to 60 seconds. | yes |
| `PAYMENT_NOT_REFUNDABLE` | 422 | Not paid, already fully refunded, or everything left is already being refunded. Nothing queued, key not burnt. | no |
| `REFUND_AMOUNT_EXCEEDED` | 422 | More than what is left to refund; the message names the amount left. Nothing queued, key not burnt. | no |
| `IDEMPOTENCY_KEY_REUSED` | 422 | The key was first used for a different amount, reason or payment. | no |
| `DUPLICATE_REQUEST` | 409 | A request with this key is in flight. Retry with the **same** key after a second, for up to 120 seconds. | yes |
| `IDEMPOTENCY_KEY_REQUIRED` | 400 | The Idempotency-Key header was missing or too long. | no |

A 5xx means nothing was queued: it is a `*TransportError`, retry with the **same** key.
Authentication (401/403) and rate limiting (429) keep their generic errors.

## Register payments (terminal payments)

Your register can ask one of your card terminals to take a card payment. The register creates the
request, the Dominaite POS app on the terminal takes it, and the customer pays on the terminal.
These calls need a register key (a terminal key) with the `terminal-payments` scope. That key can
call only the terminal payment calls, plus `Ping`, `GetIntegrationContract` and the three refund
methods (see [Refunds](#refunds)). A payments key gets 403 `INSUFFICIENT_SCOPE` on the terminal
payment calls.

```sh
export DOMINAITE_TERMINAL_KEY_ID=dmk_...
export DOMINAITE_TERMINAL_SECRET=dms_...
export DOMINAITE_BASE_URL=https://api.staging.dominaite.com/payments
```

```go
client, err := dominaite.New(
	os.Getenv("DOMINAITE_TERMINAL_KEY_ID"),
	os.Getenv("DOMINAITE_TERMINAL_SECRET"),
	dominaite.WithBaseURL(os.Getenv("DOMINAITE_BASE_URL")),
)

// The order id carries the attempt: receipt-1042-a1 is attempt 1 of this sale.
key, err := dominaite.OrderIdempotencyKey("terminal", "receipt-1042-a1", 10100, "EUR")
payment, err := client.CreateTerminalPayment(ctx, dominaite.CreateTerminalPaymentParams{
	TID:            "T0001234",     // the TID you see on the terminal
	Amount:         10100,          // minor units: 101.00 EUR
	Currency:       "EUR",
	Reference:      "receipt-1042", // optional, your own reference
	IdempotencyKey: key,
})
if err != nil {
	var paymentErr *dominaite.TerminalPaymentError
	if errors.As(err, &paymentErr) && paymentErr.ErrorCode == dominaite.TerminalPaymentErrorBusy {
		// Another request is on this terminal. Retry with the SAME key once it ended.
	}
	return err
}

// Reads again and again (25 second long polls) until the status is final.
result, err := client.WaitForTerminalPayment(ctx, payment.ID)
if err != nil {
	return err // not a verdict on the payment: read it again, never start a second one
}
switch result.Status {
case dominaite.TerminalPaymentStatusApproved:
	// Paid. result.Result can have the card scheme and the masked card number.
	// result.Transaction is the payment record. It can arrive later than the status:
	// read the payment again with GetTerminalPayment.
case dominaite.TerminalPaymentStatusDeclined, // the terminal reported no charge
	dominaite.TerminalPaymentStatusExpired,   // no app took the request within 90 seconds
	dominaite.TerminalPaymentStatusCancelled: // no app took the request, and none can take it now
	// Read result.Transaction before you take another payment: a payment record that
	// shows a charge wins. A new attempt needs a NEW idempotency key: the next number, receipt-1042-a2.
case dominaite.TerminalPaymentStatusUnknown:
	// The terminal may have charged the card. Do NOT charge again by any other way.
	// Read the payment again later with GetTerminalPayment.
default:
	// The time limit passed first, or a status this SDK does not know: not final.
}
```

The three calls:

- `CreateTerminalPayment(ctx, params)` returns the new payment in status `pending` (HTTP 201). The
  `Idempotency-Key` is required and signed. Derive it from your sale and its attempt number, never at random per call. A retry of the same
  attempt (network error, 5xx) sends the same key. A new attempt uses the next number. Store the
  attempt count with the sale, so a crash cannot reuse or skip one. The same
  key with the same body answers the same payment (HTTP 200) and never starts a second one, so
  the client sends this call again after a network failure or a 5xx, except `IDENTITY_UNAVAILABLE`
  (503): that is the route's own answer, it is never sent again, and a new attempt needs a new
  key. A new key always starts a new payment. `Amount` is minor
  units, like a checkout session.
- `GetTerminalPayment(ctx, id, dominaite.WithTerminalPaymentWaitSeconds(n))` reads one payment. `n` is a whole
  number from 0 to 25: the answer is held until the status is final, or until the wait ends.
  Without the option the answer is immediate. A call with `WithTerminalPaymentWaitSeconds` is not cut by
  `WithTimeout`: it waits at least `n` seconds plus 10 seconds, for that call only. A context
  deadline still ends it. Only a read carries `Transaction`, the linked payment record
  (`Transaction.ID` is the `Data.TransactionID` of the `payment.*` webhooks).
- `WaitForTerminalPayment(ctx, id, dominaite.WithTerminalPaymentGiveUpAfter(d))` reads with the 25 second long
  poll until the status is final. The default limit is 400 seconds: the terminal app has 90
  seconds to take the request and 300 seconds for the result. The limit is checked between reads,
  so one read can run past it: a long poll holds up to 25 seconds, and the client's retries on a
  network error or a 5xx add more. If the limit passes first, it returns the last payment it
  read, and that status is not final. A cancelled context also ends the wait, with a
  `*TransportError` that wraps the context error. An error returned here does not mean the
  payment failed: read the payment again, and never start a second one for the sale.

`Status` is one of `TerminalPaymentStatuses`: `pending`, `claimed`, or one of
`TerminalPaymentFinalStatuses`: `approved`, `declined`, `unknown`, `cancelled`, `expired`. A final
status is a result, not an error, and the wait helper never fails for one. The status is open: a
value this SDK does not know comes back as sent, and counts as not final. These statuses are
separate from the checkout statuses. Do not use `IsPaid` or `IsTerminal` for a terminal payment
(`cancelled` is a status in both lists, with another meaning): use `IsTerminalPaymentFinal`.

`Transaction.Status` is the status of the payment record (for example `succeeded` or `failed`), not
one of the terminal payment statuses. Never check it against `approved`.

Fields the API leaves out read as empty: `Reference`, `ClaimedAt` and `CompletedAt` are empty
strings, and `Result` and `Transaction` are `nil`. `Result` is an empty struct, not `nil`, on an
`unknown` the terminal never reported. `Raw` holds the unparsed payment.

`CancelReason` is set on a `cancelled` payment only: the code the create answered. After
`TERMINAL_PAYMENT_DEVICE_OFFLINE` or `IDENTITY_UNAVAILABLE`, start again with a new idempotency key
(`TerminalPaymentError.RetryWithNewKey` says so); after `TERMINAL_PAYMENT_NO_DEVICE` or
`TERMINAL_PAYMENT_MULTIPLE_DEVICES`, fix the terminal app first.

**`unknown` ends the wait, not the question about the money.** The terminal may have charged the
card and we do not know yet. Do not charge the customer again by any other way (another request,
another terminal, cash) until you know. Read the payment again later: it can still move to
`approved` or `declined`. `declined`, `expired` and `cancelled` say the terminal reported no
charge or no app took the request. They do not prove the card was not charged: if `Transaction`
shows a charge, the payment record wins.

When a route refuses the request, the SDK returns a `*TerminalPaymentError` with `ErrorCode` (the
`TerminalPaymentError*` constants, listed in `TerminalPaymentErrorCodes`), `HTTPStatus` and
`Retryable`:

| `ErrorCode` | HTTP | What to do |
|---|---|---|
| `TERMINAL_BUSY` | 409 | Another request on this terminal is pending or claimed. Read your own earlier attempt, or retry with the **same** key once it ended, for at most 390 seconds. `Retryable` is true. |
| `TERMINAL_NOT_FOUND` | 404 | No terminal of yours with this TID, or at another location than your key. |
| `TERMINAL_NOT_IN_POS_MODE` | 409 | The terminal does not take payments from the Dominaite POS app. |
| `TERMINAL_PAYMENT_CURRENCY_MISMATCH` | 422 | The currency is not the one the terminal takes. |
| `TERMINAL_PAYMENT_NO_DEVICE`, `TERMINAL_PAYMENT_MULTIPLE_DEVICES` | 409 | No POS app, or more than one, is activated for the terminal. The request was cancelled. Use a **new** key after you fixed it. |
| `TERMINAL_PAYMENT_DEVICE_OFFLINE` | 409 | The app showed no sign of life for 2 minutes: the terminal is off, asleep or without network. The request was cancelled. If it was only asleep, wake it and retry at once with a **new** key. Otherwise check the terminal first. |
| `IDENTITY_UNAVAILABLE` | 503 | The terminal could not be reached on our side. The request was cancelled. Try again with a **new** key. The client does not retry it. |
| `TERMINAL_PAYMENT_NOT_FOUND` | 404 | Read only: no payment with this id under your account. |
| `INVALID_CURRENCY` | 400 | The currency is not an ISO 4217 code we know. |
| `IDEMPOTENCY_KEY_REQUIRED`, `IDEMPOTENCY_KEY_REUSED` | 400, 422 | The key was missing or too long, or it was first used for another tid, amount, currency or reference. |

These codes arrive as other errors. An `*AuthError` carries the 403 codes
`TERMINAL_PAYMENTS_NOT_ENABLED` (an Owner or Admin switches terminal payments on in the
location's settings) and `INSUFFICIENT_SCOPE`. A 503 `SERVICE_UNAVAILABLE` is a `*TransportError`
that the client retries with the same key. While terminal payments are off for the platform, the
create answers a plain `*APIError` 404.

## Status polling (fallback, and the reconciliation sweep)

**Prefer webhooks for learning that a payment resolved.** Polling is the right tool for three
narrower jobs: the reconciliation sweep, in-flight UX on `pending` and `processing` (which are
never webhooked), and local development before you have a public URL to deliver to.

Reaching for polling as your primary signal means holding an order open until you happen to ask
about it. Reaching for it as your *only* signal means a busy loop against a rate-limited
endpoint. Use both: webhooks for latency, the sweep for completeness.

```go
status, err := client.GetStatus(ctx, session.TransactionID)
// status.Status == "succeeded", status.OrderReference == "order-1042",
// status.Amount == 2500, status.Currency == "EUR", ...
```

`Status` is one of `pending`, `processing`, `succeeded`, `failed`, `refunded`,
`partially_refunded`, `cancelled`, `disputed`, `requires_capture`, `abandoned` (exported as the
`Status*` constants). While the session is still payable the response also carries `ExpiresAt`;
after that instant a `pending` session can only become `abandoned`. An unknown transaction id
returns an `*APIError` with `HTTPStatus` 404.

`succeeded` is the only value that means the payment is complete. Keep polling on `pending`,
`processing` and `requires_capture` - none of them is terminal. `IsPaid(status)` and
`IsTerminal(status)` encode exactly that: `IsPaid` is true for `succeeded` only; `IsTerminal` is
true for `succeeded`, `failed`, `cancelled`, `abandoned`, `refunded` and `partially_refunded`,
and false for everything else, unknown values included.

```go
if dominaite.IsPaid(status.Status) {
	markPaid(order)
} else if !dominaite.IsTerminal(status.Status) {
	pollAgainLater(order)
}
```

`PaymentMethod` says how the payer paid (`card`, `wallet`, `bank_transfer` or `sepa`, exported as
`PaymentMethodCategories`) and `WalletType` says which wallet when it is `wallet` (`apple_pay`,
`google_pay`, `samsung_pay`, exported as `WalletTypes`). Both are empty while the payment is still
open and on older transactions, and `WalletType` is empty for non-wallet payments. This is
reporting data, not a money-flow switch: a wallet payment refunds, captures and disputes exactly
like a card payment, so do not branch payment handling on it. A `WalletType` outside `WalletTypes`
is a wallet this SDK does not name yet; treat it as valid, not as an error.

`requires_capture` is **not** "unpaid": the payer has already paid and the funds are held
awaiting capture. Never treat it as an abandoned order.

Five fields describe declines, saved-card charges and subscriptions:

- `DeclineClass` is one of `DeclineClasses` on a failed payment. It can be empty, for example
  when nobody declined the payment.
- `IsRecurring` is true for a charge on a stored card without the payer present.
- `Agreement` is the agreement of a subscription session or charge, nil on a one-off.
- `Sequence` orders the read against the `charge.*` events of the same transaction. It is 0 on
  a checkout payment.
- `VerifyOnly` is true on a verify-only session.

Treat any status you do not recognise as still-open as well: a value the API adds later should
make you keep polling, never silently close an order that is still live.

Poll after the payer returns to you, or on your order timeout - not in a tight loop; the
endpoint is rate limited at 60 requests per minute per key and 120 per minute per IP. Going
over returns a `*RateLimitError`.

Both response types also carry `Raw` (`json.RawMessage`) with the unparsed payload, for fields
the structs do not model yet.

## Listing your transactions (reporting)

`ListTransactions` reads your card-not-present payments, one page at a time: checkout payments,
saved-card charges, subscription charges and verify-only sessions. It needs a
[reporting key](#what-we-switch-on-for-your-account) with the `transactions:read` scope.

```go
reporting, err := dominaite.New(reportingKeyID, reportingSecret, dominaite.WithBaseURL(baseURL))
params := dominaite.ListTransactionsParams{
	From: "2026-10-01T00:00:00Z", // inclusive
	To:   "2026-11-01T00:00:00Z", // exclusive, at most 31 days after From
}
for {
	page, err := reporting.ListTransactions(ctx, params)
	if err != nil {
		return err
	}
	for _, tx := range page.Items {
		record(tx) // tx.TransactionID, tx.Type, tx.Status, tx.Amount, tx.RefundedAmount, ...
	}
	if page.NextCursor == "" {
		break
	}
	params.Cursor = page.NextCursor
}
```

- The window is [`From`, `To`) on `CreatedAt`, in ISO 8601 UTC. Use the Z form:
  `t.UTC().Format(time.RFC3339)`.
- The rows come oldest first. Send `NextCursor` back as `Cursor`, with the same `From`, `To`,
  `SettledFrom`, `SettledTo` and `Status`, until it is empty. Paging never repeats or skips a row.
- `Limit` sets the page size, 1 to 100. 0 keeps the API default of 50. `Status` keeps only the
  payments that are now in that status.
- A row has its status at the time of the read. For a statement, end the window a few minutes
  in the past, so that payments still being written are not missed. Read the window again
  later to pick up changes such as refunds.
- A refund is not a row of its own: it shows on its payment as `RefundedAmount` and `Status`.
- `Type` is one of `TransactionTypes`. A `verification` row saved a card and is not a purchase,
  so leave it out of revenue.
- `Fee`, `NetAmount`, `SettledAt` and `PayoutID` are empty until the acquirer settles the
  payment, usually the next business day. `Fee` and `NetAmount` can still change after that.
- `NetAmount` is `Amount` minus the fee of this payment only, not the deductions on the payout.
- To get one settlement day, set `SettledFrom` to that day and `SettledTo` to the next day
  (`"2026-10-13"`, `"2026-10-14"`). Keep `From` and `To` wide enough to cover when those
  payments were created, for example the last 31 days.
- The SDK signs the path only. The query string is not part of the signature.

A window, settlement window, status, limit or cursor that the API refuses is a 400 `*APIError`
with `ErrorCode` `VALIDATION_ERROR`. `Raw` carries one `error.validationErrors` entry for each field.

## Hiding payer fields

`SkipPayerFields` lists the payer fields the hosted widget must not ask for, even when you do not
send them in `Customer`: `SkipPayerFieldFirstName`, `SkipPayerFieldLastName`, `SkipPayerFieldPhone`,
`SkipPayerFieldAddress`, `SkipPayerFieldCity`, `SkipPayerFieldPostalCode` and `SkipPayerFieldState`.
The gateway refuses any other value with a 400 `INVALID_SELECTION` `*APIError`. The SDK does not
check the values. Email cannot be skipped on a card payment: send `Customer.Email`, or the widget
asks for it. Fields you do send are hidden anyway, so list only the ones you do not have. With all
seven listed and `Customer.Email` sent, the widget asks only for the card. It applies to the widget
only: card fields never ask for these.

## Fields the SDK does not model yet

Every request struct with a body has an `Extra` map: `CreateCheckoutSessionParams`,
`ChargePaymentMethodParams`, `CreateRefundParams`, `CreatePlanParams`, `UpdatePlanParams`,
`CreateAgreementParams` and `CreateWebhookEndpointParams`. The SDK merges its keys into the JSON
body and signs the result. A key in `Extra` replaces the modelled field of the same name. Use it for
a field the API added after this SDK version; you do not need a new SDK release for it.

```go
params.Extra = map[string]any{"someNewField": "value"}
```

Every response type has a `Raw` field with the unparsed JSON, for fields the SDK does not model
yet. Status values, decline classes and event types are plain strings: a value this SDK does not
know is never an error.

## Errors

Every error the SDK returns satisfies the `dominaite.Error` interface and matches
`errors.Is(err, dominaite.ErrDominaite)`, so one catch-all works:

```go
var sdkErr dominaite.Error
if errors.As(err, &sdkErr) { ... }
```

For the specific kind, use `errors.As` with the concrete pointer type:

| Error | When | What to do |
|---|---|---|
| `*RefusalError` | The API answered with `success: false`. `ErrorCode` carries the reason. | Branch on `ErrorCode`. Do not blind-retry. |
| `*ChargeError` | `ChargePaymentMethod` answered 404, 409, 422, 502 or 503 with a charge code; `ErrorCode`, `HTTPStatus`, and `Charge`/`TransactionID` when the gateway attached the charge row. | Branch on `ErrorCode`; see [Stored payment methods](#stored-payment-methods-recurring). `CHARGE_OUTCOME_UNKNOWN`: poll `TransactionID`, never retry under a new key. |
| `*RevokeError` | `RevokePaymentMethod` answered 502 (`UPSTREAM_CONTRACT_ERROR`) or 503 (`MERCHANT_API_UNAVAILABLE`). Nothing changed. | 503: retry later. 502: contact support with the id. |
| `*RefundError` | `CreateRefund` or `GetRefund` answered 400, 404, 409 or 422 with a code; `ErrorCode`, `HTTPStatus` and `Retryable`. A failed refund is not an error: it is a `Refund` with `Status` `failed`. | Branch on `ErrorCode`; see [Refunds](#refunds). Retry with the same key only when `Retryable`. |
| `*TerminalPaymentError` | A terminal payment route answered with a code of `TerminalPaymentErrorCodes`; `ErrorCode`, `HTTPStatus`, `Retryable` (true for `TERMINAL_BUSY`) and `RetryWithNewKey` (true for `TERMINAL_PAYMENT_DEVICE_OFFLINE` and `IDENTITY_UNAVAILABLE`). | Branch on `ErrorCode`; see [Register payments](#register-payments-terminal-payments). |
| `*AuthError` | 401 or 403, on `HTTPStatus`. 401: `ErrorCode` is `INVALID_API_KEY`, `INVALID_SIGNATURE`, `TIMESTAMP_OUT_OF_RANGE`, or `IP_NOT_ALLOWED`. 403: the request was signed correctly, but the key may not do this. `ErrorCode` is `INSUFFICIENT_SCOPE` (the key does not hold the scope of the route), `VERIFY_ONLY_NOT_ENABLED` or `TERMINAL_PAYMENTS_NOT_ENABLED`. | 401: fix the key id, secret, server clock, or allowlist. 403 `INSUFFICIENT_SCOPE`: use a key that holds the scope. 403 `VERIFY_ONLY_NOT_ENABLED`: we switch it on for your account. 403 `TERMINAL_PAYMENTS_NOT_ENABLED`: an Owner or Admin of your account switches terminal payments on in the location's settings. Never retry-loop. |
| `*RateLimitError` | 429. `ErrorCode` is `RATE_LIMIT_EXCEEDED`, or on a charge `CHARGE_VELOCITY_EXCEEDED` or `CHARGE_DECLINE_RATE_EXCEEDED`. `RetryAfterSeconds` carries the `Retry-After` header when the API sent one as integer seconds; `HasRetryAfter` tells "wait 0s" apart from "the API did not say". `Raw` is the whole envelope. | Back off, then reschedule with the **same** idempotency key. The SDK never retries this for you. |
| `*TransportError` | Network failure, timeout, or a 5xx without a code of the route. Wraps the cause, reachable with `errors.Unwrap`. `HTTPStatus` is the 5xx (0 when no response arrived), `ErrorCode` its code when it had one (`MERCHANT_API_UNAVAILABLE`, `INTERNAL_ERROR`), `Raw` its envelope. A 5xx classifies on the status, so an HTML or empty error page from an overloaded edge is still retryable. | The client already retried it. Retry later with the **same** idempotency key. |
| `*APIError` | Any other rejecting or unexpected response; `HTTPStatus` and `ErrorCode` carry the details. `Raw` is the whole envelope of a rejection, with `error.params` and `error.validationErrors`. | Inspect. A storefront refusal lands here (see [Storefront errors](#storefront-errors)). A 3xx means a proxy or a wrong base URL answered with a redirect - the SDK never follows one. A replayed idempotency key does not land here; it comes back as a `*RefusalError`. |
| `*ValidationError` | Bad arguments (non-positive amount outside a verify-only session, missing field or idempotency key, malformed key id). | Fix the call; nothing was sent. |
| `*WebhookVerificationError` | `VerifyWebhook` rejected an inbound delivery; `Reason` carries which check failed. | Answer 400 with no detail. See [Webhooks](#rejections). |

Every error built from a response carries `RequestID`: the `Dominaite-Request-Id` header, or
`metadata.requestId` in the body when the header is absent. Results carry it too, on
`RequestID`. Quote it when you ask support about a call. It is empty when no response arrived,
and on a `*ValidationError` or a `*WebhookVerificationError`.

```go
var chargeErr *dominaite.ChargeError
if errors.As(err, &chargeErr) {
	log.Printf("charge refused: %s (request %s)", chargeErr.ErrorCode, chargeErr.RequestID)
}
```

The code lists are exported for each route: `ChargeErrorCodes`, `SessionRefusalErrorCodes`,
`RefundErrorCodes`, `TerminalPaymentErrorCodes`, `RecurringErrorCodes`, `WebhookErrorCodes`, and for each group of the gateway's contract,
`AuthenticationErrorCodes`, `AuthorizationErrorCodes`, `IdempotencyErrorCodes`,
`StorefrontErrorCodes`, `TransientErrorCodes`, `ValidationErrorCodes` and `VersioningErrorCodes`.

`UNSUPPORTED_API_VERSION` (`ErrorCodeUnsupportedAPIVersion`, HTTP 400, not retried) means a
`Dominaite-Version` header named a version the API does not know. Nothing ran. `error.params` has
`requested` and `supported`. The SDK does not send that header. It arrives as an `*APIError`.

Refusal codes on `RefusalError.ErrorCode`, exported as `ErrorCode*` constants:

- `PAYMENT_PROCESSING_UNAVAILABLE` (`ErrorCodePaymentProcessingUnavailable`) - card payments are
  off right now; retry later with the same key.
- `DUPLICATE_REQUEST` (`ErrorCodeDuplicateRequest`) - a session for this idempotency key exists
  but cannot be handed back yet, or expired within the last few minutes. Re-POST the same key
  shortly, never a fresh one.
- `ALREADY_PROCESSED` (`ErrorCodeAlreadyProcessed`) - this idempotency key's payment already
  completed.
- `PRIOR_ATTEMPT_FAILED` (`ErrorCodePriorAttemptFailed`) - a prior attempt with this key failed
  terminally; use a fresh key.
- `IDEMPOTENCY_KEY_REUSED` (`ErrorCodeIdempotencyKeyReused`) - same key sent with a different
  amount, currency or `SaveCard`; a re-priced order needs a new key.
- `STOREFRONT_MISMATCH` (`ErrorCodeStorefrontMismatch`) - the key was first used for a different
  storefront.

### Storefront errors

When a merchant runs more than one website, each session is filed under a storefront (an online
location). A storefront refusal comes back as an `*APIError` with `HTTPStatus` and `ErrorCode`,
nothing was minted, and a retry will not change it, so the client returns it at once:

| `ErrorCode` | HTTP | Meaning |
|---|---|---|
| `STOREFRONT_NOT_WHITELISTED` (`ErrorCodeStorefrontNotWhitelisted`) | 409 | The site's domain is not whitelisted with the payment provider yet. Contact Dominaite support to finish it; until then this site cannot take payments. |
| `STOREFRONT_INACTIVE` (`ErrorCodeStorefrontInactive`) | 409 | The storefront was deactivated or deleted. |
| `STOREFRONT_MISMATCH` (`ErrorCodeStorefrontMismatch`) | 400 | The API key is bound to one storefront and the request named another. (On a replay of an existing key this is a `*RefusalError` instead.) |

```go
var apiErr *dominaite.APIError
if errors.As(err, &apiErr) {
	switch apiErr.ErrorCode {
	case dominaite.ErrorCodeStorefrontNotWhitelisted, dominaite.ErrorCodeStorefrontInactive:
		// Show "checkout unavailable" and alert your ops; do not retry in a loop.
	case dominaite.ErrorCodeStorefrontMismatch:
		// Configuration bug: this key belongs to another site.
	}
}
```

### Recovering from a replay refusal

When your idempotency key collides with an earlier attempt, the refusal names the transaction it
collided with, so you can reconcile instead of minting a second payment:

```go
session, err := client.CreateCheckoutSession(ctx, params)

var refusal *dominaite.RefusalError
if errors.As(err, &refusal) && refusal.TransactionID != "" {
	status, err := client.GetStatus(ctx, refusal.TransactionID)
	// Now you know what the earlier attempt actually did.
}
```

`RefusalError.TransactionID` is empty when the API did not name one (a concurrent-race
`DUPLICATE_REQUEST` knows the key is taken but not yet by which row), so check it before use.
The full refusal payload is on `RefusalError.Raw`.

One replay is not a refusal at all. A session that expired unpaid is superseded: from a few
minutes past its expiry, re-POSTing the same key returns an ordinary success with a fresh
session (a new `TransactionID`, same key), so a customer who comes back late just pays. Keep
the order-derived key for the life of the order to keep that path open. The band is not
endless - once the platform has independently closed the attempt (about an hour past expiry),
the replay answers `PRIOR_ATTEMPT_FAILED` and the key is spent; reconcile through `GetStatus`
and use a fresh key.

## Reading the API contract

`GetIntegrationContract` reads the API's machine-readable contract: its routes, fields, error
codes and vocabularies, as the API serves them now. The route is public, so it needs no scope.
`Version`, `Statuses` and `WebhookEventCatalog` are typed; everything else is on `Raw`.

```go
contract, err := client.GetIntegrationContract(ctx)
if err != nil {
	return err
}
log.Printf("contract version %s", contract.Version) // e.g. 2026-09-16
```

## Verifying your signing

Run `go test ./...` before you touch the live API. The SDK signs for you, but the recipe is
pinned by an offline known-answer vector shared with the gateway and the dashboard, and the
suite reproduces it byte-for-byte. If that test fails, nothing else matters.

If you ever hand-roll the signing (or debug an `INVALID_SIGNATURE`), `Sign` is exported:

```go
dominaite.Sign(dominaite.SignInput{
	Secret:         "dms_...",
	Timestamp:      "1755302400",                           // unix SECONDS
	Method:         "POST",
	Path:           "/merchant-api/checkout/sessions",      // path only, no host
	IdempotencyKey: "00000000-0000-4000-8000-000000000001", // "" for GET
	Body:           `{"amount":2500,"currency":"EUR","orderReference":"order-1042"}`, // "" for GET
})
// "8f5fba0b29a8eea81b76a0e6d7119e79ec68f586910f77713b045652e5ce9b74"
```

Printing a `SignInput` or a `Client` **itself** is safe: both redact the secret under `%v`,
`%+v`, `%#v` and `%s`, so a debug log shows `dms_***redacted***` and every other field.
`SignInput` also carries `json:"-"` on `Secret`, so JSON encoders drop it.

Two cases the redaction cannot reach, because neither goes through the `String` method:

- A `SignInput` or `Client` sitting in an **unexported field of your own struct**, printed by
  printing that outer struct. `fmt` cannot call methods on values it reaches by reflection, so
  it dumps the fields raw: a by-value field leaks under `%v`, `%+v` and `%s`, and even the
  usual `client *dominaite.Client` field leaks under `%s`.
- Any encoder that walks the struct instead of printing it. `SignInput` is covered by the tag;
  anything else you build around your secret is not.

Keep the secret out of structured logs entirely rather than relying on redaction.

The signed payload is five lines:
`"{timestamp}\n{METHOD}\n{path}\n{idempotencyKey}\n{sha256hex(body)}"`, signed as lowercase hex
HMAC-SHA256 with your secret, UTF-8 throughout. GET signs an empty idempotency key and an empty
body, and sends no `Idempotency-Key` header.

## Versioning and support

The SDK is 0.x on purpose. A minor release (for example 0.6 to 0.7) can contain a breaking
change. A patch release (0.6.0 to 0.6.1) does not. `CHANGELOG.md` lists every breaking change
and what to do about it.

`go.mod` records the exact version you build with, so nothing moves until you ask. Upgrade on
purpose with `go get github.com/dominaite/merchant-sdk-go@v0.9.0`, and read `CHANGELOG.md`
first. `go get -u` can take you to a new minor version, which can break your build.

The SDK needs Go 1.21 or later. CI tests it on Go 1.21 and on the current stable Go.

When the API marks your SDK version as deprecated, it sends a `Dominaite-Sdk-Notice` header.
The client logs it as one `slog.LevelWarn` warning for each distinct notice (see
[Logging and warnings](#logging-and-warnings)). The warning names the version to upgrade to and
the sunset date when the notice carries them. Send the client's warnings to a log you read
with `WithLogger`, so you see the notice before the sunset date. A response without the header
changes nothing.
