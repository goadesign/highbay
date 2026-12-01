// Package deployctrl wraps the external Deploy Controller HTTP API for the
// Incident Commander service. It isolates transport and wire types from the
// service's business logic and validates returned status fields at the HTTP edge.
package deployctrl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type (
	// Client executes confirmed canary rollbacks and feature-flag kill switches
	// against the external Deploy Controller.
	Client interface {
		// ExecuteCanaryRollback instructs the Deploy Controller to roll back
		// req.SuspectRelease for req.IncidentID.
		ExecuteCanaryRollback(ctx context.Context, req RollbackRequest) (RollbackResult, error)
		// PinFeatureFlag instructs the Deploy Controller to pin req.FlagKey off
		// for req.IncidentID without rolling back a release.
		PinFeatureFlag(ctx context.Context, req FlagPinRequest) (FlagPinResult, error)
	}

	// RollbackRequest identifies the incident and canary release to roll back.
	RollbackRequest struct {
		// IncidentID is the incident identifier used as an idempotency key.
		IncidentID string `json:"incident_id"`
		// ResponderID is the on-call responder identity authorizing the rollback.
		ResponderID string `json:"responder_id"`
		// SuspectRelease is the canary release tag to roll back.
		SuspectRelease string `json:"suspect_release"`
	}

	// RollbackResult reports the Deploy Controller's rollback outcome.
	RollbackResult struct {
		// IncidentID echoes the rolled-back incident identifier.
		IncidentID string `json:"incident_id"`
		// Status is the resulting deployment status ("rolled_back").
		Status string `json:"status"`
		// Release is the release tag that was rolled back.
		Release string `json:"release"`
	}

	// FlagPinRequest identifies the incident and feature flag to pin off.
	FlagPinRequest struct {
		// IncidentID is the incident identifier used as an idempotency key.
		IncidentID string `json:"incident_id"`
		// ResponderID is the on-call responder identity authorizing the flag pin.
		ResponderID string `json:"responder_id"`
		// FlagKey is the feature flag key to pin off.
		FlagKey string `json:"flag_key"`
	}

	// FlagPinResult reports the Deploy Controller's feature-flag pin outcome.
	FlagPinResult struct {
		// IncidentID echoes the mitigated incident identifier.
		IncidentID string `json:"incident_id"`
		// Status is the resulting mitigation status ("flag_pinned").
		Status string `json:"status"`
		// FlagKey is the feature flag key that was pinned off.
		FlagKey string `json:"flag_key"`
	}

	// httpClient calls the external Deploy Controller over HTTP with a bounded timeout.
	httpClient struct {
		// baseURL is the normalized http(s):// origin of the Deploy Controller.
		baseURL string
		// client sends bounded-timeout HTTP requests to the Deploy Controller.
		client *http.Client
	}
)

// requestTimeout bounds each outbound HTTP call to the Deploy Controller.
const requestTimeout = 10 * time.Second

// New returns a Client targeting addr (either host:port or an explicit http(s):// URL).
func New(addr string) Client {
	base := strings.TrimRight(strings.TrimSpace(addr), "/")
	if base != "" && !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		base = "http://" + base
	}
	return &httpClient{
		baseURL: base,
		client:  &http.Client{Timeout: requestTimeout},
	}
}

// ExecuteCanaryRollback posts a rollback request to POST /rollbacks with a
// payload-derived Idempotency-Key and verifies that the Deploy Controller
// confirmed status="rolled_back" with a non-empty release.
func (c *httpClient) ExecuteCanaryRollback(ctx context.Context, req RollbackRequest) (RollbackResult, error) {
	var out RollbackResult
	idemKey := "rollback/" + req.IncidentID + "/" + req.SuspectRelease
	if err := c.postJSON(ctx, "/rollbacks", idemKey, req, &out); err != nil {
		return RollbackResult{}, err
	}
	if out.Status != "rolled_back" || strings.TrimSpace(out.Release) == "" {
		return RollbackResult{}, fmt.Errorf(
			"deploy controller /rollbacks returned unexpected outcome (status=%q, release=%q)",
			out.Status, out.Release,
		)
	}
	return out, nil
}

// PinFeatureFlag posts a feature-flag kill-switch request to POST /flags/pin
// with a payload-derived Idempotency-Key and verifies that the Deploy Controller
// confirmed status="flag_pinned" with a non-empty flag_key.
func (c *httpClient) PinFeatureFlag(ctx context.Context, req FlagPinRequest) (FlagPinResult, error) {
	var out FlagPinResult
	idemKey := "flag-pin/" + req.IncidentID + "/" + req.FlagKey
	if err := c.postJSON(ctx, "/flags/pin", idemKey, req, &out); err != nil {
		return FlagPinResult{}, err
	}
	if out.Status != "flag_pinned" || strings.TrimSpace(out.FlagKey) == "" {
		return FlagPinResult{}, fmt.Errorf(
			"deploy controller /flags/pin returned unexpected outcome (status=%q, flag_key=%q)",
			out.Status, out.FlagKey,
		)
	}
	return out, nil
}

// postJSON sends payload to path on c.baseURL with Idempotency-Key and
// JSON-decodes the HTTP 200 body into dst.
func (c *httpClient) postJSON(ctx context.Context, path, idemKey string, payload, dst any) error {
	if c.baseURL == "" {
		return errors.New("deploy controller address is not configured")
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode %s request: %w", path, err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build %s request: %w", path, err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Idempotency-Key", idemKey)
	resp, err := c.client.Do(httpReq)
	if err != nil {
		return fmt.Errorf("call deploy controller %s: %w", path, err)
	}
	raw, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if err := errors.Join(readErr, closeErr); err != nil {
		return fmt.Errorf("read deploy controller %s response: %w", path, err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("deploy controller %s returned %d: %s", path, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("decode deploy controller %s response: %w", path, err)
	}
	return nil
}
