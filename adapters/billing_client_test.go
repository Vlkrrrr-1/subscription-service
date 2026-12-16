package adapters

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Vlkrrrr-1/subscription-service/contracts"
)

// httptest (stdlib) is the right tool HERE — at the adapter boundary.
// Use case tests must never spin up HTTP servers; they mock the
// contracts.BillingClient interface instead.

func TestValidateCustomer(t *testing.T) {
	tests := []struct {
		name      string
		status    int
		body      string
		wantValid bool
		wantErr   bool
	}{
		{"valid customer", http.StatusOK, `{"valid": true}`, true, false},
		{"invalid customer", http.StatusOK, `{"valid": false}`, false, false},
		{"provider error is unknown, not invalid", http.StatusInternalServerError, ``, false, true},
		{"garbage body is an error", http.StatusOK, `{truncated`, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer srv.Close()

			client := NewHTTPBillingClient(srv.Client(), srv.URL)
			valid, err := client.ValidateCustomer(context.Background(), "cust-1")
			if (err != nil) != tt.wantErr {
				t.Fatalf("wantErr=%v, got %v", tt.wantErr, err)
			}
			if valid != tt.wantValid {
				t.Fatalf("want valid=%v, got %v", tt.wantValid, valid)
			}
		})
	}
}

func TestValidateCustomer_TransportError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	srv.Close() // connection refused

	client := NewHTTPBillingClient(nil, srv.URL)
	_, err := client.ValidateCustomer(context.Background(), "cust-1")
	if err == nil {
		t.Fatal("transport failure must surface as an error, not as 'invalid customer'")
	}
}

func TestValidateCustomer_EscapesCustomerID(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.EscapedPath()
		_, _ = w.Write([]byte(`{"valid": true}`))
	}))
	defer srv.Close()

	client := NewHTTPBillingClient(srv.Client(), srv.URL)
	// A hostile id must not be able to rewrite the request path.
	if _, err := client.ValidateCustomer(context.Background(), "../refund?x=1"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotPath != "/validate/..%2Frefund%3Fx=1" {
		t.Fatalf("customer id was not escaped, path: %q", gotPath)
	}
}

func TestRefund(t *testing.T) {
	var (
		gotMethod, gotPath, gotIdemKey, gotContentType string
		gotBody                                        refundPayload
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		gotIdemKey = r.Header.Get("Idempotency-Key")
		gotContentType = r.Header.Get("Content-Type")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	client := NewHTTPBillingClient(srv.Client(), srv.URL)
	err := client.Refund(context.Background(), contracts.RefundRequest{
		IdempotencyKey: "refund:sub-1",
		SubscriptionID: "sub-1",
		AmountCents:    1500,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if gotMethod != http.MethodPost || gotPath != "/refund" {
		t.Fatalf("want POST /refund, got %s %s", gotMethod, gotPath)
	}
	if gotContentType != "application/json" {
		t.Fatalf("want application/json, got %q", gotContentType)
	}
	if gotIdemKey != "refund:sub-1" {
		t.Fatalf("idempotency key not sent, got %q", gotIdemKey)
	}
	// Money is integer cents on the wire — never a float.
	if gotBody.AmountCents != 1500 || gotBody.SubscriptionID != "sub-1" || gotBody.IdempotencyKey != "refund:sub-1" {
		t.Fatalf("payload mismatch: %+v", gotBody)
	}
}

func TestRefund_ProviderFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()

	client := NewHTTPBillingClient(srv.Client(), srv.URL)
	err := client.Refund(context.Background(), contracts.RefundRequest{
		IdempotencyKey: "refund:sub-1",
		SubscriptionID: "sub-1",
		AmountCents:    1500,
	})
	if err == nil {
		t.Fatal("non-2xx must be an error: a lost refund is lost money")
	}
}
