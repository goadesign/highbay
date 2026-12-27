// This file refuses changes from a browser page that predates the serving
// build, while letting the person keep reading and recover unsent work.
package controlplane

import (
	"errors"
	"net/http"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhighbayhttp "github.com/goadesign/highbay/gen/http/highbay/server"
	"go.opentelemetry.io/otel"
	"goa.design/goa/v3/codegen"
	goahttp "goa.design/goa/v3/http"
)

// browserChangeMounts wraps only generated HTTP handlers that can change
// something for the browser caller. The generated MCP mounts are separate.
type browserChangeMounts struct {
	goahttp.Muxer
	routes []*genhighbayhttp.MountPoint
}

const (
	// BrowserBuildHeader identifies the exact script loaded by the page.
	BrowserBuildHeader = "Highbay-UI-Build"
	// browserBuildChanged names a refusal before the request was decoded.
	browserBuildChanged = "ui_build_changed"
)

// browserReadPosts lists the operations whose structured POST input selects
// evidence for display or download. The same names go into the served page
// so its transport can still read them after it sees a different build.
var browserReadPosts = []string{
	"preview_architecture",
	"diff",
	"read_check_output",
	"get_studio_source_index",
	"export_agreed_design_view",
}

// RequireBrowserPageBuild protects a generated change handler after the
// caller has authenticated. The caller's existing role grants access. The
// page digest only establishes whether this server understands its requests.
func RequireBrowserPageBuild(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, _ := PrincipalFromContext(r.Context())
		builds := r.Header.Values(BrowserBuildHeader)
		if principal.Kind != CallerUser || len(builds) == 1 && builds[0] == ViewsPageScriptSHA256 {
			next.ServeHTTP(w, r)
			return
		}
		refusal := genhighbay.MakeConflict(errors.New(
			"Reload this page before sending changes. Copy unsaved text and keep any files to attach again.",
		))
		refusal.Name = browserBuildChanged
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusConflict)
		if err := goahttp.ResponseEncoder(r.Context(), w).Encode(goahttp.NewErrorResponse(r.Context(), refusal)); err != nil {
			otel.Handle(err)
		}
	})
}

// Handle uses the generated mount's operation name at registration. Requests
// take the existing router's dispatch, without a second route lookup.
func (m browserChangeMounts) Handle(verb, pattern string, handler http.HandlerFunc) {
	if verb != http.MethodGet && verb != http.MethodHead {
		index := slices.IndexFunc(m.routes, func(route *genhighbayhttp.MountPoint) bool {
			return route.Verb == verb && route.Pattern == pattern
		})
		if index < 0 {
			panic("highbay: generated handler missing its mount for " + verb + " " + pattern)
		}
		goMethod := m.routes[index].Method
		method := slices.IndexFunc(genhighbay.MethodNames[:], func(name string) bool {
			return codegen.Goify(name, true) == goMethod
		})
		if method < 0 {
			panic("highbay: generated mount names unknown operation " + goMethod)
		}
		operation := genhighbay.MethodNames[method]
		if OperationAllowed(CallerUser, operation) && !slices.Contains(browserReadPosts, operation) {
			handler = RequireBrowserPageBuild(handler).ServeHTTP
		}
	}
	m.Muxer.Handle(verb, pattern, handler)
}
