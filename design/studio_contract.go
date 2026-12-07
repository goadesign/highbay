// This file defines the evaluated method declarations and wire mappings shown in Studio.
package design

import . "goa.design/goa/v3/dsl"

// StudioContractValue describes the shape and constraints of one declared value.
var StudioContractValue = Type("StudioContractValue", func() {
	Description("An evaluated value with its own validation, default, and examples. A named value refers to one definition in the service's types.")
	// Real examples come from the inspected design. Synthesizing them here
	// expands the recursive contract shape inside every snapshot schema.
	Meta("openapi:example", "false")
	Attribute("type", String, "Goa type name, or named for a type reference.", func() { MinLength(1) })
	Attribute("type_key", String, "Key of the named definition in the service's types.")
	Attribute("description", String, "Description of this use of the value.")
	Attribute("fields", ArrayOf(StudioContractField), "Object fields or union alternatives in declaration order.")
	Attribute("item", "StudioContractValue", "Shape and validation of each array item.")
	Attribute("key", "StudioContractValue", "Shape and validation of each map key.")
	Attribute("value", "StudioContractValue", "Shape and validation of each map value.")
	Attribute("non_nullable_items", Boolean, "Whether the declaration rules out null array items.")
	Attribute("union", StudioContractUnion, "How the declaration identifies a union alternative.")
	Attribute("validation", StudioContractValidation, "Validation declared on this value.")
	Attribute("default_json", String, "The declared default encoded as JSON, including zero or false when declared.")
	Attribute("examples", ArrayOf(StudioContractExample), "Examples attached to this value by the design.")
	Required("type")
})

// StudioContractField records an object field or union alternative.
var StudioContractField = Type("StudioContractField", func() {
	Description("A field or alternative with its own shape. Required describes the presence of an object field.")
	Attribute("name", String, "Evaluated field or alternative name.", func() { MinLength(1) })
	Attribute("required", Boolean, "Whether the enclosing object requires this field.")
	Attribute("number", Int, "Protobuf field number when the declaration assigns one.")
	Attribute("value", "StudioContractValue", "Evaluated field or alternative value.")
	Required("name", "required", "value")
})

// StudioContractUnion describes the union's declared JSON representation.
var StudioContractUnion = Type("StudioContractUnion", func() {
	Description("The declared discriminator and envelope of a Goa union.")
	Attribute("type_field", String, "Name of the discriminator field when used.")
	Attribute("value_field", String, "Name of the value field when used.")
	Attribute("flatten", Boolean, "Whether the discriminator is written beside the selected value's fields.")
	Attribute("untagged", Boolean, "Whether the selected value is written without a discriminator.")
	Required("flatten", "untagged")
})

// StudioContractValidation describes constraints that apply to one value.
var StudioContractValidation = Type("StudioContractValidation", func() {
	Description("The evaluated Goa constraints on one value. Length constrains the string, byte sequence, or collection itself.")
	Attribute("enum_json", ArrayOf(String), "Allowed values encoded as JSON.")
	Attribute("format", String, "Goa format name.")
	Attribute("pattern", String, "Required regular expression.")
	Attribute("minimum", Float64, "Inclusive lower bound.")
	Attribute("maximum", Float64, "Inclusive upper bound.")
	Attribute("exclusive_minimum", Float64, "Exclusive lower bound.")
	Attribute("exclusive_maximum", Float64, "Exclusive upper bound.")
	Attribute("min_length", Int, "Minimum length.")
	Attribute("max_length", Int, "Maximum length.")
	Attribute("required_fields", ArrayOf(String), "Required fields on this use of a named object.")
})

// StudioContractExample records one example attached to the declaration it illustrates.
var StudioContractExample = Type("StudioContractExample", func() {
	Description("An example the author attached to the enclosing value.")
	Attribute("summary", String, "Example caption.")
	Attribute("description", String, "What the example demonstrates.")
	Attribute("value_json", String, "Example value encoded as JSON.")
	Required("value_json")
})

// StudioContractType defines a type used by a method or wire value in a service.
var StudioContractType = Type("StudioContractType", func() {
	Description("An evaluated Goa named type. Recursive fields refer to this key.")
	Attribute("type_key", String, "Key used by named values in this service.", func() { MinLength(1) })
	Attribute("name", String, "Declared Goa type name.", func() { MinLength(1) })
	Attribute("media_type", String, "Media type identifier of a Goa result type.")
	Attribute("value", StudioContractValue, "Shape, validations, and examples of the type.")
	Required("type_key", "name", "value")
})

// StudioPulsePayload identifies the payload type of a topic or worker job.
var StudioPulsePayload = Type("StudioPulsePayload", func() {
	Description("The Goa type declared for a Pulse event or worker job and its definition key when the draft resolves it.")
	Attribute("type_name", String, "Goa type name given by the Pulse declaration.", func() { MinLength(1) })
	Attribute("type_key", String, "Named type definition in the stream or worker pool's types.")
	Attribute("description", String, "When the event is published or what the worker does.")
	Required("type_name")
})

// StudioMethodCaller links a transport exposure to a declared C4 caller.
var StudioMethodCaller = Type("StudioMethodCaller", func() {
	Description("A caller and the Model relationship whose Calls declaration selects this exposure.")
	Attribute("caller_key", String, "Model key of the caller.", func() { MinLength(1) })
	Attribute("service_key", String, "Goa service key when the caller is bound to a service.")
	Attribute("relationship_key", String, "Model relationship key for the declared call.", func() { MinLength(1) })
	Required("caller_key", "relationship_key")
})

// StudioContractError records the declaration of an error returned by the method.
var StudioContractError = Type("StudioContractError", func() {
	Description("An error declared by the Goa design. The method's wire responses describe how its transport returns it.")
	Attribute("name", String, "Declared error name.", func() { MinLength(1) })
	Attribute("description", String, "Condition that causes the service to return the error.")
	Attribute("value", StudioContractValue, "Shape of the error payload.")
	Required("name", "value")
})

// StudioContractAccess records one valid combination of authentication schemes.
var StudioContractAccess = Type("StudioContractAccess", func() {
	Description("One alternative declared to satisfy the method's security requirements. All schemes in this alternative apply together.")
	Attribute("schemes", ArrayOf(StudioContractScheme), "Authentication schemes required together.")
	Attribute("scopes", ArrayOf(String), "Scopes required by the design for this alternative.")
	Required("schemes", "scopes")
})

// StudioContractScheme records a scheme and its mapping for this exposure.
var StudioContractScheme = Type("StudioContractScheme", func() {
	Description("A named authentication scheme and its wire location when assigned by the transport.")
	Attribute("name", String, "Declared scheme name.")
	Attribute("kind", String, "Goa scheme kind.", func() { MinLength(1) })
	Attribute("location", String, "Location of the credential on the wire.")
	Attribute("wire_name", String, "Credential field name at that location.")
	Required("kind")
})

// StudioMethodWire records the transport-specific mappings of a method exposure.
var StudioMethodWire = Type("StudioMethodWire", func() {
	Description("Evaluated transport mappings for one method exposure. Request fields and responses describe values at the wire boundary.")
	Attribute("routes", ArrayOf(StudioMethodRoute), "HTTP routes, including inherited path prefixes.")
	Attribute("request_fields", ArrayOf(StudioWireField), "Path, query, cookie, header, or metadata mappings.")
	Attribute("request", StudioContractValue, "Body, params, or initial request message.")
	Attribute("stream_request", StudioContractValue, "Request item as encoded on the stream.")
	Attribute("body_attribute", String, "Payload field used as the whole request body.")
	Attribute("query_map_attribute", String, "Payload field receiving the query map, or the empty string for the entire payload.")
	Attribute("request_encoding", String, "Declared multipart, URL-encoded or raw request body.")
	Attribute("responses", ArrayOf(StudioWireResponse), "Success and declared error responses for this exposure.")
	Attribute("protocol_method", String, "MCP request method that selects the tool or resource.")
	Attribute("resource_uri", String, "Address of a declared MCP resource.")
	Attribute("resource_mime_type", String, "Media type of a declared MCP resource.")
	Required("request_fields", "responses")
})

// StudioMethodRoute identifies one HTTP route of an exposure.
var StudioMethodRoute = Type("StudioMethodRoute", func() {
	Description("An evaluated HTTP verb and complete path.")
	Attribute("verb", String, "HTTP verb.", func() { MinLength(1) })
	Attribute("path", String, "Full route with its declared parameter names.", func() { MinLength(1) })
	Required("verb", "path")
})

// StudioWireField records a named field outside a request or response body.
var StudioWireField = Type("StudioWireField", func() {
	Description("A declared mapping between a service attribute and its transport field.")
	Attribute("location", String, "Part of the message carrying the field.", func() {
		Enum("path", "query", "header", "cookie", "metadata", "trailer")
	})
	Attribute("attribute", String, "Name in the Goa payload, result or error.", func() { MinLength(1) })
	Attribute("wire_name", String, "Name transmitted by the client or server.", func() { MinLength(1) })
	Attribute("required", Boolean, "Whether this transport field must be present.")
	Attribute("value", StudioContractValue, "Evaluated field type and constraints.")
	Required("location", "attribute", "wire_name", "required", "value")
})

// StudioWireResponse records the evaluated transport response for one outcome.
var StudioWireResponse = Type("StudioWireResponse", func() {
	Description("A transport response with its status or error code and encoded fields.")
	Attribute("code", Int, "HTTP status, gRPC status, or JSON-RPC error code when assigned.")
	Attribute("error_name", String, "Declared Goa error returned by this response.")
	Attribute("description", String, "Condition or purpose of the response.")
	Attribute("content_type", String, "Declared response media type.")
	Attribute("attribute", String, "Result or error field used as the entire body.")
	Attribute("when_attribute", String, "Result field that selects this response.")
	Attribute("when_value", String, "Value of that field for which the response is selected.")
	Attribute("fields", ArrayOf(StudioWireField), "Mapped response headers, cookies, or trailers.")
	Attribute("body", StudioContractValue, "Response body or message shape.")
	Required("fields")
})
