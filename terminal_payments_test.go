package dominaite

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Register payments: POST and GET under /merchant-api/terminal-payments.
// testdata/terminal-payments-contract.json is the terminalPayments block of the
// live contract (jq -S '.data.terminalPayments'). The constants are pinned to it.

const (
	testTerminalPaymentID = "3f2b8c1e-9a4d-4e6f-8b7a-1c2d3e4f5a6b"
	testTerminalSaleKey   = "terminal-receipt-1042-10100-EUR"
)

type terminalContract struct {
	CreatePath         string `json:"createPath"`
	StatusPathTemplate string `json:"statusPathTemplate"`
	MaxWaitSeconds     int    `json:"maxWaitSeconds"`
	ClaimWindowSeconds int    `json:"claimWindowSeconds"`
	ResultWindowSecs   int    `json:"resultWindowSeconds"`
	Statuses           []struct {
		Value string `json:"value"`
	} `json:"statuses"`
	FinalStatuses []string `json:"finalStatuses"`
	Outcomes      []struct {
		Code       string `json:"code"`
		HTTPStatus int    `json:"httpStatus"`
		Retry      bool   `json:"retry"`
		NewKey     bool   `json:"retryWithNewKey"`
	} `json:"outcomes"`
}

func loadTerminalContract(t *testing.T) terminalContract {
	t.Helper()
	raw, err := os.ReadFile("testdata/terminal-payments-contract.json")
	if err != nil {
		t.Fatal(err)
	}
	var contract terminalContract
	if err := json.Unmarshal(raw, &contract); err != nil {
		t.Fatal(err)
	}
	return contract
}

func pendingTerminalPayment() map[string]any {
	return map[string]any{
		"id":                testTerminalPaymentID,
		"status":            "pending",
		"tid":               "T0001234",
		"amount":            10100,
		"currency":          "EUR",
		"reference":         "receipt-1042",
		"terminalReference": "TP0123456789ABCDEF",
		"createdAt":         "2026-12-01T10:00:00Z",
		"expiresAt":         "2026-12-01T10:01:30Z",
	}
}

func terminalPaymentWith(status string, extra map[string]any) map[string]any {
	data := pendingTerminalPayment()
	data["status"] = status
	for key, value := range extra {
		data[key] = value
	}
	return data
}

func terminalReply(status int, data map[string]any) reply {
	return reply{Status: status, Body: map[string]any{
		"success":  true,
		"data":     data,
		"metadata": map[string]any{"requestId": "r", "timestamp": "t", "apiVersion": "1.0", "processingTimeMs": 1},
	}}
}

func terminalRefusal(status int, code string) reply {
	return reply{Status: status, Body: map[string]any{
		"success": false,
		"error":   map[string]any{"code": code, "message": "refused: " + code},
	}}
}

func terminalParams() CreateTerminalPaymentParams {
	return CreateTerminalPaymentParams{
		TID:            "T0001234",
		Amount:         10100,
		Currency:       "EUR",
		Reference:      "receipt-1042",
		IdempotencyKey: testTerminalSaleKey,
	}
}

// fakeClock is a clock the tests move by hand.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock { return &fakeClock{now: time.Unix(1_800_000_000, 0)} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func TestCreateTerminalPaymentPostsTheSaleSignedWithItsKey(t *testing.T) {
	contract := loadTerminalContract(t)
	server, calls := newTestServer(t, terminalReply(http.StatusCreated, pendingTerminalPayment()))
	client := newTestClient(t, server.URL)

	payment, err := client.CreateTerminalPayment(context.Background(), terminalParams())
	if err != nil {
		t.Fatalf("CreateTerminalPayment: %v", err)
	}
	if payment.ID != testTerminalPaymentID || payment.Status != TerminalPaymentStatusPending ||
		payment.Amount != 10100 || payment.Reference != "receipt-1042" || payment.RequestID != "r" {
		t.Fatalf("unexpected payment: %+v", payment)
	}

	recorded := calls()
	if len(recorded) != 1 {
		t.Fatalf("got %d calls, want 1", len(recorded))
	}
	call := recorded[0]
	if call.Method != http.MethodPost || call.Path != TerminalPaymentsPath || call.Path != contract.CreatePath {
		t.Fatalf("got %s %s, want POST %s", call.Method, call.Path, contract.CreatePath)
	}
	if want := `{"tid":"T0001234","amount":10100,"currency":"EUR","reference":"receipt-1042"}`; call.Body != want {
		t.Fatalf("body = %s, want %s", call.Body, want)
	}
	if got := call.Header.Get("Idempotency-Key"); got != testTerminalSaleKey {
		t.Fatalf("Idempotency-Key = %q", got)
	}
	assertSignedWith(t, call, http.MethodPost, contract.CreatePath, testTerminalSaleKey)
}

func TestCreateTerminalPaymentLeavesOutAnEmptyReferenceAndMergesExtra(t *testing.T) {
	server, calls := newTestServer(t, terminalReply(http.StatusCreated, pendingTerminalPayment()))
	client := newTestClient(t, server.URL)

	params := terminalParams()
	params.Reference = ""
	if _, err := client.CreateTerminalPayment(context.Background(), params); err != nil {
		t.Fatal(err)
	}
	params.Extra = map[string]any{"someNewField": "a&b"}
	if _, err := client.CreateTerminalPayment(context.Background(), params); err != nil {
		t.Fatal(err)
	}

	recorded := calls()
	if want := `{"tid":"T0001234","amount":10100,"currency":"EUR"}`; recorded[0].Body != want {
		t.Errorf("body = %s, want %s", recorded[0].Body, want)
	}
	if body := sentBody(t, recorded[1]); body["someNewField"] != "a&b" || body["tid"] != "T0001234" {
		t.Errorf("body = %s", recorded[1].Body)
	}
	if strings.Contains(recorded[1].Body, `\u0026`) {
		t.Errorf("an ampersand was escaped: %s", recorded[1].Body)
	}
}

func TestCreateTerminalPaymentReplayAnswersTheSamePaymentWithTheSameBytes(t *testing.T) {
	server, calls := newTestServer(t,
		terminalReply(http.StatusCreated, pendingTerminalPayment()),
		terminalReply(http.StatusOK, pendingTerminalPayment()))
	client := newTestClient(t, server.URL)

	first, err := client.CreateTerminalPayment(context.Background(), terminalParams())
	if err != nil {
		t.Fatal(err)
	}
	replay, err := client.CreateTerminalPayment(context.Background(), terminalParams())
	if err != nil {
		t.Fatal(err)
	}
	if replay.ID != first.ID {
		t.Fatalf("replay id %s, first %s", replay.ID, first.ID)
	}
	recorded := calls()
	if recorded[0].Body != recorded[1].Body ||
		recorded[0].Header.Get("Idempotency-Key") != recorded[1].Header.Get("Idempotency-Key") {
		t.Fatal("the replay did not send the same key and body")
	}
}

func TestCreateTerminalPaymentRejectsBadArgumentsBeforeSending(t *testing.T) {
	server, calls := newTestServer(t, terminalReply(http.StatusCreated, pendingTerminalPayment()))
	client := newTestClient(t, server.URL)

	mutations := map[string]func(*CreateTerminalPaymentParams){
		"no key":             func(p *CreateTerminalPaymentParams) { p.IdempotencyKey = "" },
		"blank tid":          func(p *CreateTerminalPaymentParams) { p.TID = "  " },
		"long tid":           func(p *CreateTerminalPaymentParams) { p.TID = strings.Repeat("T", 51) },
		"zero amount":        func(p *CreateTerminalPaymentParams) { p.Amount = 0 },
		"negative amount":    func(p *CreateTerminalPaymentParams) { p.Amount = -5 },
		"lower case ccy":     func(p *CreateTerminalPaymentParams) { p.Currency = "eur" },
		"short currency":     func(p *CreateTerminalPaymentParams) { p.Currency = "EU" },
		"long reference":     func(p *CreateTerminalPaymentParams) { p.Reference = strings.Repeat("r", 65) },
		"non-ascii key":      func(p *CreateTerminalPaymentParams) { p.IdempotencyKey = "kassa-ж" },
		"key with a space":   func(p *CreateTerminalPaymentParams) { p.IdempotencyKey = "a b" },
		"key over 100 chars": func(p *CreateTerminalPaymentParams) { p.IdempotencyKey = strings.Repeat("k", 101) },
	}
	for name, mutate := range mutations {
		params := terminalParams()
		mutate(&params)
		_, err := client.CreateTerminalPayment(context.Background(), params)
		var validation *ValidationError
		if !errors.As(err, &validation) {
			t.Errorf("%s: got %T %v, want *ValidationError", name, err, err)
		}
	}
	// A reference of exactly 64 characters, counted as characters, is fine.
	params := terminalParams()
	params.Reference = strings.Repeat("ж", 64)
	if _, err := client.CreateTerminalPayment(context.Background(), params); err != nil {
		t.Errorf("64 Cyrillic characters: %v", err)
	}
	if got := len(calls()); got != 1 {
		t.Fatalf("%d calls, want only the valid one", got)
	}
}

func TestCreateTerminalPaymentRetriesServiceUnavailableWithTheSameKeyAndBody(t *testing.T) {
	server, calls := newTestServer(t,
		terminalRefusal(http.StatusServiceUnavailable, TerminalPaymentErrorServiceUnavailable),
		terminalRefusal(http.StatusServiceUnavailable, TerminalPaymentErrorServiceUnavailable),
		terminalReply(http.StatusCreated, pendingTerminalPayment()))
	client := newTestClient(t, server.URL)

	payment, err := client.CreateTerminalPayment(context.Background(), terminalParams())
	if err != nil {
		t.Fatalf("CreateTerminalPayment: %v", err)
	}
	if payment.ID != testTerminalPaymentID {
		t.Fatalf("payment = %+v", payment)
	}
	recorded := calls()
	if len(recorded) != 3 {
		t.Fatalf("%d calls, want 3", len(recorded))
	}
	for i, call := range recorded {
		if call.Body != recorded[0].Body || call.Header.Get("Idempotency-Key") != testTerminalSaleKey {
			t.Errorf("attempt %d changed the key or the body", i+1)
		}
	}
}

func TestCreateTerminalPaymentDoesNotRetryIdentityUnavailable(t *testing.T) {
	server, calls := newTestServer(t, terminalRefusal(http.StatusServiceUnavailable, TerminalPaymentErrorIdentityUnavailable))
	client := newTestClient(t, server.URL)

	_, err := client.CreateTerminalPayment(context.Background(), terminalParams())

	var paymentErr *TerminalPaymentError
	if !errors.As(err, &paymentErr) {
		t.Fatalf("got %T %v, want *TerminalPaymentError", err, err)
	}
	if paymentErr.ErrorCode != TerminalPaymentErrorIdentityUnavailable || paymentErr.HTTPStatus != 503 || paymentErr.Retryable {
		t.Fatalf("error = %+v", paymentErr)
	}
	if got := len(calls()); got != 1 {
		t.Fatalf("%d calls, want 1: IDENTITY_UNAVAILABLE needs a new key, not a retry", got)
	}
}

func TestTerminalBusySurfacesWithItsCodeAndIsSentOnce(t *testing.T) {
	server, calls := newTestServer(t, terminalRefusal(http.StatusConflict, TerminalPaymentErrorBusy))
	client := newTestClient(t, server.URL)

	_, err := client.CreateTerminalPayment(context.Background(), terminalParams())

	var paymentErr *TerminalPaymentError
	if !errors.As(err, &paymentErr) {
		t.Fatalf("got %T %v, want *TerminalPaymentError", err, err)
	}
	if paymentErr.ErrorCode != "TERMINAL_BUSY" || paymentErr.HTTPStatus != 409 || !paymentErr.Retryable ||
		paymentErr.Message != "refused: TERMINAL_BUSY" {
		t.Fatalf("error = %+v", paymentErr)
	}
	if !errors.Is(err, ErrDominaite) {
		t.Error("the error does not match ErrDominaite")
	}
	if got := len(calls()); got != 1 {
		t.Fatalf("%d calls, want 1: a 409 is never retried automatically", got)
	}
}

// Every outcome of the contract arrives as the type the README promises.
func TestEveryContractOutcomeArrivesAsTheDocumentedError(t *testing.T) {
	contract := loadTerminalContract(t)
	for _, outcome := range contract.Outcomes {
		server, calls := newTestServer(t, terminalRefusal(outcome.HTTPStatus, outcome.Code))
		client := newTestClient(t, server.URL)
		_, err := client.CreateTerminalPayment(context.Background(), terminalParams())
		label := outcome.Code + " (" + strconv.Itoa(outcome.HTTPStatus) + ")"

		switch {
		case outcome.HTTPStatus == http.StatusForbidden:
			var authErr *AuthError
			if !errors.As(err, &authErr) || authErr.ErrorCode != outcome.Code || authErr.HTTPStatus != 403 {
				t.Errorf("%s: got %T %v, want *AuthError with the code", label, err, err)
			}
		case outcome.Code == TerminalPaymentErrorServiceUnavailable:
			var transportErr *TransportError
			if !errors.As(err, &transportErr) || transportErr.ErrorCode != outcome.Code {
				t.Errorf("%s: got %T %v, want *TransportError with the code", label, err, err)
			}
			if got := len(calls()); got != 3 {
				t.Errorf("%s: %d calls, want 3 (retried with the same key)", label, got)
			}
		default:
			var paymentErr *TerminalPaymentError
			if !errors.As(err, &paymentErr) {
				t.Errorf("%s: got %T %v, want *TerminalPaymentError", label, err, err)
				continue
			}
			if paymentErr.ErrorCode != outcome.Code || paymentErr.HTTPStatus != outcome.HTTPStatus || paymentErr.Retryable != outcome.Retry ||
				paymentErr.RetryWithNewKey != outcome.NewKey {
				t.Errorf("%s: error = %+v", label, paymentErr)
			}
			if got := len(calls()); got != 1 {
				t.Errorf("%s: %d calls, want 1", label, got)
			}
		}
	}
}

func TestTerminalPaymentsNotEnabledSaysWhereToSwitchItOn(t *testing.T) {
	server, _ := newTestServer(t, terminalRefusal(http.StatusForbidden, TerminalPaymentErrorPaymentsNotEnabled))
	client := newTestClient(t, server.URL)

	_, err := client.CreateTerminalPayment(context.Background(), terminalParams())

	var authErr *AuthError
	if !errors.As(err, &authErr) || authErr.HTTPStatus != 403 {
		t.Fatalf("got %T %v, want a 403 *AuthError", err, err)
	}
	if !strings.Contains(authErr.Message, "Owner or Admin") || !strings.Contains(authErr.Message, "location") {
		t.Errorf("message = %q", authErr.Message)
	}
}

func TestAPlain404OnCreateStaysTheGenericError(t *testing.T) {
	server, _ := newTestServer(t, reply{Status: http.StatusNotFound, Body: map[string]any{"success": false}})
	client := newTestClient(t, server.URL)

	_, err := client.CreateTerminalPayment(context.Background(), terminalParams())

	var apiErr *APIError
	var paymentErr *TerminalPaymentError
	if !errors.As(err, &apiErr) || apiErr.HTTPStatus != 404 || errors.As(err, &paymentErr) {
		t.Fatalf("got %T %v, want a plain 404 *APIError", err, err)
	}
}

func TestAReadOfAnUnknownPaymentIsATerminalPaymentError(t *testing.T) {
	server, _ := newTestServer(t, terminalRefusal(http.StatusNotFound, TerminalPaymentErrorPaymentNotFound))
	client := newTestClient(t, server.URL)

	_, err := client.GetTerminalPayment(context.Background(), testTerminalPaymentID)

	var paymentErr *TerminalPaymentError
	if !errors.As(err, &paymentErr) || paymentErr.ErrorCode != "TERMINAL_PAYMENT_NOT_FOUND" || paymentErr.Retryable {
		t.Fatalf("got %T %v", err, err)
	}
}

func TestGetTerminalPaymentBuildsTheWaitQueryAndSignsNoQuery(t *testing.T) {
	contract := loadTerminalContract(t)
	server, calls := newTestServer(t, terminalReply(http.StatusOK, terminalPaymentWith("claimed", nil)))
	client := newTestClient(t, server.URL)

	payment, err := client.GetTerminalPayment(context.Background(), strings.ToUpper(testTerminalPaymentID), WithTerminalPaymentWaitSeconds(25))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.GetTerminalPayment(context.Background(), testTerminalPaymentID, WithTerminalPaymentWaitSeconds(0)); err != nil {
		t.Fatal(err)
	}
	if _, err := client.GetTerminalPayment(context.Background(), testTerminalPaymentID); err != nil {
		t.Fatal(err)
	}
	if payment.Status != TerminalPaymentStatusClaimed {
		t.Fatalf("status = %q", payment.Status)
	}

	path := strings.Replace(contract.StatusPathTemplate, "{id}", testTerminalPaymentID, 1)
	recorded := calls()
	if len(recorded) != 3 {
		t.Fatalf("%d calls", len(recorded))
	}
	for i, want := range []string{"waitSeconds=25", "waitSeconds=0", ""} {
		call := recorded[i]
		if call.Method != http.MethodGet || call.Path != path || call.Query != want {
			t.Errorf("call %d: %s %s?%s, want GET %s?%s", i, call.Method, call.Path, call.Query, path, want)
		}
		if got := call.Header.Get("Idempotency-Key"); got != "" {
			t.Errorf("call %d sent Idempotency-Key %q", i, got)
		}
		// The signature covers the path with the id in lowercase, an empty key, an empty
		// body and no query.
		assertSignedWith(t, call, http.MethodGet, path, "")
	}
}

func TestGetTerminalPaymentChecksTheIDAndTheWaitBeforeSending(t *testing.T) {
	contract := loadTerminalContract(t)
	server, calls := newTestServer(t, terminalReply(http.StatusOK, pendingTerminalPayment()))
	client := newTestClient(t, server.URL)
	ctx := context.Background()

	if _, err := client.GetTerminalPayment(ctx, testTerminalPaymentID, WithTerminalPaymentWaitSeconds(contract.MaxWaitSeconds)); err != nil {
		t.Fatal(err)
	}
	for _, seconds := range []int{contract.MaxWaitSeconds + 1, -1} {
		var validation *ValidationError
		if _, err := client.GetTerminalPayment(ctx, testTerminalPaymentID, WithTerminalPaymentWaitSeconds(seconds)); !errors.As(err, &validation) {
			t.Errorf("waitSeconds %d: got %T %v, want *ValidationError", seconds, err, err)
		}
	}
	for _, id := range []string{"", "not-a-uuid", testTerminalPaymentID + "/refunds"} {
		var validation *ValidationError
		if _, err := client.GetTerminalPayment(ctx, id); !errors.As(err, &validation) {
			t.Errorf("id %q: got %T %v, want *ValidationError", id, err, err)
		}
		if _, err := client.WaitForTerminalPayment(ctx, id); !errors.As(err, &validation) {
			t.Errorf("wait id %q: got %T %v, want *ValidationError", id, err, err)
		}
	}
	if got := len(calls()); got != 1 {
		t.Fatalf("%d calls, want 1", got)
	}
}

// slowServer answers every request with the payment after delay.
func slowServer(t *testing.T, delay time.Duration, data map[string]any) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(delay)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": data})
	}))
	t.Cleanup(server.Close)
	return server
}

func TestALongPollIsNotCutByASmallClientTimeout(t *testing.T) {
	// The answer takes 300 ms and the client timeout is 100 ms. Only a call that asked
	// to wait may outlast it, and only that call.
	server := slowServer(t, 300*time.Millisecond, terminalPaymentWith("claimed", nil))
	client, err := New(testKeyID, vector.Secret, WithBaseURL(server.URL), WithTimeout(100*time.Millisecond), WithMaxRetries(0))
	if err != nil {
		t.Fatal(err)
	}

	payment, err := client.GetTerminalPayment(context.Background(), testTerminalPaymentID, WithTerminalPaymentWaitSeconds(1))
	if err != nil {
		t.Fatalf("the long poll was cut: %v", err)
	}
	if payment.ID != testTerminalPaymentID {
		t.Fatalf("payment = %+v", payment)
	}

	_, err = client.GetTerminalPayment(context.Background(), testTerminalPaymentID)
	var transportErr *TransportError
	if !errors.As(err, &transportErr) {
		t.Fatalf("a read with no wait: got %T %v, want the client timeout as *TransportError", err, err)
	}
	if client.httpClient.Timeout != 100*time.Millisecond {
		t.Fatalf("the client timeout changed to %s", client.httpClient.Timeout)
	}
}

func TestALongPollStillEndsWithTheContext(t *testing.T) {
	server := slowServer(t, 2*time.Second, terminalPaymentWith("claimed", nil))
	client, err := New(testKeyID, vector.Secret, WithBaseURL(server.URL), WithTimeout(100*time.Millisecond), WithMaxRetries(0))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()

	started := time.Now()
	_, err = client.GetTerminalPayment(ctx, testTerminalPaymentID, WithTerminalPaymentWaitSeconds(25))

	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v, want the context deadline", err)
	}
	if time.Since(started) > time.Second {
		t.Fatal("the deadline did not end the long poll")
	}
}

// waitTestClient is a client on a fake clock whose pauses are recorded and move
// the clock, like a real sleep would.
func waitTestClient(t *testing.T, baseURL string) (*Client, *fakeClock, *[]time.Duration) {
	t.Helper()
	client := newTestClient(t, baseURL)
	clock := newFakeClock()
	var pauses []time.Duration
	client.now = clock.Now
	client.sleep = func(ctx context.Context, d time.Duration) error {
		pauses = append(pauses, d)
		clock.Advance(d)
		return ctx.Err()
	}
	return client, clock, &pauses
}

func TestWaitForTerminalPaymentLoopsTheLongPollUntilTheStatusIsFinal(t *testing.T) {
	approved := terminalPaymentWith("approved", map[string]any{
		"transaction": map[string]any{"id": "txn-1", "status": "approved", "linkedAt": "2026-12-01T10:00:09Z"},
	})
	server, calls := newTestServer(t,
		terminalReply(http.StatusOK, pendingTerminalPayment()),
		terminalReply(http.StatusOK, terminalPaymentWith("claimed", nil)),
		terminalReply(http.StatusOK, terminalPaymentWith("claimed", nil)),
		terminalReply(http.StatusOK, approved))
	client, _, _ := waitTestClient(t, server.URL)

	payment, err := client.WaitForTerminalPayment(context.Background(), testTerminalPaymentID)
	if err != nil {
		t.Fatalf("WaitForTerminalPayment: %v", err)
	}

	if payment.Status != TerminalPaymentStatusApproved || payment.Transaction == nil || payment.Transaction.ID != "txn-1" ||
		payment.Transaction.Status != "approved" || payment.Transaction.LinkedAt != "2026-12-01T10:00:09Z" {
		t.Fatalf("payment = %+v", payment)
	}
	recorded := calls()
	if len(recorded) != 4 {
		t.Fatalf("%d reads, want 4", len(recorded))
	}
	for _, call := range recorded {
		if call.Query != "waitSeconds=25" {
			t.Errorf("query = %q, want the full 25 second long poll", call.Query)
		}
	}
}

func TestWaitForTerminalPaymentReturnsOnEveryFinalStatusAndNeverFailsForOne(t *testing.T) {
	contract := loadTerminalContract(t)
	for _, status := range contract.FinalStatuses {
		server, calls := newTestServer(t,
			terminalReply(http.StatusOK, terminalPaymentWith("claimed", nil)),
			terminalReply(http.StatusOK, terminalPaymentWith(status, map[string]any{"result": map[string]any{}})))
		client, _, _ := waitTestClient(t, server.URL)

		payment, err := client.WaitForTerminalPayment(context.Background(), testTerminalPaymentID)
		if err != nil {
			t.Errorf("%s: %v", status, err)
			continue
		}
		if payment.Status != status || len(calls()) != 2 {
			t.Errorf("%s: status %q after %d reads", status, payment.Status, len(calls()))
		}
		if payment.Result == nil {
			t.Errorf("%s: an empty result object read as nil", status)
		}
	}
}

func TestWaitForTerminalPaymentStopsAtItsLimitAndReturnsTheLastPayment(t *testing.T) {
	clock := newFakeClock()
	var mu sync.Mutex
	var queries []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		queries = append(queries, r.URL.RawQuery)
		mu.Unlock()
		clock.Advance(30 * time.Second) // each read holds 30 seconds on the fake clock
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": terminalPaymentWith("claimed", nil)})
	}))
	t.Cleanup(server.Close)
	client := newTestClient(t, server.URL)
	client.now = clock.Now

	payment, err := client.WaitForTerminalPayment(context.Background(), testTerminalPaymentID, WithTerminalPaymentGiveUpAfter(100*time.Second))
	if err != nil {
		t.Fatalf("WaitForTerminalPayment: %v", err)
	}

	if payment.Status != TerminalPaymentStatusClaimed || IsTerminalPaymentFinal(payment.Status) {
		t.Fatalf("payment = %+v, want the last read with a status that is not final", payment)
	}
	// 100 s left, then 70, 40, and 10: a poll never holds longer than the time that is left.
	want := []string{"waitSeconds=25", "waitSeconds=25", "waitSeconds=25", "waitSeconds=10"}
	if !reflect.DeepEqual(queries, want) {
		t.Fatalf("queries = %v, want %v", queries, want)
	}
}

func TestAWaitLimitOfZeroReadsOnce(t *testing.T) {
	server, calls := newTestServer(t, terminalReply(http.StatusOK, terminalPaymentWith("claimed", nil)))
	client, _, pauses := waitTestClient(t, server.URL)

	payment, err := client.WaitForTerminalPayment(context.Background(), testTerminalPaymentID, WithTerminalPaymentGiveUpAfter(0))
	if err != nil {
		t.Fatal(err)
	}
	recorded := calls()
	if payment.Status != "claimed" || len(recorded) != 1 || recorded[0].Query != "waitSeconds=0" || len(*pauses) != 0 {
		t.Fatalf("status %q, %d reads, query %q, pauses %v", payment.Status, len(recorded), recorded[0].Query, *pauses)
	}

	var validation *ValidationError
	if _, err := client.WaitForTerminalPayment(context.Background(), testTerminalPaymentID, WithTerminalPaymentGiveUpAfter(-time.Second)); !errors.As(err, &validation) {
		t.Fatalf("a negative limit: got %T %v, want *ValidationError", err, err)
	}
}

func TestAReadThatReturnsAtOnceIsFollowedByAPause(t *testing.T) {
	server, calls := newTestServer(t,
		terminalReply(http.StatusOK, pendingTerminalPayment()),
		terminalReply(http.StatusOK, terminalPaymentWith("claimed", nil)),
		terminalReply(http.StatusOK, terminalPaymentWith("approved", nil)))
	client, _, pauses := waitTestClient(t, server.URL)

	if _, err := client.WaitForTerminalPayment(context.Background(), testTerminalPaymentID); err != nil {
		t.Fatal(err)
	}
	if got := len(calls()); got != 3 {
		t.Fatalf("%d reads, want 3", got)
	}
	if want := []time.Duration{time.Second, time.Second}; !reflect.DeepEqual(*pauses, want) {
		t.Fatalf("pauses = %v, want %v: no tight loop on instant reads", *pauses, want)
	}
}

func TestThePauseNeverRunsPastTheLimit(t *testing.T) {
	server, calls := newTestServer(t, terminalReply(http.StatusOK, terminalPaymentWith("claimed", nil)))
	client, _, pauses := waitTestClient(t, server.URL)

	payment, err := client.WaitForTerminalPayment(context.Background(), testTerminalPaymentID, WithTerminalPaymentGiveUpAfter(500*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	if payment.Status != "claimed" || len(calls()) != 2 {
		t.Fatalf("status %q after %d reads", payment.Status, len(calls()))
	}
	if want := []time.Duration{500 * time.Millisecond}; !reflect.DeepEqual(*pauses, want) {
		t.Fatalf("pauses = %v, want %v", *pauses, want)
	}
}

func TestACancelledContextEndsTheWait(t *testing.T) {
	server, calls := newTestServer(t, terminalReply(http.StatusOK, terminalPaymentWith("claimed", nil)))
	client := newTestClient(t, server.URL)

	// Cancelled while the wait pauses between reads.
	ctx, cancel := context.WithCancel(context.Background())
	client.sleep = func(ctx context.Context, _ time.Duration) error {
		cancel()
		return ctx.Err()
	}
	_, err := client.WaitForTerminalPayment(ctx, testTerminalPaymentID)
	var transportErr *TransportError
	if !errors.As(err, &transportErr) || !errors.Is(err, context.Canceled) {
		t.Fatalf("got %T %v, want a *TransportError that wraps context.Canceled", err, err)
	}
	if got := len(calls()); got != 1 {
		t.Fatalf("%d reads, want 1", got)
	}

	// Cancelled before it starts: nothing is sent.
	if _, err := client.WaitForTerminalPayment(ctx, testTerminalPaymentID); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
	if got := len(calls()); got != 1 {
		t.Fatalf("%d reads, want still 1", got)
	}
}

func TestAReadThatFailsInTheMiddleOfTheWaitPropagates(t *testing.T) {
	server, calls := newTestServer(t,
		terminalReply(http.StatusOK, terminalPaymentWith("claimed", nil)),
		terminalRefusal(http.StatusNotFound, TerminalPaymentErrorPaymentNotFound))
	client, _, _ := waitTestClient(t, server.URL)

	_, err := client.WaitForTerminalPayment(context.Background(), testTerminalPaymentID)

	var paymentErr *TerminalPaymentError
	if !errors.As(err, &paymentErr) || paymentErr.ErrorCode != "TERMINAL_PAYMENT_NOT_FOUND" {
		t.Fatalf("got %T %v, want the read's own error", err, err)
	}
	if got := len(calls()); got != 2 {
		t.Fatalf("%d reads, want 2", got)
	}
}

func TestAStatusThisSDKDoesNotKnowPassesThroughAndKeepsTheWaitGoing(t *testing.T) {
	future := terminalPaymentWith("on_hold", map[string]any{
		"futureField": map[string]any{"nested": true},
		"result":      map[string]any{"resultCode": "00", "futureMember": 1},
	})
	server, calls := newTestServer(t,
		terminalReply(http.StatusCreated, future),
		terminalReply(http.StatusOK, future),
		terminalReply(http.StatusOK, future),
		terminalReply(http.StatusOK, terminalPaymentWith("approved", nil)))
	client, _, _ := waitTestClient(t, server.URL)
	ctx := context.Background()

	created, err := client.CreateTerminalPayment(ctx, terminalParams())
	if err != nil {
		t.Fatal(err)
	}
	if created.Status != "on_hold" || IsTerminalPaymentFinal(created.Status) {
		t.Fatalf("status = %q", created.Status)
	}
	if !strings.Contains(string(created.Raw), `"futureField":{"nested":true}`) || created.Result == nil || created.Result.ResultCode != "00" {
		t.Fatalf("an unmodelled field did not survive: raw %s", created.Raw)
	}
	// Fields the API leaves out stay absent.
	if created.ClaimedAt != "" || created.CompletedAt != "" || created.Transaction != nil {
		t.Fatalf("absent fields are set: %+v", created)
	}

	read, err := client.GetTerminalPayment(ctx, testTerminalPaymentID)
	if err != nil || read.Status != "on_hold" {
		t.Fatalf("read: %v %+v", err, read)
	}
	waited, err := client.WaitForTerminalPayment(ctx, testTerminalPaymentID)
	if err != nil || waited.Status != "approved" {
		t.Fatalf("wait: %v %+v", err, waited)
	}
	if got := len(calls()); got != 4 {
		t.Fatalf("%d calls, want 4", got)
	}
}

func TestAReadCarriesTheResultAndTheLinkedTransaction(t *testing.T) {
	server, _ := newTestServer(t, terminalReply(http.StatusOK, terminalPaymentWith("approved", map[string]any{
		"claimedAt":   "2026-12-01T10:00:05Z",
		"completedAt": "2026-12-01T10:00:20Z",
		"result": map[string]any{
			"resultCode": "00", "authorizationCode": "A1B2C3", "maskedPan": "************4242",
			"cardScheme": "VISA", "terminalTransactionId": "tt-9", "message": "APPROVED",
		},
		"transaction": map[string]any{"id": "txn-1", "status": "approved", "linkedAt": "2026-12-01T10:00:21Z"},
	})))
	client := newTestClient(t, server.URL)

	payment, err := client.GetTerminalPayment(context.Background(), testTerminalPaymentID)
	if err != nil {
		t.Fatal(err)
	}
	want := TerminalPaymentResult{
		ResultCode: "00", AuthorizationCode: "A1B2C3", MaskedPAN: "************4242",
		CardScheme: "VISA", TerminalTransactionID: "tt-9", Message: "APPROVED",
	}
	if payment.Result == nil || *payment.Result != want {
		t.Fatalf("result = %+v", payment.Result)
	}
	if payment.ClaimedAt != "2026-12-01T10:00:05Z" || payment.CompletedAt != "2026-12-01T10:00:20Z" ||
		payment.Transaction == nil || payment.Transaction.ID != "txn-1" {
		t.Fatalf("payment = %+v", payment)
	}
}

func TestAMalformed2xxBodyIsAnAPIErrorOnEveryCall(t *testing.T) {
	noStatus := pendingTerminalPayment()
	delete(noStatus, "status")
	noID := pendingTerminalPayment()
	delete(noID, "id")
	bodies := map[string]reply{
		"no status":      terminalReply(http.StatusOK, noStatus),
		"no id":          terminalReply(http.StatusOK, noID),
		"numeric status": terminalReply(http.StatusOK, terminalPaymentWith("", map[string]any{"status": 7})),
		"no data":        {Status: http.StatusOK, Body: map[string]any{"success": true}},
		"text body":      {Status: http.StatusOK, Body: "not json"},
	}
	for name, body := range bodies {
		server, _ := newTestServer(t, body)
		client, _, _ := waitTestClient(t, server.URL)
		ctx := context.Background()

		calls := map[string]func() error{
			"create": func() error { _, err := client.CreateTerminalPayment(ctx, terminalParams()); return err },
			"get":    func() error { _, err := client.GetTerminalPayment(ctx, testTerminalPaymentID); return err },
			"wait":   func() error { _, err := client.WaitForTerminalPayment(ctx, testTerminalPaymentID); return err },
		}
		for call, run := range calls {
			var apiErr *APIError
			if err := run(); !errors.As(err, &apiErr) {
				t.Errorf("%s/%s: got %T %v, want *APIError", name, call, err, err)
			}
		}
	}
}

func TestTheTerminalPaymentListsAreTheContractListsInOrder(t *testing.T) {
	contract := loadTerminalContract(t)

	var statuses []string
	for _, status := range contract.Statuses {
		statuses = append(statuses, status.Value)
	}
	if !reflect.DeepEqual(TerminalPaymentStatuses, statuses) {
		t.Errorf("TerminalPaymentStatuses\n  sdk:      %v\n  contract: %v", TerminalPaymentStatuses, statuses)
	}
	if !reflect.DeepEqual(TerminalPaymentFinalStatuses, contract.FinalStatuses) {
		t.Errorf("TerminalPaymentFinalStatuses\n  sdk:      %v\n  contract: %v", TerminalPaymentFinalStatuses, contract.FinalStatuses)
	}
	var codes []string
	for _, outcome := range contract.Outcomes {
		codes = append(codes, outcome.Code)
	}
	if !reflect.DeepEqual(TerminalPaymentErrorCodes, codes) {
		t.Errorf("TerminalPaymentErrorCodes\n  sdk:      %v\n  contract: %v", TerminalPaymentErrorCodes, codes)
	}
	for _, status := range TerminalPaymentFinalStatuses {
		if !containsCode(TerminalPaymentStatuses, status) {
			t.Errorf("final status %q is not in the status list", status)
		}
	}
	for _, status := range TerminalPaymentStatuses {
		if got, want := IsTerminalPaymentFinal(status), containsCode(contract.FinalStatuses, status); got != want {
			t.Errorf("IsTerminalPaymentFinal(%q) = %v, want %v", status, got, want)
		}
	}
	for _, unknown := range []string{"", "APPROVED", "on_hold", "succeeded"} {
		if IsTerminalPaymentFinal(unknown) {
			t.Errorf("IsTerminalPaymentFinal(%q) = true; an unknown status must stay open", unknown)
		}
	}
	if got := len(TerminalPaymentStatuses); got != 7 {
		t.Errorf("%d statuses, want 7", got)
	}
	if contract.MaxWaitSeconds != maxTerminalPaymentWaitSeconds {
		t.Errorf("max wait %d, contract %d", maxTerminalPaymentWaitSeconds, contract.MaxWaitSeconds)
	}
	if limit := time.Duration(contract.ClaimWindowSeconds+contract.ResultWindowSecs) * time.Second; defaultTerminalPaymentWait <= limit {
		t.Errorf("default limit %s does not cover the claim and result windows (%s)", defaultTerminalPaymentWait, limit)
	}
}

// The online status vocabulary and its helpers stay as they were: a terminal
// payment never uses them.
func TestTheOnlineStatusHelpersAreLeftAlone(t *testing.T) {
	for _, status := range []string{"claimed", "approved", "declined", "unknown", "expired"} {
		if containsCode(Statuses, status) {
			t.Errorf("%q is in the online Statuses", status)
		}
		if IsPaid(status) || IsTerminal(status) {
			t.Errorf("IsPaid or IsTerminal is true for the terminal payment status %q", status)
		}
	}
	// cancelled is in both vocabularies, with another meaning.
	if !IsTerminal(StatusCancelled) || !IsTerminalPaymentFinal(TerminalPaymentStatusCancelled) {
		t.Error("cancelled must be final in both vocabularies")
	}
	if StatusCancelled != TerminalPaymentStatusCancelled {
		t.Error("the shared word changed")
	}
}

func TestAPaymentWebhookCarriesTheTerminalPayment(t *testing.T) {
	data := func(terminalPayment string) string {
		return `{"id":"d1","type":"payment.succeeded","createdAt":"2026-12-01T10:00:00Z","data":{` +
			`"transactionId":"txn-1","status":"succeeded","amount":10100,"grossAmount":10100,"currency":"EUR"` + terminalPayment + `}}`
	}

	event := mustVerify(t, data(`,"terminalPayment":{"id":"`+testTerminalPaymentID+`","reference":"receipt-1042","terminalReference":"TP0123456789ABCDEF"}`))
	got := event.Data.TerminalPayment
	if got == nil || got.ID != testTerminalPaymentID || got.Reference != "receipt-1042" || got.TerminalReference != "TP0123456789ABCDEF" {
		t.Fatalf("TerminalPayment = %+v", got)
	}

	// payment.failed, and a null reference, which reads as empty.
	failed := strings.Replace(data(`,"terminalPayment":{"id":"x","reference":null,"terminalReference":"TP1"}`), "payment.succeeded", "payment.failed", 1)
	if got := mustVerify(t, failed).Data.TerminalPayment; got == nil || got.ID != "x" || got.Reference != "" {
		t.Fatalf("payment.failed: TerminalPayment = %+v", got)
	}

	// Absent on every other event.
	if mustVerify(t, data("")).Data.TerminalPayment != nil {
		t.Error("TerminalPayment is set on an event without one")
	}

	// A shape that does not fit leaves it nil and the event still verifies.
	odd := mustVerify(t, data(`,"terminalPayment":{"id":7}`))
	if odd.Data.TerminalPayment != nil || !strings.Contains(string(odd.Data.Raw), `"terminalPayment":{"id":7}`) {
		t.Errorf("odd shape: %+v", odd.Data.TerminalPayment)
	}
}

func TestACancelledPaymentExposesItsCancelReasonOnAReadAndAReplay(t *testing.T) {
	cancelled := terminalPaymentWith("cancelled", map[string]any{"cancelReason": "TERMINAL_PAYMENT_DEVICE_OFFLINE"})
	server, _ := newTestServer(t, terminalReply(http.StatusOK, cancelled))
	client := newTestClient(t, server.URL)
	read, err := client.GetTerminalPayment(context.Background(), testTerminalPaymentID)
	if err != nil {
		t.Fatal(err)
	}
	if read.CancelReason != TerminalPaymentErrorDeviceOffline {
		t.Fatalf("read CancelReason = %q", read.CancelReason)
	}

	server, _ = newTestServer(t, terminalReply(http.StatusCreated, cancelled))
	client = newTestClient(t, server.URL)
	replay, err := client.CreateTerminalPayment(context.Background(), terminalParams())
	if err != nil {
		t.Fatal(err)
	}
	if replay.CancelReason != TerminalPaymentErrorDeviceOffline {
		t.Fatalf("replay CancelReason = %q", replay.CancelReason)
	}

	server, _ = newTestServer(t, terminalReply(http.StatusOK, terminalPaymentWith("cancelled", map[string]any{"cancelReason": "SOMETHING_NEW"})))
	client = newTestClient(t, server.URL)
	unknown, err := client.GetTerminalPayment(context.Background(), testTerminalPaymentID)
	if err != nil || unknown.CancelReason != "SOMETHING_NEW" {
		t.Fatalf("unknown reason: %v %+v", err, unknown)
	}
}

func TestAPaymentWithoutACancelReasonHasNone(t *testing.T) {
	server, _ := newTestServer(t, terminalReply(http.StatusOK, terminalPaymentWith("approved", nil)))
	client := newTestClient(t, server.URL)
	payment, err := client.GetTerminalPayment(context.Background(), testTerminalPaymentID)
	if err != nil {
		t.Fatal(err)
	}
	if payment.CancelReason != "" {
		t.Fatalf("CancelReason = %q, want empty", payment.CancelReason)
	}
}

func TestTheLinkedTransactionKeepsThePaymentRecordStatus(t *testing.T) {
	server, _ := newTestServer(t, terminalReply(http.StatusOK, terminalPaymentWith("approved", map[string]any{
		"transaction": map[string]any{"id": "txn-1", "status": "succeeded", "linkedAt": "2026-12-01T10:00:21Z"},
	})))
	client := newTestClient(t, server.URL)
	payment, err := client.GetTerminalPayment(context.Background(), testTerminalPaymentID)
	if err != nil {
		t.Fatal(err)
	}
	if payment.Transaction == nil || payment.Transaction.Status != "succeeded" {
		t.Fatalf("transaction = %+v", payment.Transaction)
	}
}
