// This file scaffolds external clients once and generates mocks from their source.
package designeval

import (
	"errors"
	"fmt"
	"go/format"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/goadesign/highbay/internal/importguard"
	"goa.design/goa/v3/codegen"
)

// addExternalSources collects new author-owned clients and byte-for-byte mocks.
// It runs in the staged module. The publisher applies create-only semantics.
func (g *c4Generation) addExternalSources(sources map[string][]byte) error {
	for _, id := range slices.Sorted(maps.Keys(g.clients)) {
		client := g.clients[id]
		if client.Kind != "external" {
			continue
		}
		dir := path.Join("services", client.Caller, "clients", client.Package)
		name := path.Join(dir, "client.go")
		source, err := os.ReadFile(name)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			source, err = scaffoldExternalClient(client)
			if err != nil {
				return fmt.Errorf("scaffold external client %s: %w", id, err)
			}
			sources[name] = source
		case err != nil:
			return fmt.Errorf("read external client %s: %w", id, err)
		}
		mock, err := importguard.ExternalMock(source, path.Join(g.module, dir))
		if err != nil {
			return fmt.Errorf("generate external client %s mocks: %w", id, err)
		}
		sources[path.Join(dir, "mocks/mock_gen.go")] = mock
	}
	return nil
}

// scaffoldExternalClient gives the Builder the authored interface and
// implementation entry point. The C4 external relationship only names actions.
func scaffoldExternalClient(client *studioClient) ([]byte, error) {
	var out strings.Builder
	fmt.Fprintf(&out, "// Package %s connects this service to %s.\npackage %s\n\n", client.Package, client.Target, client.Package)
	operations := client.Actions["call"]
	if len(operations) > 0 {
		fmt.Fprintln(&out, "import (\n\"context\"\n\"errors\"\n)")
	}
	fmt.Fprintln(&out, "\n// Client lists the operations used by this service.\ntype Client interface {")
	for _, operation := range operations {
		fmt.Fprintf(&out, "%s(context.Context) error\n", codegen.Goify(operation, true))
	}
	fmt.Fprintln(&out, "}")
	fmt.Fprintln(&out, "\n// New binds the external address supplied by the composition root.\nfunc New(address string) Client { return &client{address:address} }")
	fmt.Fprintln(&out, "\ntype client struct { address string }")
	for _, operation := range operations {
		fmt.Fprintf(&out, "\nfunc (c *client) %s(context.Context) error {\n", codegen.Goify(operation, true))
		fmt.Fprintf(&out, "return errors.New(%q)\n}\n", "implement "+operation+" for "+client.Target)
	}
	return format.Source([]byte(out.String()))
}
