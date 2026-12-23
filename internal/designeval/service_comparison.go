// This file compares the inputs that establish whether a Builder must update a service.
package designeval

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/goadesign/highbay/internal/importguard"
)

// ServiceInputs holds the exact identities needed to compare two evaluations
// without opening their Contract Sheets or generated declarations.
type ServiceInputs struct {
	Contracts      []serviceSliceInput                    `json:"contracts"`
	NewServiceCode []string                               `json:"new_service_code,omitempty"`
	Locations      map[string]importguard.ServiceLocation `json:"locations,omitempty"`
	// AdoptedPrograms records the file count for each adopted command.
	AdoptedPrograms map[string]AdoptedProgram `json:"adopted_programs,omitempty"`
}

// AdoptedProgram records which module supplied an existing command and how
// many committed files are in its writable scope. The path list is read on demand.
type AdoptedProgram struct {
	// ModulePrefix identifies the module relative to the repository root.
	ModulePrefix string `json:"module_prefix,omitempty"`
	// FileCount is the number of regular command files at the inspected commit.
	FileCount int `json:"file_count"`
}

// serviceSliceInput identifies the C4, generated code, call and Flow evidence
// that travels with one evaluated service contract.
type serviceSliceInput struct {
	ServiceKey   string        `json:"service_key"`
	ContainerKey string        `json:"container_key,omitempty"`
	Container    ContainerSnap `json:"container,omitzero"`
	Contract     string        `json:"contract"`
	Generated    string        `json:"generated,omitempty"`
	Calls        string        `json:"calls,omitempty"`
	Examples     string        `json:"examples"`
}

// ServiceInputsOf selects the inputs that affect a service's Build assignment.
func ServiceInputsOf(eval *SystemEvaluation) *ServiceInputs {
	if eval == nil {
		return nil
	}
	inputs := &ServiceInputs{
		Contracts:       make([]serviceSliceInput, 0, len(eval.ServiceContracts)),
		NewServiceCode:  eval.NewServiceCode,
		Locations:       eval.ServiceLocations,
		AdoptedPrograms: eval.AdoptedPrograms,
	}
	for _, contract := range eval.ServiceContracts {
		input := serviceSliceInput{
			ServiceKey: contract.ServiceKey,
			Contract:   serviceInputDigest(contract), Examples: serviceInputDigest(serviceFlowExamples(eval, contract)),
		}
		if gen := eval.Declarations["ServiceGenerated:"+contract.ServiceKey]; gen != "" {
			sum := sha256.Sum256([]byte(gen))
			input.Generated = hex.EncodeToString(sum[:])
		}
		if contract.ContainerKey != nil && *contract.ContainerKey != "" {
			input.ContainerKey = *contract.ContainerKey
			input.Container = eval.Structural.Containers[input.ContainerKey]
			input.Calls = containerCallDigest(eval.Structural.Calls, input.ContainerKey)
		}
		inputs.Contracts = append(inputs.Contracts, input)
	}
	return inputs
}

// Keys names the evaluated services in their declared order.
func (inputs *ServiceInputs) Keys() []string {
	keys := make([]string, len(inputs.Contracts))
	for i, contract := range inputs.Contracts {
		keys[i] = contract.ServiceKey
	}
	return keys
}

// CompareServiceInputs identifies affected services and whether each may reuse
// a Flow, from evaluated inputs and exact authored paths.
func CompareServiceInputs(before, after *ServiceInputs, paths []string) []ServiceChange {
	if after == nil {
		return nil
	}
	priorInputs := make(map[string]serviceSliceInput)
	if before != nil {
		for _, contract := range before.Contracts {
			priorInputs[contract.ServiceKey] = contract
		}
	}
	changes := make(map[string]ServiceChange)
	for _, change := range AuthoredServiceChanges(after.Keys(), paths) {
		changes[change.ServiceKey] = change
	}
	for _, next := range after.Contracts {
		if !sameServiceInputs(priorInputs[next.ServiceKey], next) {
			changes[next.ServiceKey] = ServiceChange{ServiceKey: next.ServiceKey}
		}
	}
	for _, key := range after.NewServiceCode {
		location := after.Locations[key]
		if location.Composition == importguard.ProjectComposition && (before == nil || before.Locations[key] != location) {
			changes[key] = ServiceChange{ServiceKey: key}
		}
	}
	result := make([]ServiceChange, 0, len(changes))
	for _, key := range slices.Sorted(maps.Keys(changes)) {
		result = append(result, changes[key])
	}
	return result
}

// sameServiceInputs compares the exact evaluated inputs. Generated code can
// contribute only when both revisions recorded it.
func sameServiceInputs(before, after serviceSliceInput) bool {
	if before.Generated == "" || after.Generated == "" {
		before.Generated, after.Generated = "", ""
	}
	return before.Contract != "" && before.Examples != "" && before == after
}

// containerCallDigest covers every call involving the selected C4 container.
func containerCallDigest(calls map[string]CallSnap, container string) string {
	token := url.QueryEscape(container)
	selected := make(map[string]CallSnap)
	for name, value := range calls {
		caller, remaining, _ := strings.Cut(name, callSnapSeparator)
		target, _, _ := strings.Cut(remaining, callSnapSeparator)
		if caller == token || target == token {
			selected[name] = value
		}
	}
	return serviceInputDigest(selected)
}

// serviceInputDigest identifies the encoded input. Unencodable values cannot
// establish equality with an earlier evaluation.
func serviceInputDigest(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
