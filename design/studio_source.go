// This file declares the read-only navigation facts for saved Goa design source.
package design

import . "goa.design/goa/v3/dsl"

// StudioSourceRevision identifies the exact saved design the person is reading.
var StudioSourceRevision = Type("StudioSourceRevision", func() {
	Description("A Change Card and the exact saved revision whose Go files the person opened.")
	Attribute("change_id", String, "Change Card that owns the saved Go files.", func() { MinLength(1) })
	Attribute("request_revision", String, "Exact saved revision displayed in the workspace.", func() { Pattern("^[0-9a-f]{64}$") })
	Required("change_id", "request_revision")
})

// StudioSourceSelection binds a source index to one saved design or project HEAD.
var StudioSourceSelection = Type("StudioSourceSelection", func() {
	Description("The source version a browser is reading before opening a definition.")
	OneOf("target", "Select one saved request revision or the current committed repository design.", func() {
		TypeName("StudioSourceTarget")
		Attribute("revision", StudioSourceRevision, "Read the exact saved revision of this Change Card.")
		Attribute("head_commit", String, "Read the repository HEAD already displayed in the workspace.", func() {
			Pattern("^[0-9a-f]{40}([0-9a-f]{24})?$")
		})
	})
	Required("target")
})

// GoSourceLocation locates a name in the original Go file, ignoring line directives.
var GoSourceLocation = Type("GoSourceLocation", func() {
	Description("A physical position in an authored Go file from the same design.")
	Attribute("file", String, "Repository-relative design file containing the position.", func() { MinLength(1) })
	Attribute("line", Int, "One-based physical line in the original source.", func() { Minimum(1) })
	Attribute("column", Int, "One-based UTF-8 byte column in the original source line.", func() { Minimum(1) })
	Required("file", "line", "column")
})

// GoSourceSymbol names a declaration that can be opened from the Go outline.
var GoSourceSymbol = Type("GoSourceSymbol", func() {
	Description("A package-level Go declaration or method that a person can open from the file outline.")
	Attribute("name", String, "Name of the declared Go identifier.", func() { MinLength(1) })
	Attribute("kind", String, "Kind of the declared Go identifier.", func() {
		Enum("variable", "constant", "type", "function", "method")
	})
	Attribute("definition", GoSourceLocation, "Position of the declared name.")
	Required("name", "kind", "definition")
})

// GoSourceReference links a resolved identifier to its declaration.
var GoSourceReference = Type("GoSourceReference", func() {
	Description("A Go identifier's source occurrence and its resolved declaration in the same design.")
	Attribute("use", GoSourceLocation, "Position of the referenced name.")
	Attribute("definition", GoSourceLocation, "Position of the declaration that name refers to.")
	Required("use", "definition")
})

// GoaMethodSource names an operation declared within a Goa service call.
var GoaMethodSource = Type("GoaMethodSource", func() {
	Description("A method name and the Go call that declares it inside a Goa service.")
	Attribute("name", String, "Method name declared by the Goa design.", func() { MinLength(1) })
	Attribute("definition", GoSourceLocation, "Position of the Method call.")
	Required("name", "definition")
})

// GoaServiceSource identifies a Goa service call and its methods.
var GoaServiceSource = Type("GoaServiceSource", func() {
	Description("A Goa service's declaration and the methods a person can open from its contract.")
	Attribute("name", String, "Service name declared by the Goa design.", func() { MinLength(1) })
	Attribute("definition", GoSourceLocation, "Position of the Service call.")
	Attribute("methods", ArrayOf(GoaMethodSource), "Method declarations within the service, in source order.")
	Required("name", "definition", "methods")
})

// GoaTypeSource identifies a string-keyed Goa Type or ResultType declaration.
var GoaTypeSource = Type("GoaTypeSource", func() {
	Description("A named Goa type or result type and its declaration in the authored design.")
	Attribute("name", String, "First argument of the Goa Type or ResultType call.", func() { MinLength(1) })
	Attribute("kind", String, "Goa DSL call that declared the name.", func() { Enum("type", "result_type") })
	Attribute("definition", GoSourceLocation, "Position of the Type or ResultType call.")
	Required("name", "kind", "definition")
})

// StudioSourceIndex links the pinned source files to their known declarations.
var StudioSourceIndex = Type("StudioSourceIndex", func() {
	Description("Read-only navigation facts for authored Go bytes in the addressed design.")
	Extend(StudioSourceSelection)
	Attribute("symbols", ArrayOf(GoSourceSymbol), "Outline of top-level Go declarations and methods in physical source order.")
	Attribute("references", ArrayOf(GoSourceReference), "Identifiers whose definitions are in the same design.")
	Attribute("services", ArrayOf(GoaServiceSource), "Goa service and method calls recognized in the design.")
	Attribute("types", ArrayOf(GoaTypeSource), "Goa named type and result declaration calls recognized in the design.")
	Required("symbols", "references", "services", "types")
})
