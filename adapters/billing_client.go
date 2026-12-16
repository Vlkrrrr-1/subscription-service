// Package adapters contains outbound infrastructure implementations of
// the contracts ports: the HTTP billing client and the system clock /
// id generator. All transport concerns — URLs, JSON shapes, status
// codes, timeouts — live here and never leak inwards.
package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/Vlkrrrr-1/subscription-service/contracts"
)

// defaultTimeout bounds every billing call even if the caller forgot to
// set one on the http.Client — an unbounded external call inside a
// request path is an outage waiting to happen.
const defaultTimeout = 10 * time.Second

// HTTPBillingClient implements contracts.BillingClient over the billing
// provider's REST API.
type HTTPBillingClient struct {
	client  *http.Client
	baseURL string
}

var _ contracts.BillingClient = (*HTTPBillingClient)(nil)

// NewHTTPBillingClient builds a client for the given base URL (e.g.
// "https://api.billing.com"). The base URL is injected — hardcoding
// endpoints in business flow was one of the original sins.
func NewHTTPBillingClient(client *http.Client, baseURL string) *HTTPBillingClient {
	switch {
	case client == nil:
		client = &http.Client{Timeout: defaultTimeout}
	case client.Timeout == 0:
		// Enforce the bound without mutating the caller's client.
		clone := *client
		clone.Timeout = defaultTimeout
		client = &clone
	}
	return &HTTPBillingClient{client: client, baseURL: baseURL}
}

// drainAndClose consumes a bounded remainder of the body before closing
// so the underlying connection can return to the keep-alive pool instead
// of being torn down.
func drainAndClose(body io.ReadCloser) {
	_, _ = io.Copy(io.Discard, io.LimitReader(body, 4<<10))
	_ = body.Close()
}

// ValidateCustomer reports whether the customer may subscribe.
//
// Error handling here is the business-critical part: a transport
// failure or an unexpected status returns an error ("unknown"), which
// callers must not collapse into "invalid customer". The original code
// ignored the error and read a zero-value struct — rejecting every
// customer whenever billing hiccuped.
func (c *HTTPBillingClient) ValidateCustomer(ctx context.Context, customerID string) (bool, error) {
	// PathEscape: a customer id with '/', '?' or spaces must not be able
	// to rewrite the request path.
	endpoint := c.baseURL + "/validate/" + url.PathEscape(customerID)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return false, fmt.Errorf("build validate request: %w", err)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		// Checked BEFORE touching resp: on error resp is nil and the
		// original `defer resp.Body.Close()` panics.
		return false, fmt.Errorf("call billing validate: %w", err)
	}
	defer drainAndClose(resp.Body)

	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("billing validate: unexpected status %d", resp.StatusCode)
	}

	var body struct {
		Valid bool `json:"valid"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return false, fmt.Errorf("decode validate response: %w", err)
	}
	return body.Valid, nil
}

// refundPayload is the provider's wire format. Money stays integer cents
// on the wire; if a provider ever requires decimal units, the conversion
// happens here and nowhere else.
type refundPayload struct {
	SubscriptionID string `json:"subscription_id"`
	AmountCents    int64  `json:"amount_cents"`
	IdempotencyKey string `json:"idempotency_key"`
}

// Refund asks the provider to pay the amount back. Safe to retry: the
// idempotency key (also sent as a header) lets the provider deduplicate
// repeated deliveries of the same refund obligation.
func (c *HTTPBillingClient) Refund(ctx context.Context, refund contracts.RefundRequest) error {
	payload, err := json.Marshal(refundPayload{
		SubscriptionID: refund.SubscriptionID,
		AmountCents:    int64(refund.AmountCents),
		IdempotencyKey: refund.IdempotencyKey,
	})
	if err != nil {
		return fmt.Errorf("marshal refund payload: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/refund", bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("build refund request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", refund.IdempotencyKey)

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("call billing refund: %w", err)
	}
	defer drainAndClose(resp.Body)

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("billing refund: unexpected status %d", resp.StatusCode)
	}
	return nil
}
