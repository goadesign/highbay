// This file describes the approved inputs for starting a project's services
// and local dependencies during one verification scenario.
package suite

import (
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
)

type (
	// LaunchSetup records how to start the project's own commands. The verifier
	// binds each service key to a binary from the accepted candidate commit.
	// The record stores references to development values and never their values.
	LaunchSetup struct {
		// Services gives launch inputs for each project-owned service to verify.
		Services map[string]ServiceLaunch `json:"services"`
		// Dependencies gives the local containers a scenario starts first.
		Dependencies map[string]DependencyLaunch `json:"dependencies"`
	}

	// ServiceLaunch tells one adopted binary which local addresses and inputs to
	// use. It does not name a binary or any executable other than that service.
	ServiceLaunch struct {
		// Args gives the binary its argument tokens in command-line order.
		Args []LaunchValue `json:"args"`
		// Env supplies the named variables to the service process.
		Env map[string]LaunchValue `json:"env"`
		// Listeners names the distinct loopback endpoints the binary opens.
		Listeners []ListenerKind `json:"listeners"`
		// Readiness names the endpoint that must be ready before tests can run.
		Readiness LaunchReadiness `json:"readiness"`
		// Sources identify the development instructions reviewed for this command.
		Sources []StartupCitation `json:"sources"`
	}

	// DependencyLaunch gives the scenario a container whose image and exposed
	// port are fixed by the approved setup.
	DependencyLaunch struct {
		// Image is a Docker image reference pinned by its SHA-256 digest.
		Image string `json:"image"`
		// Port is the TCP port published on an allocated IPv4 loopback port.
		Port uint16 `json:"port"`
		// DataDir receives a new scenario-owned directory inside the container.
		DataDir string `json:"data_dir"`
		// Args are tokens passed to the image's existing entrypoint.
		Args []LaunchValue `json:"args"`
		// Env supplies the named variables to the dependency container.
		Env map[string]LaunchValue `json:"env"`
		// Sources identify the committed configuration reviewed for this dependency.
		Sources []StartupCitation `json:"sources"`
	}

	// StartupCitation locates a resource's startup instructions in the
	// committed project. The verifier resolves their exact file identities.
	StartupCitation struct {
		File    string `json:"file"`
		Section string `json:"section"`
	}

	// LaunchValue is one argument token or environment value. The runner joins
	// its parts in order without shell parsing.
	LaunchValue []LaunchPart

	// LaunchPart is exactly one literal or reference in a launch value.
	LaunchPart struct {
		// Literal holds ordinary non-secret text, including an empty token.
		Literal *string `json:"literal,omitempty"`
		// Endpoint refers to a loopback address allocated for this scenario.
		Endpoint *LaunchEndpoint `json:"endpoint,omitempty"`
		// ProjectFile refers to a cited file in the candidate's pinned module.
		ProjectFile string `json:"project_file,omitempty"`
		// DevelopmentEnv names a selected variable in the server's existing
		// development environment. The approval stores only the name.
		DevelopmentEnv string `json:"development_env,omitempty"`
	}

	// LaunchEndpoint selects one part of a service's or dependency's allocated address.
	LaunchEndpoint struct {
		// Service is the service key when the address belongs to a service.
		Service string `json:"service,omitempty"`
		// Listener is required with Service and names its HTTP or gRPC endpoint.
		Listener ListenerKind `json:"listener,omitempty"`
		// Dependency is the key when the address belongs to a container.
		Dependency string `json:"dependency,omitempty"`
		// Format selects the whole address, host, or port.
		Format EndpointFormat `json:"format"`
	}

	// EndpointFormat names the representation of an allocated TCP endpoint.
	EndpointFormat string

	// LaunchReadiness selects a TCP connection or an HTTP request to one
	// allocated service listener.
	LaunchReadiness struct {
		// Listener names one endpoint in the service's listener list.
		Listener ListenerKind `json:"listener"`
		// Probe names the check that must succeed.
		Probe ReadinessProbe `json:"probe"`
		// Path is the absolute path of an HTTP check on the allocated listener.
		Path string `json:"path,omitempty"`
	}

	// ReadinessProbe names the check that establishes a listener is ready.
	ReadinessProbe string
)

const (
	// EndpointAddress renders the host and port together.
	EndpointAddress EndpointFormat = "address"
	// EndpointHost renders the IPv4 host.
	EndpointHost EndpointFormat = "host"
	// EndpointPort renders the assigned port number.
	EndpointPort EndpointFormat = "port"
	// ProbeTCP succeeds when the allocated listener accepts a connection.
	ProbeTCP ReadinessProbe = "tcp"
	// ProbeHTTP succeeds on a successful response to the configured path.
	ProbeHTTP ReadinessProbe = "http"
)

var (
	// launchKey matches the service and dependency names used as resource keys.
	launchKey = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
	// launchEnvName matches variable names accepted in process environments.
	launchEnvName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// SourceFiles returns the distinct committed files the proposal cites. Each
// resource supplies at least one reference the owner can inspect.
func (s LaunchSetup) SourceFiles() ([]string, error) {
	files := make(map[string]struct{})
	add := func(sources []StartupCitation) error {
		if len(sources) == 0 {
			return errors.New("a startup resource must cite its committed instructions")
		}
		for _, citation := range sources {
			if !fs.ValidPath(citation.File) || citation.File == "." ||
				strings.ContainsRune(citation.File, '\\') || strings.TrimSpace(citation.Section) == "" {
				return fmt.Errorf("invalid startup citation for %q", citation.File)
			}
			files[citation.File] = struct{}{}
		}
		return nil
	}
	for key, service := range s.Services {
		if err := add(service.Sources); err != nil {
			return nil, fmt.Errorf("service %q: %w", key, err)
		}
	}
	for key, dependency := range s.Dependencies {
		if err := add(dependency.Sources); err != nil {
			return nil, fmt.Errorf("dependency %q: %w", key, err)
		}
	}
	return slices.Sorted(maps.Keys(files)), nil
}

// Validate checks the complete graph before starting any dependency or
// service. The caller separately binds the service keys to its candidate.
func (s LaunchSetup) Validate() error {
	if len(s.Services) == 0 {
		return errors.New("launch setup must name at least one service")
	}
	for key, service := range s.Services {
		if !launchKey.MatchString(key) {
			return fmt.Errorf("invalid service key %q", key)
		}
		if err := service.validateReadiness(); err != nil {
			return fmt.Errorf("service %q: %w", key, err)
		}
		if err := s.validateBindings(service.Args, service.Env, true); err != nil {
			return fmt.Errorf("service %q: %w", key, err)
		}
	}
	for key, dep := range s.Dependencies {
		if !launchKey.MatchString(key) || dep.Port == 0 {
			return fmt.Errorf("dependency %q requires a valid key and TCP port", key)
		}
		if !pinnedImage(dep.Image) {
			return fmt.Errorf("dependency %q requires an image pinned by SHA-256", key)
		}
		if !path.IsAbs(dep.DataDir) || dep.DataDir == "/" || path.Clean(dep.DataDir) != dep.DataDir {
			return fmt.Errorf("dependency %q requires an absolute container data directory", key)
		}
		if err := s.validateBindings(dep.Args, dep.Env, false); err != nil {
			return fmt.Errorf("dependency %q: %w", key, err)
		}
	}
	return nil
}

// validateReadiness requires one probe of one declared listener.
func (s ServiceLaunch) validateReadiness() error {
	seen := make(map[ListenerKind]bool, len(s.Listeners))
	for _, kind := range s.Listeners {
		if seen[kind] || (kind != HTTPListener && kind != GRPCListener) {
			return fmt.Errorf("invalid or repeated listener %q", kind)
		}
		seen[kind] = true
	}
	probe := s.Readiness
	if !seen[probe.Listener] {
		return errors.New("readiness must use a declared listener")
	}
	switch probe.Probe {
	case ProbeTCP:
		if probe.Path != "" {
			return errors.New("a TCP readiness probe has no HTTP path")
		}
	case ProbeHTTP:
		if probe.Listener != HTTPListener || !strings.HasPrefix(probe.Path, "/") ||
			strings.HasPrefix(probe.Path, "//") || strings.ContainsAny(probe.Path, "\x00\r\n") {
			return errors.New("HTTP readiness requires a path on the service's HTTP listener")
		}
	default:
		return fmt.Errorf("unknown readiness probe %q", probe.Probe)
	}
	return nil
}

// validateBindings checks the value graph using only resources the scenario owns.
// Containers start before services and cannot depend on their addresses or files.
func (s LaunchSetup) validateBindings(args []LaunchValue, env map[string]LaunchValue, service bool) error {
	for i, value := range args {
		for _, part := range value {
			if part.DevelopmentEnv != "" {
				return fmt.Errorf("argument %d: development values belong in the child environment", i+1)
			}
		}
		if err := s.validateValue(value, service); err != nil {
			return fmt.Errorf("argument %d: %w", i+1, err)
		}
	}
	for name, value := range env {
		if !launchEnvName.MatchString(name) || name == "HOME" || name == "TMPDIR" || strings.HasPrefix(name, "HIGHBAY_") {
			return fmt.Errorf("invalid or reserved environment binding %q", name)
		}
		if err := s.validateValue(value, service); err != nil {
			return fmt.Errorf("environment binding %q: %w", name, err)
		}
	}
	return nil
}

// validateValue requires every argument or environment value to have at least
// one part and every part to have one source.
func (s LaunchSetup) validateValue(value LaunchValue, service bool) error {
	if len(value) == 0 {
		return errors.New("value must have at least one part")
	}
	for _, part := range value {
		if err := s.validatePart(part, service); err != nil {
			return err
		}
	}
	return nil
}

// validatePart checks one of the four sources of text a child can receive.
func (s LaunchSetup) validatePart(part LaunchPart, service bool) error {
	var sources int
	if part.Literal != nil {
		sources++
		if strings.ContainsRune(*part.Literal, 0) {
			return errors.New("literal must not contain NUL")
		}
	}
	if part.Endpoint != nil {
		sources++
		if !service || !s.validEndpoint(*part.Endpoint) {
			return errors.New("value names an unavailable endpoint")
		}
	}
	if part.ProjectFile != "" {
		sources++
		if !service || !fs.ValidPath(part.ProjectFile) || part.ProjectFile == "." || strings.ContainsRune(part.ProjectFile, '\\') {
			return errors.New("value must name a file inside the candidate module")
		}
	}
	if part.DevelopmentEnv != "" {
		sources++
		if !launchEnvName.MatchString(part.DevelopmentEnv) || strings.HasPrefix(part.DevelopmentEnv, "HIGHBAY_") {
			return errors.New("value must name a local development variable")
		}
	}
	if sources != 1 {
		return errors.New("value part must have exactly one source")
	}
	return nil
}

// validEndpoint admits one declared service listener or one dependency port.
func (s LaunchSetup) validEndpoint(ref LaunchEndpoint) bool {
	if ref.Format != EndpointAddress && ref.Format != EndpointHost && ref.Format != EndpointPort {
		return false
	}
	if ref.Service != "" {
		return ref.Dependency == "" && slices.Contains(s.Services[ref.Service].Listeners, ref.Listener)
	}
	_, exists := s.Dependencies[ref.Dependency]
	return exists && ref.Listener == ""
}

// pinnedImage requires a nonempty image name and an exact content digest.
func pinnedImage(ref string) bool {
	name, digest, ok := strings.Cut(ref, "@sha256:")
	if !ok || name == "" || strings.ContainsAny(name, " @\r\n\t\x00") ||
		strings.HasPrefix(name, "-") || len(digest) != 64 || digest != strings.ToLower(digest) {
		return false
	}
	_, err := hex.DecodeString(digest)
	return err == nil
}
