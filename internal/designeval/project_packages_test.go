// These tests exercise the directory and command links used for an adopted
// service without starting the application.
package designeval

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/goadesign/highbay/internal/importguard"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestResolveProjectServiceLocationsDoesNotReplaceAPublishedCommand proves
// that a prior Agreement cannot authorize regenerating a published service
// once the package graph and command digests no longer establish ownership.
func TestResolveProjectServiceLocationsDoesNotReplaceAPublishedCommand(t *testing.T) {
	const service = "orders"
	contracts := map[string]string{service: "example.com/adopted/gen/orders"}
	locations, issues := ResolveProjectServiceLocations(contracts, ProjectServiceLayout{
		Published: map[string]bool{service: true},
		Agreed:    map[string]importguard.ServiceLocation{service: importguard.HighbayServiceLocation(service)},
	})
	assert.Empty(t, locations)
	assert.ErrorIs(t, issues[service], ErrServiceImplementationMissing)
}

func TestReadProjectPackagesLinksExistingCommand(t *testing.T) {
	root := t.TempDir()
	for name, content := range map[string]string{
		"go.mod": "module example.com/adopted\n\ngo 1.27.3\n",
		"gen/orders_api/service.go": `package ordersapi
type Service interface { Ready() bool }`,
		"gen/http/orders_api/server/server.go": `package server
import "example.com/adopted/gen/orders_api"
type Handler struct{ Service ordersapi.Service }`,
		"services/orders-api/service.go": `package ordersapi
import "example.com/adopted/gen/orders_api"
type App struct{}
func (App) Ready() bool { return true }
var _ ordersapi.Service = App{}`,
		"services/orders-api/cmd/run/main.go": `package main
import (
	"example.com/adopted/gen/http/orders_api/server"
	contracts "example.com/adopted/gen/orders_api"
	"example.com/adopted/services/orders-api"
)
func main() {
	var app contracts.Service = ordersapi.App{}
	_ = server.Handler{Service: app}
}`,
		"services/orders-api/cmd/migrate/main.go": `package main
import "example.com/adopted/services/orders-api"
func main() { _ = ordersapi.App{} }`,
	} {
		path := filepath.Join(root, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}

	cwd, err := os.Getwd()
	require.NoError(t, err)
	relativeRoot, err := filepath.Rel(cwd, root)
	require.NoError(t, err)
	packages, err := ReadProjectPackages(t.Context(), relativeRoot)
	require.NoError(t, err)
	assert.Equal(t, []servicePackageLink{{
		Implementation: "services/orders-api",
		Commands:       []string{"services/orders-api/cmd/run"},
	}}, servicePackageLinks(packages, "orders", "example.com/adopted/gen/orders_api", ""))
}

func TestServicePackageLinksReportsAmbiguityAndAbsentCommands(t *testing.T) {
	const contract = "example.com/adopted/gen/orders"
	packages := []ProjectPackage{
		{Path: "example.com/adopted/other", Directory: "other", Imports: []string{contract}},
		{Path: "example.com/adopted/orders", Directory: "orders", Imports: []string{contract}},
		{Directory: "cmd/worker", Name: "main", Imports: []string{contract, "example.com/adopted/orders"}},
		{Directory: "cmd/server", Name: "main", Imports: []string{contract, "example.com/adopted/orders"}},
	}
	links := servicePackageLinks(packages, "orders", contract, "")
	assert.Equal(t, []servicePackageLink{
		{Implementation: "orders", Commands: []string{"cmd/server", "cmd/worker"}},
		{Implementation: "other", Commands: []string{}},
	}, links)
	_, err := adoptedServiceLocation("orders", links)
	assert.ErrorContains(t, err, "which command starts service \"orders\"")
	assert.ErrorContains(t, err, "cmd/server uses orders, cmd/worker uses orders")
	location, err := adoptedServiceLocation("other", links[1:])
	require.NoError(t, err)
	assert.Equal(t, "other", location.Implementation)
	assert.Empty(t, location.Command)
}

// TestServicePackageLinksFindsTheHealthOnlyStarter proves that only the
// starter command's actual listener and implementation imports are enough
// when it has no Goa endpoint imports.
func TestServicePackageLinksFindsTheHealthOnlyStarter(t *testing.T) {
	const (
		dir      = "services/orders"
		command  = dir + "/cmd/orders"
		app      = "example.com/adopted/" + dir
		listener = "github.com/goadesign/highbay/verify/service"
	)
	for _, test := range []struct {
		name    string
		command string
		imports []string
		linked  bool
	}{
		{name: "starter", command: command, imports: []string{app, listener}, linked: true},
		{name: "another command", command: dir + "/cmd/debug", imports: []string{app, listener}},
		{name: "no listener import", command: command, imports: []string{app}},
		{name: "no implementation import", command: command, imports: []string{listener}},
	} {
		t.Run(test.name, func(t *testing.T) {
			packages := []ProjectPackage{
				{Path: app, Directory: dir, Name: "orders"},
				{Directory: test.command, Name: "main", Imports: test.imports},
			}
			links := servicePackageLinks(packages, "orders", "example.com/adopted/gen/orders", "")
			if !test.linked {
				assert.Empty(t, links)
				return
			}
			assert.Equal(t, []servicePackageLink{{Implementation: dir, Commands: []string{command}}}, links)
		})
	}
}

// TestResolveProjectServiceLocationsRejectsUnassignableLayout checks the
// same ownership boundary that the generated inventory enforces for Build.
func TestResolveProjectServiceLocationsRejectsUnassignableLayout(t *testing.T) {
	const orders = "example.com/adopted/gen/orders"
	const shipping = "example.com/adopted/gen/shipping"
	t.Run("module root implementation", func(t *testing.T) {
		locations, issues := ResolveProjectServiceLocations(map[string]string{"orders": orders}, ProjectServiceLayout{
			Packages: []ProjectPackage{
				{Path: "example.com/adopted", Directory: ".", Name: "orders", Imports: []string{orders}},
			},
		})
		assert.Empty(t, locations)
		assert.ErrorContains(t, issues["orders"], "module root")
	})
	t.Run("shared command", func(t *testing.T) {
		contracts := map[string]string{"orders": orders, "shipping": shipping}
		locations, issues := ResolveProjectServiceLocations(contracts, ProjectServiceLayout{
			Packages: []ProjectPackage{
				{Path: "example.com/adopted/orders", Directory: "orders", Name: "orders", Imports: []string{orders}},
				{Path: "example.com/adopted/shipping", Directory: "shipping", Name: "shipping", Imports: []string{shipping}},
				{Directory: "cmd/run", Name: "main", Imports: []string{
					orders, shipping, "example.com/adopted/orders", "example.com/adopted/shipping",
				}},
			},
		})
		assert.Empty(t, locations)
		assert.ErrorContains(t, issues["orders"], "share command package cmd/run")
		assert.ErrorContains(t, issues["shipping"], "share command package cmd/run")
	})
}
