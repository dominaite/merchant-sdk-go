# Changelog

## Unreleased

### Breaking

- `CreateCheckoutSessionParams.SaveCard` is now `*bool`, not `bool`. A new helper `Bool(v bool) *bool`
  builds the pointer. Migrate `SaveCard: true` to `SaveCard: dominaite.Bool(true)`.
- `false` is now sent. `dominaite.Bool(false)` puts `"saveCard": false` in the body: a one-off
  payment, with the checkout's save-card checkbox hidden. `nil` still sends nothing, so the
  checkout shows the checkbox. The `Extra["saveCard"] = false` workaround from 0.8.0 is no longer
  needed. Remove it.

### Added

- The SDK knows the error code `UNSUPPORTED_API_VERSION` (400, not retried), from contract
  version 2026-10-17: `ErrorCodeUnsupportedAPIVersion` and the list `VersioningErrorCodes`.
- Register payments (terminal payments): `CreateTerminalPayment`, `GetTerminalPayment` and
  `WaitForTerminalPayment`. They need a register key with the `terminal-payments` scope.
  `WaitForTerminalPayment` reads with the 25 second long poll until the status is final, and
  returns on every final status, `unknown` included. `unknown` means the card may be charged: do
  not charge again, read the payment again later. An answer with no `status` or no `id` is an
  `*APIError`. Options: `WithTerminalPaymentWaitSeconds` and `WithTerminalPaymentGiveUpAfter`.
- `TerminalPaymentStatuses`, `TerminalPaymentFinalStatuses`, `IsTerminalPaymentFinal`,
  `TerminalPaymentErrorCodes`, `*TerminalPaymentError` and the `TerminalPaymentError*` and
  `TerminalPaymentStatus*` constants. The statuses are separate from the checkout statuses. Do
  not use `IsPaid` or `IsTerminal` for a terminal payment (`cancelled` is in both lists): use
  `IsTerminalPaymentFinal`.
- `WebhookData.TerminalPayment` on the `payment.succeeded` and `payment.failed` webhook data.
- A 403 `TERMINAL_PAYMENTS_NOT_ENABLED` is an `*AuthError` with a message that says where to
  switch terminal payments on.
- `examples/terminal-payment`.
- `TerminalPayment.CancelReason` on a cancelled payment, and `TerminalPaymentError.RetryWithNewKey` for
  `TERMINAL_PAYMENT_DEVICE_OFFLINE` and `IDENTITY_UNAVAILABLE`.

### Changed

- Docs only: a terminal key refunds the terminal sales its own terminal payments started
  (through `Transaction.ID`), and `PAYMENT_NOT_FOUND` on a refund means no payment of the kind
  your key refunds. The old text said a payment made on a terminal cannot be refunded.

## 0.8.0

- `CreateCheckoutSessionParams.SkipPayerFields`: payer fields the checkout widget must not ask
  for. New type `SkipPayerField` with seven constants (`SkipPayerFieldFirstName` and so on). The
  gateway refuses any other value with 400 `INVALID_SELECTION`; the SDK does not check them.
- The `SaveCard` docs now say that `true` hides the checkout's save-card checkbox. An explicit
  `saveCard: false` (one-off payment, checkbox hidden) is sent with
  `Extra["saveCard"] = false`. The `SaveCard` field itself does not change.

## 0.7.0

### Breaking

- The client retries failed calls on its own, 2 times by default. Every GET and every POST
  that carries an idempotency key is covered, except `CreateWebhookEndpoint`. Only a
  `*TransportError` and `PAYMENT_PROCESSING_UNAVAILABLE` are retried. The charge route's 503
  `PAYMENT_METHOD_CHARGES_DISABLED` is not: it holds until saved-card charges are switched on
  for your account. Each attempt sends the same idempotency key and body. Pass `WithMaxRetries(0)` to keep the 0.6.0 behaviour of one attempt per call.
- The timeout is per attempt. With retries, one call can take up to (maxRetries + 1) x the
  timeout plus the waits between attempts: 3 x 45s plus up to 1.5s at the defaults. Put a
  deadline on the context when a caller waits on the answer.
- Some failures now arrive as a different error type. Check the order and the targets of your
  `errors.As` checks:
  - On `ChargePaymentMethod`, a coded 404 (`PAYMENT_METHOD_NOT_FOUND`, `AGREEMENT_NOT_FOUND`)
    is a `*ChargeError`. It was an `*APIError`.
  - On `ChargePaymentMethod` and `RevokePaymentMethod`, a 5xx whose code is not one of the
    route's own codes (for example a 500 `INTERNAL_ERROR`) is a `*TransportError`
    with that code on `ErrorCode`. It was a `*ChargeError` or a `*RevokeError`.
- `CreateCheckoutSessionWithRetry` and `RetryOptions` are deprecated. The method still works
  with its own budget, but its waits are now random (full jitter) instead of a fixed doubling,
  and `Attempts` 0 now uses the client's budget.

### Added

- `RequestID` on every result and on every error built from a response. It is the
  `Dominaite-Request-Id` header, or `metadata.requestId` in the body when the header is
  absent. Production sends only the body field. The debug line logs the same id.
- `WithMaxRetries(n)`. The wait before retry n (0 for the first) is a random time between 0
  and 500ms x 2^n, capped at 8 seconds. A 429 is never retried and keeps `RetryAfterSeconds`.
  Each retry logs a warning.
- `TransportError.HTTPStatus`, `ErrorCode` and `Raw` for a 5xx.
- Typed webhook data. `WebhookData.PaymentMethod` and `WalletType` on `payment.*` and
  `verification.*` events. `WebhookData.Charge` (`*ChargeWebhookData`) on `charge.*` events
  and `WebhookData.Agreement` (`*AgreementWebhookData`) on `agreement.*` events, with the
  `ChargeOutcome*` constants. Data that does not fit leaves them nil and stays on
  `WebhookData.Raw`; the event still verifies.
- Error code lists: `AuthenticationErrorCodes`, `IdempotencyErrorCodes`,
  `TransientErrorCodes`, `ValidationErrorCodes`, `SessionRefusalErrorCodes`,
  `RecurringErrorCodes` and `WebhookErrorCodes`, with their constants. `ChargeErrorCodes` now
  holds every code the charge route answers, the agreement codes included.

### Fixed

- A payment method id with uppercase letters is sent and signed in lowercase, as the API
  signs it. Before, such a call could fail with `INVALID_SIGNATURE`.
- A 401 keeps the API's own message, followed by the SDK's hint.

## 0.6.0

### Breaking

- The base URL is required. The client no longer falls back to production when you leave it
  out, so an unset environment variable cannot send sandbox credentials to production.
  `New` returns a `*ValidationError` when `WithBaseURL` is missing, empty or whitespace. Pass
  `dominaite.SandboxBaseURL` (`https://api.staging.dominaite.com/payments`) or
  `dominaite.ProductionBaseURL` (`https://api.dominaite.com/payments`), or your own value.
- `DefaultBaseURL` is removed. Use `ProductionBaseURL`.

### Added

- The User-Agent is now `dominaite-go/<version> (go <go version>)`, then the `WithUserAgent`
  suffix. 0.5.x sent `(go1.x.y)`. A suffix with a control character makes `New` return a
  `*ValidationError`.
- `WithLogger(*slog.Logger)`: the SDK's warnings, at `slog.LevelWarn`. Without it they go to
  `slog.Default()`. The SDK warns once per distinct `Dominaite-Sdk-Notice` response header
  (sent when your SDK version is deprecated), before each retry in
  `CreateCheckoutSessionWithRetry`, and when `Ping` reports a clock skew above 60 seconds.
- Debug log, off by default: a logger passed with `WithLogger` gets one line per request at
  `slog.LevelDebug`, with the method, path, status, time in ms, the `Dominaite-Request-Id`
  response header and the idempotency key. No line holds the secret, the signature, the
  cashier token, a query string or a body.

## 0.5.2

### Added

- Billing address on the payer: `Customer.Address`, `City`, `PostalCode` and `State`, all optional.
  Address is one line, at most 200 characters; city at most 100; postal code at most 20. State
  is the state or province code, at most 50 characters, and only used for the United States,
  Canada and Australia. The widget does not ask the payer for a field that you send. A value
  that is too long fails with 400 `VALIDATION_ERROR`, code `MAX_LENGTH`.

## 0.5.1

### Added

- Settlement fields on `Transaction`: `Fee` and `NetAmount` (`*int64`, MINOR units),
  `SettledAt` (ISO 8601 UTC at midnight) and `PayoutID`. Nil or empty until the acquirer
  settles the payment, usually the next business day. `NetAmount` is `Amount` minus the fee of
  this payment only.
- Settlement window on `ListTransactionsParams`: `SettledFrom` and `SettledTo`, dates in the
  form `2026-10-13`, sent together. `From` and `To` are still required. The signed path still
  carries no query string.

## 0.5.0

### Added

- Wallet reporting: `CheckoutStatus.PaymentMethod` (how the payer paid) and
  `CheckoutStatus.WalletType` (which wallet, when it was one). Empty while the payment is open
  and on older transactions; an unknown `WalletType` is a valid wallet, not an error. Reporting
  data only: a wallet payment refunds, captures and disputes like a card payment.
- `PaymentMethodCategories` (`card`, `wallet`, `bank_transfer`, `sepa`) and `WalletTypes`
  (`apple_pay`, `google_pay`, `samsung_pay`), with the `PaymentMethod*` and `WalletType*`
  constants.
- Contract fixtures: the `wallets` section and `paymentMethod`/`walletType` in the status read
  fields and examples.
- Webhook identification fields: `WebhookData.OrderReference`, `WebhookData.OrderID`,
  `WebhookData.Description`, `WebhookData.PaymentMethodBrand` and `WebhookData.PaymentMethodLast4`
  on `payment.*` events. Empty when null or absent. Refund and cancel events carry the original
  payment's `OrderReference`. The README lists every identification field a `payment.*` event
  carries.
- Wire contract fixture: regenerated from the production contract. It adds the
  `errorCodes.authorization` group (403 `INSUFFICIENT_SCOPE`), which `ErrorCodeInsufficientScope`
  and `AuthorizationErrorCodes` name.
- Verify-only sessions: `CreateCheckoutSessionParams.VerifyOnly` saves the payer's card without
  a payment. `Amount` must be 0; the platform sets the verification amount. We switch it on for
  your account; until then the session is refused with 403 `VERIFY_ONLY_NOT_ENABLED`.
  `Extra["verifyOnly"]` keeps working and still wins over the field.
- Session fields: `LocationID` (the storefront), `AgreementID` (the subscription session of a
  pending agreement) and `Consent` (`TextVersion`, `AcceptedAt`, `IP`), with
  `ConsentTextVersionRecurring202609`.
- `SubscriptionSessionRefusalCodes` and the `ErrorCodeAgreement*` and
  `ErrorCodeSubscriptionsNotEnabled` constants: the refusal codes of a subscription session.
- `ChargePaymentMethodParams.AgreementID`: charge under an agreement, on its terms.
- `Extra` on `ChargePaymentMethodParams` and `CreateRefundParams`, as on
  `CreateCheckoutSessionParams`: extra body fields, merged in and signed. A key in `Extra` replaces
  the modelled field of the same name.
- `GetIntegrationContract`: reads the API's machine-readable contract
  (GET `/merchant-api/integration/contract`). The route is public, so it needs no scope.
  `Version`, `Statuses` and `WebhookEventCatalog` are typed; the rest is on `Raw`.
- `ListRefunds`: the refunds of one payment created through this API, with `RefundedAmount` and
  `RefundableAmount` (GET `/merchant-api/payments/{transactionId}/refunds`). Errors as
  `GetRefund`.
- Plans: `CreatePlan`, `ListPlans`, `GetPlan`, `UpdatePlan` and `DeletePlan` (archives), on
  `/merchant-api/plans`. `UpdatePlan` sends no idempotency key. Plan ids are sent exactly as
  given. New `PlanStatus*` and `IntervalUnit*` constants, and `ErrorCodePlanNotFound`.
- Agreements: `CreateAgreement`, `GetAgreement` and `CancelAgreement`, on
  `/merchant-api/agreements`. `Agreement` models every field the API returns, with
  `PastDueReason`, `PastDueAt` and the consent receipt. New `AgreementStatus*` and
  `PastDueReason*` constants, and error code constants for the agreement refusals.
- Webhook endpoints: `CreateWebhookEndpoint`, `ListWebhookEndpoints` and
  `DeleteWebhookEndpoint`, on `/merchant-api/webhooks`. They need a key with the
  `webhooks:manage` scope. `WebhookEndpoint.Secret` is set on the first answer only; printing
  the endpoint and JSON logging never show it. New `WebhookEndpointStatus*` constants and
  `ErrorCodeWebhook*` codes.
- `ListTransactions`: one page of your card-not-present payments in a [from, to) window,
  oldest first, with `NextCursor` paging. It needs a key with the `transactions:read` scope.
  The SDK signs the path only; the query string is not part of the signature. New
  `TransactionType*` constants.
- Event constants for the agreement, charge and verification webhooks:
  `EventAgreementActivated`, `EventAgreementPastDue`, `EventAgreementCancelled`,
  `EventChargeSucceeded`, `EventChargeFailed`, `EventChargeRetrying`,
  `EventVerificationSucceeded` and `EventVerificationFailed`.
- The status read models `VerifyOnly`, `DeclineClass`, `IsRecurring`, `Agreement`
  (`CheckoutStatusAgreement`) and `Sequence`. `CheckoutSession` models `VerifyOnly` and
  `AgreementID`, and `PaymentMethodCharge` models `AgreementID` and `Sequence`. Before, these
  were readable only from `Raw`. The shared response fixture lists the new fields.
- `WebhookData.VerifyOnly` and `WebhookData.DeclineClass`. `DeclineClass` is set on
  `payment.failed`, `verification.failed`, `charge.failed` and `charge.retrying`, and can be
  empty, for example when nobody declined the payment. A null or absent value reads as empty.
- `APIError.Raw`: the whole envelope of a rejection, so `error.params` and
  `error.validationErrors` are readable.
- `AuthError.HTTPStatus`: 401 or 403.
- `RateLimitError.Raw`, the whole envelope of a 429, and the rate limit codes
  `ErrorCodeRateLimitExceeded`, `ErrorCodeChargeVelocityExceeded` and
  `ErrorCodeChargeDeclineRateExceeded`. The charge limits put their window and limit under
  `error.params`.

### Changed

- `CreateCheckoutSession` accepts `Amount` 0 for a verify-only session. Every other session still
  refuses an amount of 0 or less before sending.
- Docs: `DeclineClass` can be empty, for example when nobody declined the payment. An empty
  class is not `hard`.
- A 403 no longer tells you to check your key id, secret and server clock. That hint is for a
  401 only. 403 `INSUFFICIENT_SCOPE` repeats the API message, which names the missing scope.
  403 `VERIFY_ONLY_NOT_ENABLED` (`ErrorCodeVerifyOnlyNotEnabled`) says that we switch verify-only
  sessions on for your account. Both are still an `*AuthError`.

## 0.4.0

### Added

- Card fields: `CreateCheckoutSessionParams.Integration` (`IntegrationWidget` or
  `IntegrationFields`, omitted when empty), and `CheckoutSession.Integration` and
  `CheckoutSession.ClientSecret` on the response. `ClientSecret` is set only for fields
  sessions. Card fields are enabled per merchant on request; see the README.
- Contract fixture: `integrationVocabulary`, the two new checkout fields and a fields session
  example.
- Processor reference: `CheckoutStatus.PSPReference` and `WebhookData.PSPReference` on `payment.*`
  events. The payment processor's reference for the transaction, empty until known and on a sale
  settled by reconciliation without a processor webhook. Refund and cancel events carry the
  original sale's reference. Not on `charge.*` events.
- Contract fixture: `pspReference` in the status read fields and examples.

## 0.3.1

### Added

- `WebhookEvent.APIVersion`: the dated payload version (`apiVersion`, currently `2026-09-25`)
  every webhook envelope now carries. Empty on deliveries from a gateway that predates it.
- `WebhookData.Sequence`: the per-object `data.sequence` on `agreement.*` and `charge.*` events.
  Keep the highest one processed per object and drop anything not higher; order by it, never by
  `createdAt`. Zero when absent. The README documents the object keys.
- Refunds: `CreateRefund` and `GetRefund` on `/merchant-api/payments/{transactionId}/refunds`.
  `CreateRefundParams.IdempotencyKey` is required and signed; a nil `Amount` sends no amount and
  refunds everything still refundable. `Refund`, the `RefundStatus*` constants with
  `RefundStatuses` and `IsRefundTerminal`, the `RefundFailure*` failure codes, and
  `*RefundError` with the `RefundError*` codes and `Retryable` (`DUPLICATE_REQUEST`,
  `REFUND_NOT_FOUND`). A failed refund is a `Refund` with `Status` `failed`, not an error, and
  fires no webhook.
- `WebhookData.StoredPaymentMethod`: the card a `SaveCard` session stored, on `payment.*`
  events, as the same `StoredPaymentMethod` type the status read returns. `nil` when no card was
  saved, and also on some sales where the card was stored after the approval was announced;
  `GetStatus` stays the source of truth.
- Contract fixture refreshed with the refund endpoints and vocabularies.

## 0.3.0

### Breaking

- `IdempotencyKey` is required on `CreateCheckoutSession`, `CreateCheckoutSessionWithRetry` and
  `ChargePaymentMethod`, and must be 1 to 100 visible ASCII characters (`0x21` to `0x7E`). The
  SDK no longer generates a random key; an empty, blank, too long or non-ASCII key is a
  `*ValidationError` and nothing is sent.

  Migration: set `IdempotencyKey` on every call with
  `dominaite.OrderIdempotencyKey("checkout", orderID, amountMinor, currency)` (for charges, derive
  it from the billing period). Never generate a fresh key per call: the same order at the same
  amount must replay the open session.

The module path does not change; this ships as tag `v0.3.0`.

### Added

- `OrderIdempotencyKey` builds `{scope}-{orderId}-{amountMinor}-{CURRENCY}`.
- `ErrorCode*` constants: `STOREFRONT_NOT_WHITELISTED` (409), `STOREFRONT_INACTIVE` (409),
  `STOREFRONT_MISMATCH` (400), `ALREADY_PROCESSED`, `PRIOR_ATTEMPT_FAILED`, `DUPLICATE_REQUEST`,
  `PAYMENT_PROCESSING_UNAVAILABLE`, `IDEMPOTENCY_KEY_REUSED`. Storefront refusals arrive as an
  `*APIError` with `HTTPStatus` and `ErrorCode`.
- `ToMinorUnits` and `CurrencyExponent`: exact decimal string to minor units by the gateway's
  currency table. HUF is whole forints (0 decimals, unlike ISO 4217). ISK, KRW, OMR, JOD and TND
  are refused as not supported.
- `IsPaid` and `IsTerminal` status helpers.
- `CreateCheckoutSessionWithRetry` also retries the HTTP 200 refusal form of
  `PAYMENT_PROCESSING_UNAVAILABLE`, with the same key.
- Stored payment methods: `SaveCard`, `ChargePaymentMethod`, `RevokePaymentMethod`.
- Saved cards can be `retired`: the platform stopped the card on its own and it never becomes
  active again. `StoredPaymentMethodStatusRetired`, `StoredPaymentMethod.RetiredReason` (empty
  unless retired) and the `RetiredReason*` constants with `StoredPaymentMethodRetiredReasons`
  (`hard_decline`, `chargeback`, `source_sale_reversed`).
- `StorefrontErrorCodes` lists the three storefront codes in the contract's order.
- Contract fixtures refreshed from the gateway (contract version 2026-09-16).

### Fixed

- Docs no longer claim a replayed key never hands the session back: the gateway returns the
  original open session.

Earlier releases: see the git tags.
