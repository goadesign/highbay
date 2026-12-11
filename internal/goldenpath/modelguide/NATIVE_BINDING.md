## Bind each Goa service

Keep the C4 model with the authored design under `diagram/`. Write it in Go
with `goa.design/model/dsl`. Start with the people who use the system, the
services and data it owns, and the outside systems it needs.

Register the model with a blank import in the root `design` package. For
example, add `_ "example.com/catalog/diagram/model"` to its imports. Use the
module path from `go.mod` and the actual model package path.

Import the package that declares the Goa service. Within its software system,
pass the exported service definition directly to `Container`. Bind each
service to one container. Keep its `Key` stable when you change its display
name or description. The container takes its description from the service and
uses Go and Goa as its technology. Highbay uses the key to generate and wire
the service.

```go
package model

import (
    service "example.com/catalog/services/catalog/design"
    . "goa.design/model/dsl"
)

var _ = Design("Catalog", "Makes products available for lookup.", func() {
    system := SoftwareSystem("Catalog", "Owns the product inventory.", func() {
        Key("catalog_system")
        Container(service.Definition, "Product lookup", func() {
            Key("catalog")
        })
    })
    Person("Catalog reader", "Uses the catalog to find product details.", func() {
        Key("catalog_reader")
        Uses(system, "Looks up product details", "HTTPS")
    })
    Views(func() {
        SystemContextView(system, "context", "People and outside systems that use the catalog.", func() {
            AddAll()
        })
        ContainerView(system, "services", "The catalog's services and their connections.", func() {
            AddAll()
        })
    })
})
```

### Describe the connections

- Use `Person` for a user role and `SoftwareSystem` with `External()` for
  a system somebody else operates. Put owned services, stores, and streams
  inside their system. Give each owned element a responsibility and technology.
- Write `Uses` on the caller. Label the relationship with what the caller
  asks the destination to do. For a call to a Goa service, use
  `Transport("http")`, `Transport("grpc")`, or `Transport("mcp")`, and
  `Calls(...)` with the exact operation names in that service's design.
- Use the declared Pulse streams and jobs for asynchronous relationships.
  Use `Prop("clientPackage", "<name>")` when the caller needs a specific
  package name for an external client.
- Tag stores with `Tag("State store")`, streams with `Tag("Event stream")`,
  and asynchronous relationships with `Tag("Async")`.
