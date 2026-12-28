// This file declares the service package facts shared by generation and evaluation.
package importguard

// ServicePackageOwnership names the generated packages and dedicated clients
// a service owns. The Goa plan supplies these facts independently of the
// directories where the application implements and runs the service.
type ServicePackageOwnership struct {
	// ServicePackage is the service-owned generation root, such as gen/intake.
	ServicePackage string `json:"service_package"`
	// Generated contains exact shared-type packages used by the service.
	Generated []string `json:"generated"`
	// Clients lists package names in the implementation's clients directory.
	Clients []string `json:"clients"`
	// ExternalClients identifies the clients with builder-owned interfaces.
	ExternalClients []string `json:"external_clients,omitempty"`
}
