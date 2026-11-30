// This file checks the HTTP endpoints a C4 relationship can call through its
// generated client. Studio evaluation and code generation use the same check.
package designeval

import "goa.design/goa/v3/expr"

// c4HTTPClientBlocker explains why the typed C4 wrapper cannot call an
// endpoint. An empty result admits conventional HTTP requests and SSE.
func c4HTTPClientBlocker(endpoint *expr.HTTPEndpointExpr) string {
	switch {
	case endpoint.MultipartRequest:
		return "uses a multipart request that requires a caller-supplied encoder"
	case endpoint.SkipRequestBodyEncodeDecode:
		return "uses a raw request body that requires a caller-supplied reader"
	case endpoint.SkipResponseBodyEncodeDecode:
		return "uses a raw response body that the typed client cannot decode"
	case endpoint.MethodExpr.IsStreaming() && !endpoint.UsesSSE():
		return "streams without Server-Sent Events. Use SSE for server streaming or gRPC"
	default:
		return ""
	}
}
