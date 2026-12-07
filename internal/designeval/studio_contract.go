// This file reads Goa declarations in the project evaluator before generation
// adds synthetic transport services. It is also compiled into the evaluator.
package designeval

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"

	goaexpr "goa.design/goa/v3/expr"
	"goa.design/goa/v3/http/codegen/openapi"
)

type (
	// studioContract records named declarations once per service, including recursive types.
	studioContract struct {
		named map[string]*studioNamedValue
		err   error
	}

	// These records match the Go fields in the generated Studio response. Across
	// the evaluator process boundary the target project needs only its Goa module.
	studioValueShape struct {
		Type                 string
		TypeKey, Description *string
		Fields               []studioValueField
		Item, Key, Value     *studioValueShape
		NonNullableItems     *bool
		Union                *studioValueUnion
		Validation           *studioValueRules
		DefaultJSON          *string
		Examples             []studioValueExample
	}
	studioValueField struct {
		Name     string
		Required bool
		Number   *int
		Value    *studioValueShape
	}
	studioValueUnion struct {
		TypeField, ValueField *string
		Flatten, Untagged     bool
	}
	studioValueRules struct {
		EnumJSON, RequiredFields           []string
		Format, Pattern                    *string
		Minimum, Maximum                   *float64
		ExclusiveMinimum, ExclusiveMaximum *float64
		MinLength, MaxLength               *int
	}
	studioValueExample struct {
		Summary, Description *string
		ValueJSON            string
	}
	studioNamedValue struct {
		TypeKey, Name string
		MediaType     *string
		Value         *studioValueShape
	}
	studioErrorValue struct {
		Name        string
		Description *string
		Value       *studioValueShape
	}
	studioAccess struct {
		Schemes []studioScheme
		Scopes  []string
	}
	studioScheme struct {
		Name, Location, WireName *string
		Kind                     string
	}
	studioWire struct {
		Routes                        []studioRoute
		RequestFields                 []studioWireField
		Request, StreamRequest        *studioValueShape
		BodyAttribute                 *string
		QueryMapAttribute             *string
		RequestEncoding               *string
		Responses                     []studioWireResponse
		ProtocolMethod                *string
		ResourceURI, ResourceMimeType *string
	}
	studioRoute struct {
		Verb, Path string
	}
	studioWireField struct {
		Location, Attribute, WireName string
		Required                      bool
		Value                         *studioValueShape
	}
	studioWireResponse struct {
		Code                     *int
		ErrorName, Description   *string
		ContentType, Attribute   *string
		WhenAttribute, WhenValue *string
		Fields                   []studioWireField
		Body                     *studioValueShape
	}
)

// types returns named declarations in stable order for the owning service.
func (c *studioContract) types() []*studioNamedValue {
	out := make([]*studioNamedValue, 0, len(c.named))
	for _, key := range slices.Sorted(maps.Keys(c.named)) {
		out = append(out, c.named[key])
	}
	return out
}

// value preserves declaration constraints at every level, including the use
// of a named type and the constraints on each collection member.
func (c *studioContract) value(a *goaexpr.AttributeExpr) *studioValueShape {
	if a == nil || a.Type == nil || a.Type == goaexpr.Empty {
		return nil
	}
	out := &studioValueShape{Type: a.Type.Name(), Description: studioText(a.Description)}
	out.Validation = c.validation(a)
	if a.DefaultValue != nil {
		value := c.literal(a.DefaultValue)
		out.DefaultJSON = &value
	}
	for _, example := range a.AuthoredAttribute().UserExamples {
		out.Examples = append(out.Examples, studioValueExample{
			Summary: studioText(example.Summary), Description: studioText(example.Description),
			ValueJSON: c.literal(example.Value),
		})
	}
	switch typ := a.Type.(type) {
	case goaexpr.UserType:
		out.Type, out.TypeKey = "named", c.typeReference(typ)
	case *goaexpr.Object:
		for _, field := range *typ {
			out.Fields = append(out.Fields, c.field(field, a.IsRequired(field.Name)))
		}
	case *goaexpr.Array:
		out.Item = c.value(typ.ElemType)
		nonNullable := typ.NonNullableElems
		out.NonNullableItems = &nonNullable
	case *goaexpr.Map:
		out.Key, out.Value = c.value(typ.KeyType), c.value(typ.ElemType)
	case *goaexpr.Union:
		out.Type = "union"
		out.Union = &studioValueUnion{Flatten: typ.Flatten, Untagged: typ.Untagged}
		if !typ.Untagged {
			out.Union.TypeField = studioText(typ.GetTypeKey())
			if !typ.Flatten {
				out.Union.ValueField = studioText(typ.GetValueKey())
			}
		}
		for _, branch := range typ.Values {
			out.Fields = append(out.Fields, c.field(branch, false))
		}
	}
	return out
}

// typeReference records a named value before reading its children so recursive
// fields can refer to the same declaration.
func (c *studioContract) typeReference(typ goaexpr.UserType) *string {
	key := typ.ID()
	if _, found := c.named[key]; !found {
		record := &studioNamedValue{TypeKey: key, Name: typ.Name()}
		c.named[key] = record
		if rt, ok := typ.(*goaexpr.ResultTypeExpr); ok {
			record.MediaType = studioText(rt.Identifier)
		}
		record.Value = c.value(typ.Attribute())
	}
	return &key
}

// field keeps object presence separate from field-level validation.
func (c *studioContract) field(field *goaexpr.NamedAttributeExpr, required bool) studioValueField {
	out := studioValueField{
		Name: field.Name, Required: required, Value: c.value(field.Attribute),
	}
	if number, ok := field.Attribute.FieldTag(); ok {
		tag, err := strconv.Atoi(number)
		if err != nil {
			c.err = fmt.Errorf("read protobuf field number for %q: %w", field.Name, err)
		}
		out.Number = &tag
	}
	return out
}

// validation retains the exact numeric bounds and enum literals of this value.
func (c *studioContract) validation(a *goaexpr.AttributeExpr) *studioValueRules {
	v := a.Validation
	if v == nil {
		return nil
	}
	out := studioValueRules{
		Format: studioText(string(v.Format)), Pattern: studioText(v.Pattern),
		Minimum: v.Minimum, Maximum: v.Maximum,
		ExclusiveMinimum: v.ExclusiveMinimum, ExclusiveMaximum: v.ExclusiveMaximum,
		MinLength: v.MinLength, MaxLength: v.MaxLength,
	}
	for _, val := range v.Values {
		out.EnumJSON = append(out.EnumJSON, c.literal(val))
	}
	if _, named := a.Type.(goaexpr.UserType); named {
		out.RequiredFields = slices.Clone(v.Required)
	}
	if out.Format == nil && out.Pattern == nil && out.Minimum == nil && out.Maximum == nil &&
		out.ExclusiveMinimum == nil && out.ExclusiveMaximum == nil && out.MinLength == nil &&
		out.MaxLength == nil && len(out.EnumJSON) == 0 && len(out.RequiredFields) == 0 {
		return nil
	}
	return &out
}

// literal encodes a declared value without generating an example or choosing
// a view that would hide attributes.
func (c *studioContract) literal(value any) string {
	encoded, err := json.Marshal(openapi.ToStringMap(value))
	if err != nil {
		c.err = fmt.Errorf("encode authored Goa value: %w", err)
	}
	return string(encoded)
}

// httpWire reads the route and body mapping Goa has selected for an endpoint.
func (c *studioContract) httpWire(endpoint *goaexpr.HTTPEndpointExpr) *studioWire {
	wire := &studioWire{
		RequestFields: []studioWireField{}, Responses: []studioWireResponse{},
		Request: c.value(endpoint.Body), StreamRequest: c.value(endpoint.StreamingBody),
		QueryMapAttribute: endpoint.MapQueryParams,
	}
	for _, route := range endpoint.Routes {
		for _, fullPath := range route.FullPaths() {
			wire.Routes = append(wire.Routes, studioRoute{Verb: route.Method, Path: fullPath})
		}
	}
	wire.RequestFields = c.mappedFields(wire.RequestFields, "path", endpoint.PathParams())
	wire.RequestFields = c.mappedFields(wire.RequestFields, "query", endpoint.QueryParams())
	wire.RequestFields = c.mappedFields(wire.RequestFields, "header", endpoint.Headers)
	wire.RequestFields = c.mappedFields(wire.RequestFields, "cookie", endpoint.Cookies)
	wire.BodyAttribute = studioBodyAttribute(endpoint.Body)
	switch {
	case endpoint.SkipRequestBodyEncodeDecode:
		wire.RequestEncoding = studioText("raw")
	case endpoint.MultipartRequest:
		wire.RequestEncoding = studioText("multipart/form-data")
	case endpoint.FormRequest:
		wire.RequestEncoding = studioText("application/x-www-form-urlencoded")
	}
	for _, response := range endpoint.Responses {
		wire.Responses = append(wire.Responses, c.httpResponse(response, ""))
	}
	for _, declared := range endpoint.HTTPErrors {
		wire.Responses = append(wire.Responses, c.httpResponse(declared.Response, declared.Name))
	}
	return wire
}

// grpcWire reads the initial message, streamed request, and response metadata.
func (c *studioContract) grpcWire(endpoint *goaexpr.GRPCEndpointExpr) *studioWire {
	wire := &studioWire{
		RequestFields: c.mappedFields([]studioWireField{}, "metadata", endpoint.Metadata),
		Request:       c.value(endpoint.Request), StreamRequest: c.value(endpoint.StreamingRequest),
		Responses: []studioWireResponse{c.grpcResponse(endpoint.Response, "")},
	}
	for _, declared := range endpoint.GRPCErrors {
		wire.Responses = append(wire.Responses, c.grpcResponse(declared.Response, declared.Name))
	}
	return wire
}

// httpResponse carries the selected result or error body and its field mappings.
func (c *studioContract) httpResponse(response *goaexpr.HTTPResponseExpr, errorName string) studioWireResponse {
	out := studioWireResponse{
		Code: &response.StatusCode, ErrorName: studioText(errorName),
		Description: studioText(response.Description), ContentType: studioText(response.ContentType),
		Attribute: studioBodyAttribute(response.Body), Body: c.value(response.Body),
		Fields: c.mappedFields([]studioWireField{}, "header", response.Headers),
	}
	out.Fields = c.mappedFields(out.Fields, "cookie", response.Cookies)
	if response.Tag[0] != "" {
		out.WhenAttribute, out.WhenValue = &response.Tag[0], &response.Tag[1]
	}
	return out
}

// grpcResponse retains the status, message, and separate header and trailer metadata.
func (c *studioContract) grpcResponse(response *goaexpr.GRPCResponseExpr, errorName string) studioWireResponse {
	out := studioWireResponse{
		Code: &response.StatusCode, ErrorName: studioText(errorName),
		Description: studioText(response.Description), Body: c.value(response.Message),
		Fields: c.mappedFields([]studioWireField{}, "header", response.Headers),
	}
	out.Fields = c.mappedFields(out.Fields, "trailer", response.Trailers)
	return out
}

// mappedFields preserves the mapping even when the declared and wire names differ.
func (c *studioContract) mappedFields(
	fields []studioWireField, location string, attrs *goaexpr.MappedAttributeExpr,
) []studioWireField {
	if attrs == nil || attrs.IsEmpty() {
		return fields
	}
	for _, field := range *goaexpr.AsObject(attrs.Type) {
		fields = append(fields, studioWireField{
			Location: location, Attribute: field.Name, WireName: attrs.ElemName(field.Name),
			Required: attrs.IsRequired(field.Name), Value: c.value(field.Attribute),
		})
	}
	return fields
}

// studioBodyAttribute returns the field Goa used as the whole body, if it selected one.
func studioBodyAttribute(body *goaexpr.AttributeExpr) *string {
	if body == nil {
		return nil
	}
	if name, ok := body.Meta.Last("origin:attribute"); ok {
		return &name
	}
	return nil
}

// studioAccessRequirements records the method's declared alternatives, preserving
// transport-assigned credential locations when the endpoint supplies them.
func studioAccessRequirements(requirements []*goaexpr.SecurityExpr) []studioAccess {
	out := make([]studioAccess, 0, len(requirements))
	for _, requirement := range requirements {
		item := studioAccess{
			Scopes:  append([]string{}, requirement.Scopes...),
			Schemes: make([]studioScheme, 0, len(requirement.Schemes)),
		}
		for _, scheme := range requirement.Schemes {
			item.Schemes = append(item.Schemes, studioScheme{
				Name: studioText(scheme.SchemeName), Kind: scheme.Kind.String(),
				Location: studioText(scheme.In), WireName: studioText(scheme.Name),
			})
		}
		out = append(out, item)
	}
	return out
}

// studioText omits an optional description when the declaration gives no text.
func studioText(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}
