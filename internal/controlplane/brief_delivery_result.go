// This file projects a saved request's repository scope and delivery into the
// generated results the browser reads.
package controlplane

import (
	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// result projects the stored scope through the generated response type.
func (scope briefRepositoryScope) result() *genhighbay.RepositoryScope {
	result := &genhighbay.RepositoryScope{Commit: scope.Commit, Strategy: scope.Strategy}
	if scope.Service != nil {
		result.Service = *scope.Service
	}
	return result
}

// result includes the authorized scope with the owner's notification progress.
func (delivery *briefDelivery) result() *genhighbay.BriefDelivery {
	if delivery == nil {
		return nil
	}
	scope := delivery.briefRepositoryScope.result()
	return &genhighbay.BriefDelivery{
		Commit: scope.Commit, Service: scope.Service, Strategy: scope.Strategy, State: delivery.State,
		KeptServiceImports: delivery.KeptServiceImports, Planning: delivery.Planning,
	}
}

// deliveryResult is the request's repository delivery as the browser reads
// it: the delivery Highbay holds, or for a request the person only saved,
// its saved choices in state saved, which the request's page offers again.
func (brief briefRecord) deliveryResult() *genhighbay.BriefDelivery {
	if !brief.savedOnly() {
		return brief.Delivery.result()
	}
	scope := brief.OriginalSubmission.Scope.result()
	return &genhighbay.BriefDelivery{Commit: scope.Commit, Service: scope.Service, Strategy: scope.Strategy, State: "saved"}
}
