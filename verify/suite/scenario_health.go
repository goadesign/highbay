// This file waits for the candidate services in one scenario to become ready.
package suite

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"
)

// waitForCandidateReadiness uses the approved probe for adopted commands and
// the two health endpoints for Highbay commands. An exited sibling interrupts
// startup before the overall deadline.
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
		var adopted string
		for _, service := range services {
			select {
			case exit := <-exited:
				return running.startupExitError(exit)
			default:
			}
			if running.startup != nil {
				if setup, ok := running.startup.snapshot.Setup.Services[service.Key]; ok {
					addr := running.Address(service.Key, setup.Readiness.Listener)
					if err := checkApprovedReadiness(ctx, client, addr, setup.Readiness); err != nil {
						pending, adopted = err, service.Key
						break
					}
					continue
				}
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
				return running.startupExitError(exit)
			default:
				return ctx.Err()
			}
		}
		select {
		case exit := <-exited:
			return running.startupExitError(exit)
		case <-ctx.Done():
			if adopted != "" && errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return running.startup.fail(adopted, StartupService, StartupReadinessTimeout, pending)
			}
			return fmt.Errorf("waiting for candidate readiness: %w", errors.Join(ctx.Err(), pending))
		case <-ticker.C:
		}
	}
}

// startupExitError identifies the service or dependency that stopped during
// startup. A later exit is a scenario failure with the usual diagnostics.
func (p *CandidateProcesses) startupExitError(exit scenarioExit) error {
	err := exit.err()
	if p.startup == nil {
		return err
	}
	if exit.dependencyErr != nil {
		return p.startup.fail(exit.key, StartupDependency, StartupProcessFailed, err)
	}
	if _, adopted := p.startup.snapshot.Setup.Services[exit.key]; adopted {
		return p.startup.fail(exit.key, StartupService, StartupProcessFailed, err)
	}
	return err
}

// checkApprovedReadiness uses only the local address allocated to the service.
func checkApprovedReadiness(ctx context.Context, client *http.Client, addr string, probe LaunchReadiness) error {
	if probe.Probe == ProbeTCP {
		dialer := net.Dialer{Timeout: 250 * time.Millisecond}
		conn, err := dialer.DialContext(ctx, "tcp4", addr)
		if err != nil {
			return err
		}
		return conn.Close()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+probe.Path, nil)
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
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("readiness returned status %d", response.StatusCode)
	}
	return nil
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
