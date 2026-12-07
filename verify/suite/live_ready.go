// This file defines the readiness message emitted by live evaluator suites.
package suite

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
)

type (
	// LiveReady reports the system that the evaluator has started in --live
	// mode. The verifier reads this message from the evaluator's standard output.
	LiveReady struct {
		// URL is the system's entry point and names one of its ready services.
		URL string `json:"url"`
		// Environment identifies the selected dependency profile for this live start.
		Environment string `json:"environment,omitempty"`
		// Services identifies the ready service processes by their design keys.
		// Single-binary suites omit this field during the Studio cutover.
		Services map[string]LiveService `json:"services,omitempty"`
	}

	// LiveService is one ready service's loopback origin and prompt registry.
	LiveService struct {
		// URL is the service's IPv4 loopback HTTP origin.
		URL string `json:"url"`
		// PromptIDs lists the prompt IDs registered by this service. An empty
		// list means this service has no editable prompts.
		PromptIDs []string `json:"prompt_ids"`
	}
)

// DecodeLiveReady reads exactly one readiness message and validates its origins
// and prompt identities before the verifier uses them for prompt edits.
func DecodeLiveReady(line []byte) (LiveReady, error) {
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	var ready LiveReady
	if err := dec.Decode(&ready); err != nil {
		return LiveReady{}, fmt.Errorf("decode live readiness: %w", err)
	}
	if err := dec.Decode(new(json.RawMessage)); !errors.Is(err, io.EOF) {
		return LiveReady{}, errors.New("live readiness must contain exactly one JSON message")
	}
	if err := validateLiveReady(ready); err != nil {
		return LiveReady{}, err
	}
	return ready, nil
}

// validateReadyBinaries verifies the new registry represents every candidate
// process started by the suite. Older evaluators report only their entry point.
func validateReadyBinaries(ready LiveReady, binaries []string) error {
	if err := validateLiveReady(ready); err != nil || ready.Services == nil {
		return err
	}
	if len(ready.Services) != len(binaries) {
		return errors.New("live readiness must report each candidate service")
	}
	for _, key := range binaries {
		if _, found := ready.Services[key]; !found {
			return fmt.Errorf("live readiness is missing candidate service %q", key)
		}
	}
	return nil
}

// validateLiveReady checks the same contract before emission and after decode.
func validateLiveReady(ready LiveReady) error {
	if _, err := parseLiveOrigin(ready.URL); err != nil {
		return err
	}
	if ready.Services == nil {
		return nil
	}
	entryPointFound := false
	for _, key := range slices.Sorted(maps.Keys(ready.Services)) {
		service := ready.Services[key]
		if strings.TrimSpace(key) == "" {
			return errors.New("a ready service must have a design key")
		}
		if _, err := parseLiveOrigin(service.URL); err != nil {
			return fmt.Errorf("live service %q: %w", key, err)
		}
		if err := validatePromptIDs(service.PromptIDs); err != nil {
			return fmt.Errorf("live service %q: %w", key, err)
		}
		entryPointFound = entryPointFound || ready.URL == service.URL
	}
	if !entryPointFound {
		return errors.New("the live entry point must name a ready service")
	}
	return nil
}

// validatePromptIDs admits each prompt at most once per service. Distinct
// services may register the same prompt ID independently.
func validatePromptIDs(ids []string) error {
	if ids == nil {
		return errors.New("prompt_ids must be a list")
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id == "" || seen[id] {
			return fmt.Errorf("invalid or duplicate prompt ID %q", id)
		}
		seen[id] = true
	}
	return nil
}
