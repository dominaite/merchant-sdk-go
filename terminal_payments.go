package dominaite

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// TerminalPaymentsPath is the canonical path of register payments. POST
	// creates one; GET TerminalPaymentsPath + "/{id}" reads it. The query
	// string of the read is never part of the signature.
	TerminalPaymentsPath = "/merchant-api/terminal-payments"

	// maxTerminalPaymentWaitSeconds is the longest hold the read accepts.
	maxTerminalPaymentWaitSeconds = 25
	// longPollMargin is the time a long poll gets on top of its wait, so the
	// client timeout never cuts it.
	longPollMargin = 10 * time.Second
	// defaultTerminalPaymentWait is the default overall limit of
	// WaitForTerminalPayment: 90 seconds to claim, 300 seconds for the result
	// and a margin.
	defaultTerminalPaymentWait = 400 * time.Second
	// terminalPaymentMinPoll is the pause after a read that came back sooner
	// than this without a final status.
	terminalPaymentMinPoll = time.Second

	maxTerminalTIDRunes       = 50
	maxTerminalReferenceRunes = 64
)

// Terminal payment status values, in the contract's order. Pending: waiting
// for the app on the terminal, at most 90 seconds. Claimed: the customer is
// paying on the terminal. The other five are in TerminalPaymentFinalStatuses.
//
// These are NOT checkout or charge statuses. Do not pass them to IsPaid or
// IsTerminal: use IsTerminalPaymentFinal. "cancelled" is in both vocabularies,
// with another meaning.
const (
	TerminalPaymentStatusPending   = "pending"
	TerminalPaymentStatusClaimed   = "claimed"
	TerminalPaymentStatusApproved  = "approved"
	TerminalPaymentStatusDeclined  = "declined"
	TerminalPaymentStatusUnknown   = "unknown"
	TerminalPaymentStatusCancelled = "cancelled"
	TerminalPaymentStatusExpired   = "expired"
)

// TerminalPaymentStatuses is the terminal payment status vocabulary, in the
// contract's order. Treat a value outside this list as still open.
var TerminalPaymentStatuses = []string{
	TerminalPaymentStatusPending,
	TerminalPaymentStatusClaimed,
	TerminalPaymentStatusApproved,
	TerminalPaymentStatusDeclined,
	TerminalPaymentStatusUnknown,
	TerminalPaymentStatusCancelled,
	TerminalPaymentStatusExpired,
}

// TerminalPaymentFinalStatuses are the statuses that end the wait, in the
// contract's order. approved, declined, cancelled and expired never change.
// unknown ends the wait too, but it can still move to approved or declined
// later: the card may be charged, so do not charge again by any other way, and
// read the payment again later.
var TerminalPaymentFinalStatuses = []string{
	TerminalPaymentStatusApproved,
	TerminalPaymentStatusDeclined,
	TerminalPaymentStatusUnknown,
	TerminalPaymentStatusCancelled,
	TerminalPaymentStatusExpired,
}

// IsTerminalPaymentFinal reports whether a terminal payment status ends the
// wait: one of TerminalPaymentFinalStatuses. pending, claimed and any status
// this SDK does not recognise are still open. Use this, not IsTerminal.
func IsTerminalPaymentFinal(status string) bool {
	return containsCode(TerminalPaymentFinalStatuses, status)
}

var terminalCurrencyPattern = regexp.MustCompile(`^[A-Z]{3}$`)

// CreateTerminalPaymentParams are the parameters for Client.CreateTerminalPayment.
// TID, Amount, Currency and IdempotencyKey are required.
type CreateTerminalPaymentParams struct {
	// TID is the terminal's TID, as you see it on the terminal. At most 50
	// characters.
	TID string `json:"tid"`
	// Amount is in MINOR units of the currency exponent the gateway uses:
	// 10100 is 101.00 EUR, and 1500 is 1,500 HUF (use ToMinorUnits). Above 0.
	Amount int64 `json:"amount"`
	// Currency is the ISO 4217 code in upper case. It must be the currency the
	// terminal takes.
	Currency string `json:"currency"`
	// Reference is your own reference for the sale, at most 64 characters.
	// Echoed on reads and on webhooks. Optional.
	Reference string `json:"reference,omitempty"`

	// IdempotencyKey is required. Derive it from YOUR sale (the receipt or
	// basket id) and its attempt number, never at random per call. A retry of
	// the same attempt (network error, 5xx) sends the same key. A new attempt
	// uses the next number. The exceptions are IDENTITY_UNAVAILABLE (503) and
	// TERMINAL_PAYMENT_DEVICE_OFFLINE: the request was cancelled, so the next
	// call needs a new key, the next attempt number. The same key with the same
	// body answers the same payment and never starts a second one. A new key
	// always starts a new payment. It travels in the header and in the signature, never in
	// the body. 1 to 100 visible ASCII characters.
	IdempotencyKey string `json:"-"`

	// Extra carries any additional field the API accepts that this struct does
	// not model yet. Keys here are merged into the JSON body and replace a
	// modelled field of the same name.
	Extra map[string]any `json:"-"`
}

// MarshalJSON emits the request body: the modelled fields, with Extra merged
// in. IdempotencyKey is excluded; it is a header, not a body field.
func (p CreateTerminalPaymentParams) MarshalJSON() ([]byte, error) {
	// The local type drops this method, so json.Marshal does not recurse.
	type params CreateTerminalPaymentParams

	base, err := marshalNoEscape(params(p))
	if err != nil {
		return nil, err
	}
	return mergeExtra(base, p.Extra)
}

// TerminalPaymentResult is what the terminal reported about the sale. Each
// member is empty when the terminal did not send it.
type TerminalPaymentResult struct {
	ResultCode        string `json:"resultCode,omitempty"`
	AuthorizationCode string `json:"authorizationCode,omitempty"`
	// MaskedPAN is the card number, masked. Never the full number.
	MaskedPAN string `json:"maskedPan,omitempty"`
	// CardScheme is for example VISA or MASTERCARD.
	CardScheme            string `json:"cardScheme,omitempty"`
	TerminalTransactionID string `json:"terminalTransactionId,omitempty"`
	// Message is the terminal's message, for your staff. Do not branch on it.
	Message string `json:"message,omitempty"`
}

// TerminalPaymentTransaction is the payment record linked to a terminal
// payment. Only a read carries it, and only once it is linked.
type TerminalPaymentTransaction struct {
	// ID is the TransactionID of this sale's payment.* webhooks, and the id
	// a terminal key refunds with.
	ID string `json:"id"`
	// Status is the payment record's status now, such as "succeeded" or
	// "failed". It is NOT a TerminalPaymentStatus* value: never compare it to
	// "approved". For money, it wins over TerminalPayment.Status.
	Status string `json:"status"`
	// LinkedAt is the ISO 8601 UTC instant the request was linked to the
	// payment record.
	LinkedAt string `json:"linkedAt"`
}

// TerminalPayment is a register-started card payment on a terminal: what
// CreateTerminalPayment, GetTerminalPayment and WaitForTerminalPayment return.
// The gateway leaves out fields that have no value, so an optional field reads
// as empty or nil here.
type TerminalPayment struct {
	// ID is the id to read the payment with.
	ID string `json:"id"`
	// Status is one of the TerminalPaymentStatus* constants. A value this SDK
	// does not know comes back as sent and counts as not final.
	Status string `json:"status"`
	TID    string `json:"tid"`
	// Amount is in MINOR units, as you sent it.
	Amount   int64  `json:"amount"`
	Currency string `json:"currency"`
	// Reference is the reference you sent. Empty when you sent none.
	Reference string `json:"reference,omitempty"`
	// TerminalReference is TP and 16 characters: the invoice number the
	// terminal uses for the sale.
	TerminalReference string `json:"terminalReference"`
	// CreatedAt is ISO 8601 UTC.
	CreatedAt string `json:"createdAt"`
	// ExpiresAt is ISO 8601 UTC, CreatedAt plus 90 seconds: a request no app
	// has taken by then is expired.
	ExpiresAt string `json:"expiresAt"`
	// ClaimedAt is the ISO 8601 UTC instant the app on the terminal took the
	// request. Empty before that.
	ClaimedAt string `json:"claimedAt,omitempty"`
	// CompletedAt is the ISO 8601 UTC instant the payment reached its current
	// final status. Empty while it is pending or claimed.
	CompletedAt string `json:"completedAt,omitempty"`
	// Result is set on approved, declined and unknown only. It is an empty
	// struct on an unknown the terminal never reported, and nil otherwise.
	Result *TerminalPaymentResult `json:"result,omitempty"`
	// Transaction is set on a read only: the create and its replay leave it
	// out. It stays nil until the payment record is linked.
	Transaction *TerminalPaymentTransaction `json:"transaction,omitempty"`
	// CancelReason is set on a cancelled payment only: the code the create
	// answered (TERMINAL_PAYMENT_NO_DEVICE, TERMINAL_PAYMENT_MULTIPLE_DEVICES,
	// TERMINAL_PAYMENT_DEVICE_OFFLINE or IDENTITY_UNAVAILABLE). Empty
	// otherwise. A value this SDK does not know comes back as sent.
	CancelReason string `json:"cancelReason,omitempty"`

	// RequestID is the API's id of the call that returned this: the
	// Dominaite-Request-Id response header, or metadata.requestId in the body
	// when the header is absent. Quote it to support. Empty when the API sent
	// neither.
	RequestID string `json:"-"`

	// Raw is the unparsed payment object, for fields this struct does not model yet.
	Raw json.RawMessage `json:"-"`
}

// GetTerminalPaymentOption changes one GetTerminalPayment call.
type GetTerminalPaymentOption func(*terminalReadConfig)

type terminalReadConfig struct {
	waitSeconds *int
}

// WithTerminalPaymentWaitSeconds holds the answer of GetTerminalPayment for up to n seconds
// (a whole number, 0 to 25) until the status is final. The answer comes early
// when the status changes. Without it the read answers at once. A call with
// this option is not cut by the client timeout: it waits at least n seconds
// plus 10 seconds, for that call only. A context deadline still ends it.
func WithTerminalPaymentWaitSeconds(n int) GetTerminalPaymentOption {
	return func(c *terminalReadConfig) { c.waitSeconds = &n }
}

// WaitForTerminalPaymentOption changes one WaitForTerminalPayment call.
type WaitForTerminalPaymentOption func(*terminalWaitConfig)

type terminalWaitConfig struct {
	giveUpAfter time.Duration
}

// WithTerminalPaymentGiveUpAfter sets the overall time limit of WaitForTerminalPayment.
// Defaults to 400 seconds: the 90 seconds a terminal app has to take the
// request, plus the 300 seconds it has for the result, plus a margin. 0 reads
// once. A negative value is a *ValidationError.
//
// The limit is checked between reads, so one read can run past it: a long poll
// holds up to 25 seconds, and the client's retries on a network error or a 5xx
// add more. Put a deadline on the context for a hard stop.
func WithTerminalPaymentGiveUpAfter(d time.Duration) WaitForTerminalPaymentOption {
	return func(c *terminalWaitConfig) { c.giveUpAfter = d }
}

// CreateTerminalPayment starts a card payment on one of your terminals from
// your register. It returns the new payment, status pending (HTTP 201), or the
// same payment on a replay (HTTP 200). Nothing is charged yet: the Dominaite
// POS app on the terminal has 90 seconds to take the request, then the
// customer pays on the terminal. Follow it with WaitForTerminalPayment.
//
// It needs a terminal key (scope terminal-payments). params.IdempotencyKey is
// required and signed: derive it from your sale (the receipt or basket id) and
// its attempt number, never at random per call. A retry of the same attempt
// (network error, 5xx) sends the same key. A new attempt uses the next number.
// The same key with the same body answers the same payment
// and never starts a second one, so the client sends this call again after a
// network failure or a 5xx with the same key. The exception is
// IDENTITY_UNAVAILABLE (503): it is the route's own answer, it is never sent
// again, and a new attempt needs a new key. A new key always starts a new
// payment.
//
// Errors it returns:
//   - *ValidationError: bad arguments, including a missing IdempotencyKey;
//     nothing was sent.
//   - *TerminalPaymentError: TERMINAL_BUSY (409, Retryable: retry with the SAME
//     key, or read your own earlier attempt instead), TERMINAL_NOT_FOUND,
//     TERMINAL_NOT_IN_POS_MODE, TERMINAL_PAYMENT_CURRENCY_MISMATCH,
//     IDEMPOTENCY_KEY_REUSED, and TERMINAL_PAYMENT_NO_DEVICE,
//     TERMINAL_PAYMENT_MULTIPLE_DEVICES, TERMINAL_PAYMENT_DEVICE_OFFLINE or
//     IDENTITY_UNAVAILABLE, where the request was cancelled and a retry needs a
//     NEW key. IDENTITY_UNAVAILABLE (503) is not retried by the client.
//   - *AuthError: 403 INSUFFICIENT_SCOPE for a key without the scope, or 403
//     TERMINAL_PAYMENTS_NOT_ENABLED.
//   - *RateLimitError: HTTP 429.
//   - *APIError: a plain 404 while terminal payments are off for the platform,
//     or an unexpected response.
//   - *TransportError: network failure or 5xx, including 503
//     SERVICE_UNAVAILABLE. Retry WITH the same key.
func (c *Client) CreateTerminalPayment(ctx context.Context, params CreateTerminalPaymentParams) (*TerminalPayment, error) {
	idempotencyKey, body, err := prepareTerminalPaymentRequest(params)
	if err != nil {
		return nil, err
	}

	return retry(ctx, c, c.retryPolicy("CreateTerminalPayment"), func() (*TerminalPayment, error) {
		reply, err := c.send(ctx, http.MethodPost, TerminalPaymentsPath, body, idempotencyKey)
		if err != nil {
			return nil, err
		}
		return reply.terminalPayment()
	})
}

// GetTerminalPayment reads one terminal payment. With WithTerminalPaymentWaitSeconds the
// answer is held until the status is final, or until the wait ends with the
// status as it is then. Without it the answer is immediate.
//
// Only a read carries Transaction, the linked payment record, and only once it
// is linked. The status can be any string: an unrecognised one comes back as
// sent. The read signs the path with the id in lowercase, an empty idempotency
// key and an empty body. The query string is not signed.
//
// Errors it returns: *ValidationError for a bad id or wait; *TerminalPaymentError
// with TERMINAL_PAYMENT_NOT_FOUND (404) for an id that is not yours (or at
// another location than your key's); otherwise as CreateTerminalPayment.
func (c *Client) GetTerminalPayment(ctx context.Context, id string, opts ...GetTerminalPaymentOption) (*TerminalPayment, error) {
	normalized, err := normalizeTerminalPaymentID(id)
	if err != nil {
		return nil, err
	}
	var cfg terminalReadConfig
	for _, opt := range opts {
		opt(&cfg)
	}
	query := ""
	httpClient := c.httpClient
	if cfg.waitSeconds != nil {
		seconds := *cfg.waitSeconds
		if seconds < 0 || seconds > maxTerminalPaymentWaitSeconds {
			return nil, newValidationError("waitSeconds must be a whole number from 0 to " + strconv.Itoa(maxTerminalPaymentWaitSeconds))
		}
		query = "waitSeconds=" + strconv.Itoa(seconds)
		httpClient = c.longPollClient(seconds)
	}

	return retry(ctx, c, c.retryPolicy("GetTerminalPayment"), func() (*TerminalPayment, error) {
		// GET signs an EMPTY idempotency key and an EMPTY body, and sends no
		// Idempotency-Key header. The query string is not signed.
		reply, err := c.sendVia(ctx, httpClient, http.MethodGet, TerminalPaymentsPath+"/"+normalized, query, "", "")
		if err != nil {
			return nil, err
		}
		return reply.terminalPayment()
	})
}

// WaitForTerminalPayment reads a terminal payment with the long poll, again
// and again, until its status is one of TerminalPaymentFinalStatuses, and
// returns that payment. By default it gives up 400 seconds after the call
// (WithTerminalPaymentGiveUpAfter).
//
// A final status is a result, never an error: approved, declined, cancelled,
// expired and unknown all return. unknown means the terminal may have charged
// the card and we do not know yet. Do not charge the customer again by any
// other way (another request, another terminal, cash) until you know. It can
// still move to approved or declined: read it again later with
// GetTerminalPayment. declined, expired and cancelled say what the terminal
// reported. They do not prove the card was not charged: read Transaction too.
//
// The limit is checked between reads, so one read can run past it: a long poll
// holds up to 25 seconds, and the client's retries on a network error or a 5xx
// add more. If the limit passes first, the last payment read is returned with
// a status that is not final: check it before you act on it. A status this SDK
// does not know counts as not final. A cancelled or expired ctx also ends the
// wait, with a *TransportError that wraps the context error.
//
// An error returned here does not mean the payment failed: it may still be
// live on the terminal. Read it again, and never start a second one for the
// sale.
func (c *Client) WaitForTerminalPayment(ctx context.Context, id string, opts ...WaitForTerminalPaymentOption) (*TerminalPayment, error) {
	normalized, err := normalizeTerminalPaymentID(id)
	if err != nil {
		return nil, err
	}
	cfg := terminalWaitConfig{giveUpAfter: defaultTerminalPaymentWait}
	for _, opt := range opts {
		opt(&cfg)
	}
	if cfg.giveUpAfter < 0 {
		return nil, newValidationError("giveUpAfter must be 0 or more")
	}

	deadline := c.now().Add(cfg.giveUpAfter)
	for {
		if err := ctx.Err(); err != nil {
			return nil, newTransportError("Waiting was cancelled: "+err.Error(), err)
		}
		started := c.now()
		remaining := deadline.Sub(started)
		if remaining < 0 {
			remaining = 0
		}
		// A poll never holds longer than the time that is left, rounded up.
		waitSeconds := min(maxTerminalPaymentWaitSeconds, int((remaining+time.Second-1)/time.Second))

		payment, err := c.GetTerminalPayment(ctx, normalized, WithTerminalPaymentWaitSeconds(waitSeconds))
		if err != nil {
			return nil, err
		}
		now := c.now()
		if IsTerminalPaymentFinal(payment.Status) || !now.Before(deadline) {
			return payment, nil
		}
		// A read that came back at once without a final status must not turn
		// into a tight loop.
		if now.Sub(started) < terminalPaymentMinPoll {
			pause := min(terminalPaymentMinPoll, deadline.Sub(now))
			if sleepErr := c.sleep(ctx, pause); sleepErr != nil {
				return nil, newTransportError("Waiting was cancelled: "+sleepErr.Error(), sleepErr)
			}
		}
	}
}

// longPollClient is the HTTP client for a read that holds for waitSeconds: the
// client's own when its timeout leaves room, otherwise a copy whose timeout is
// waitSeconds plus a margin. The change lasts for that one call. A client with
// no timeout stays without one.
func (c *Client) longPollClient(waitSeconds int) *http.Client {
	need := time.Duration(waitSeconds)*time.Second + longPollMargin
	if c.httpClient.Timeout == 0 || c.httpClient.Timeout >= need {
		return c.httpClient
	}
	longer := *c.httpClient
	longer.Timeout = need
	return &longer
}

// prepareTerminalPaymentRequest validates the params and returns the
// idempotency key and the exact body bytes that will be both signed and sent.
func prepareTerminalPaymentRequest(params CreateTerminalPaymentParams) (string, string, error) {
	if strings.TrimSpace(params.TID) == "" {
		return "", "", newValidationError("tid must be the terminal's TID, a non-empty string")
	}
	if utf8.RuneCountInString(params.TID) > maxTerminalTIDRunes {
		return "", "", newValidationError("tid must be at most 50 characters")
	}
	if params.Amount <= 0 {
		return "", "", newValidationError("amount must be a positive integer in MINOR units (e.g. 2500 for 25.00 EUR)")
	}
	if !terminalCurrencyPattern.MatchString(params.Currency) {
		return "", "", newValidationError("currency must be a three-letter uppercase ISO 4217 code, e.g. EUR")
	}
	if utf8.RuneCountInString(params.Reference) > maxTerminalReferenceRunes {
		return "", "", newValidationError("reference must be at most 64 characters")
	}

	idempotencyKey, err := normalizeIdempotencyKey(params.IdempotencyKey)
	if err != nil {
		return "", "", err
	}
	body, err := marshalNoEscape(params)
	if err != nil {
		return "", "", newValidationError("Request parameters are not JSON-encodable: " + err.Error())
	}
	return idempotencyKey, string(body), nil
}

// normalizeTerminalPaymentID lowercases a terminal payment id and refuses
// anything that is not a UUID. The gateway signs the lowercase hyphenated form.
func normalizeTerminalPaymentID(id string) (string, error) {
	normalized := strings.ToLower(strings.TrimSpace(id))
	if !uuidPattern.MatchString(normalized) {
		return "", newValidationError("id must be the terminal payment ID returned by CreateTerminalPayment")
	}
	return normalized, nil
}

// terminalPayment reads a terminal payment route's reply: the payment on a
// 2xx, a *TerminalPaymentError for the route's codes (a 4xx, and
// IDENTITY_UNAVAILABLE on its 503), and the generic errors for the rest (5xx is
// a *TransportError).
func (r *response) terminalPayment() (*TerminalPayment, error) {
	if r.status >= 400 {
		code := r.err.code()
		if code != "" && containsCode(TerminalPaymentErrorCodes, code) &&
			(r.status < 500 || code == TerminalPaymentErrorIdentityUnavailable) {
			paymentErr := newTerminalPaymentError(r.status, code,
				firstNonEmpty(r.err.message(), "The terminal payment request was refused."), r.envelope)
			paymentErr.RequestID = r.requestID
			return nil, paymentErr
		}
		return nil, r.rejection()
	}
	if !r.parsed || !isJSONObject(r.data) {
		return nil, r.apiError("The API answered the terminal payment without a payment body")
	}
	// A body with no string id or no string status is malformed, the way a
	// refund body without its id is.
	var probe struct {
		ID     *string `json:"id"`
		Status *string `json:"status"`
	}
	payment := &TerminalPayment{Raw: r.data}
	if json.Unmarshal(r.data, &probe) != nil || probe.ID == nil || probe.Status == nil || *probe.ID == "" ||
		json.Unmarshal(r.data, payment) != nil {
		return nil, r.apiError("The API returned an unexpected terminal payment object")
	}
	payment.RequestID = r.requestID
	return payment, nil
}
