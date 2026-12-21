// Command terminal-payment starts a card payment on one of your terminals and
// waits for the result. It is the runnable version of the README section
// "Register payments (terminal payments)".
//
//	export DOMINAITE_TERMINAL_KEY_ID=dmk_...
//	export DOMINAITE_TERMINAL_SECRET=dms_...
//	export DOMINAITE_BASE_URL=https://api.staging.dominaite.com/payments   # required
//	export DOMINAITE_TID=T0001234
//	go run ./examples/terminal-payment
//
// Use https://api.dominaite.com/payments for production. The terminal key holds
// the terminal-payments scope alone. It also calls Ping, the contract and the
// refund methods.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	dominaite "github.com/dominaite/merchant-sdk-go"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run() error {
	client, err := dominaite.New(
		os.Getenv("DOMINAITE_TERMINAL_KEY_ID"),
		os.Getenv("DOMINAITE_TERMINAL_SECRET"),
		dominaite.WithBaseURL(os.Getenv("DOMINAITE_BASE_URL")), // required
	)
	if err != nil {
		return err
	}

	// The wait holds up to 400 seconds by default. The context is the hard stop.
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()

	receipt := fmt.Sprintf("sdk-go-smoke-%d", time.Now().Unix())

	// Derive the key from your sale and its attempt number, never at random per
	// call. The order id carries the attempt: "-a1" is attempt 1 of this sale.
	// A retry of the same attempt sends the same key and replays the payment
	// instead of starting a second sale. A new attempt uses the next number
	// ("-a2"). Store the attempt count with the sale.
	key, err := dominaite.OrderIdempotencyKey("terminal", receipt+"-a1", 100, "EUR")
	if err != nil {
		return err
	}

	payment, err := client.CreateTerminalPayment(ctx, dominaite.CreateTerminalPaymentParams{
		TID:            os.Getenv("DOMINAITE_TID"),
		Amount:         100, // minor units: 100 = 1.00 EUR
		Currency:       "EUR",
		Reference:      receipt,
		IdempotencyKey: key,
	})
	if err != nil {
		var paymentErr *dominaite.TerminalPaymentError
		if errors.As(err, &paymentErr) {
			return fmt.Errorf("terminal refused: %s (HTTP %d)", paymentErr.ErrorCode, paymentErr.HTTPStatus)
		}
		return err
	}
	fmt.Printf("payment:  %s (%s)\n", payment.ID, payment.Status)

	result, err := client.WaitForTerminalPayment(ctx, payment.ID)
	if err != nil {
		// Not a verdict on the payment: it may still be live on the terminal.
		return fmt.Errorf("read it again with GetTerminalPayment, do not start a second one: %w", err)
	}
	fmt.Printf("status:   %s\n", result.Status)

	switch result.Status {
	case dominaite.TerminalPaymentStatusApproved:
		fmt.Println("paid")
	case dominaite.TerminalPaymentStatusUnknown:
		fmt.Println("the card may be charged: do not charge again, read the payment again later")
	case dominaite.TerminalPaymentStatusDeclined,
		dominaite.TerminalPaymentStatusExpired,
		dominaite.TerminalPaymentStatusCancelled:
		fmt.Println("the terminal reported no charge: check Transaction before you take another payment")
	default:
		fmt.Println("not final: the time limit passed first")
	}
	if result.Transaction != nil {
		fmt.Printf("record:   %s (%s)\n", result.Transaction.ID, result.Transaction.Status)
	}
	return nil
}
