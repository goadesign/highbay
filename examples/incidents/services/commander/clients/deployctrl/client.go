// Package deployctrl wraps the external Deploy Controller HTTP API for the
// Incident Commander service. It isolates transport and wire types from the
// service's business logic.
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
)

type (
	// Client executes confirmed canary rollbacks against the external Deploy Controller.
	Client interface {
		// ExecuteCanaryRollback instructs the Deploy Controller to roll back
		// req.SuspectRelease for req.IncidentID.
		ExecuteCanaryRollback(ctx context.Context, req RollbackRequest) (RollbackResult, error)
	}

	// RollbackRequest identifies the incident and canary release to roll back.
	RollbackRequest struct {
		// IncidentID is the incident identifier used as an idempotency key.
		IncidentID string `json:"incident_id"`
		// ResponderID is the authenticated responder authorizing the rollback.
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

	// httpClient calls the external Deploy Controller over HTTP.
	httpClient struct {
		// baseURL is the normalized http:// origin of the Deploy Controller.
		baseURL string
		// client sends HTTP requests to the Deploy Controller.
		client *http.Client
	}
)

// New returns a Client targeting addr (either host:port or an explicit http(s):// URL).
func New(addr string) Client {
	base := strings.TrimRight(strings.TrimSpace(addr), "/")
	if base != "" && !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		base = "http://" + base
	}
	return &httpClient{baseURL: base, client: http.DefaultClient}
}

// ExecuteCanaryRollback posts a rollback request to POST /rollbacks.
func (c *httpClient) ExecuteCanaryRollback(ctx context.Context, req RollbackRequest) (RollbackResult, error) {
	if c.baseURL == "" {
		return RollbackResult{}, errors.New("deploy controller address is not configured")
	}
	body, err := json.Marshal(req)
	if err != nil {
		return RollbackResult{}, fmt.Errorf("encode rollback request: %w", err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/rollbacks", bytes.NewReader(body))
	if err != nil {
		return RollbackResult{}, fmt.Errorf("build rollback request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(httpReq)
	if err != nil {
		return RollbackResult{}, fmt.Errorf("call deploy controller: %w", err)
	}
	raw, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if err := errors.Join(readErr, closeErr); err != nil {
		return RollbackResult{}, fmt.Errorf("read deploy controller response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return RollbackResult{}, fmt.Errorf("deploy controller returned %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out RollbackResult
	if err := json.Unmarshal(raw, &out); err != nil {
		return RollbackResult{}, fmt.Errorf("decode deploy controller response: %w", err)
	}
	return out, nil
}
