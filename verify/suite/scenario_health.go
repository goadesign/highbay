// This file waits for the candidate services in one scenario to become ready.
package suite

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// waitForCandidateReadiness polls both health endpoints on every child. One
// unresponsive status handler gets a short request deadline so an exited
// sibling can interrupt setup before the overall startup deadline.
func waitForCandidateReadiness(
	ctx context.Context, services []CandidateService, running *CandidateProcesses, exited <-chan scenarioExit,
) error {
	client := &http.Client{
		Transport: &http.Transport{DisableKeepAlives: true},
		Timeout:   250 * time.Millisecond,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		var pending error
		for _, service := range services {
			select {
			case exit := <-exited:
				return exit.err()
			default:
			}
			origin := "http://" + running.Address(service.Key, HTTPListener)
			if err := checkCandidateHealth(ctx, client, origin); err != nil {
				pending = fmt.Errorf("service %q: %w", service.Key, err)
				break
			}
		}
		if pending == nil {
			select {
			case exit := <-exited:
				return exit.err()
			default:
				return ctx.Err()
			}
		}
		select {
		case exit := <-exited:
			return exit.err()
		case <-ctx.Done():
			return fmt.Errorf("waiting for candidate readiness: %w", errors.Join(ctx.Err(), pending))
		case <-ticker.C:
		}
	}
}

// checkCandidateHealth uses only the inherited HTTP listener of this process.
func checkCandidateHealth(ctx context.Context, client *http.Client, origin string) error {
	for _, path := range []string{"/livez", "/readyz"} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+path, nil)
		if err != nil {
			return err
		}
		response, err := client.Do(req)
		if err != nil {
			return err
		}
		if err := response.Body.Close(); err != nil {
			return err
		}
		if response.StatusCode != http.StatusOK {
			return fmt.Errorf("%s returned status %d", path, response.StatusCode)
		}
	}
	return nil
}
