// These tests exercise the directory and command links used for an adopted
// service without starting the application.
package designeval

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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

	packages, err := ReadProjectPackages(t.Context(), root)
	require.NoError(t, err)
	assert.Equal(t, []servicePackageLink{{
		Implementation: "services/orders-api",
		Commands:       []string{"services/orders-api/cmd/run"},
	}}, servicePackageLinks(packages, "example.com/adopted/gen/orders_api"))
}

func TestServicePackageLinksReportsAmbiguityAndAbsentCommands(t *testing.T) {
	const contract = "example.com/adopted/gen/orders"
	packages := []ProjectPackage{
		{Path: "example.com/adopted/other", Directory: "other", Imports: []string{contract}},
		{Path: "example.com/adopted/orders", Directory: "orders", Imports: []string{contract}},
		{Directory: "cmd/worker", Name: "main", Imports: []string{contract, "example.com/adopted/orders"}},
		{Directory: "cmd/server", Name: "main", Imports: []string{contract, "example.com/adopted/orders"}},
	}
	links := servicePackageLinks(packages, contract)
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
