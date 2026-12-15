package dsl_test

import (
	"fmt"

	. "github.com/goadesign/highbay/story/dsl"
	"github.com/goadesign/highbay/story/expr"
	"goa.design/goa/v3/eval"
)

func ExampleStory() {
	// Tests reset the process-wide context; ordinary design packages rely on
	// the Story root registered automatically when the package is imported.
	eval.Reset()
	expr.Root = new(expr.RootExpr)
	if err := eval.Register(expr.Root); err != nil {
		panic(err)
	}
	Story("Refunds", func() {
		Actor("customer", "Customer")
		// A complete flow connects the trigger to its observable outcome.
		Flow("refund-over-limit", "Refund above the limit", func() {
			Trigger("request-refund", "customer", "Requests a refund")
			Happens("approve-refund", "The support manager approves the refund", func() {
				After("request-refund")
			})
			Happens("refund-paid", "The customer receives the refund", func() {
				After("approve-refund")
				AsOutcome()
			})
		})
		// The draft records the decision before the author describes an outcome.
		Flow("refund-without-receipt", "Refund without a receipt", func() {
			Trigger("request-refund", "customer", "Requests a refund")
			Decision("proof-of-purchase", "Which proof of purchase is acceptable?", func() {
				Option("Order number", func() {
					Commitment("Accept the order number as proof of purchase.")
					NoStructuralChange()
				})
				Option("Payment record", func() {
					Commitment("Accept the payment record as proof of purchase.")
					NoStructuralChange()
				})
			})
		})
	})
	if err := eval.RunDSL(); err != nil {
		panic(err)
	}
	for _, flow := range expr.Root.Stories[0].Flows {
		fmt.Printf("%s: complete=%t\n", flow.Key, flow.Complete())
	}
	// Output:
	// refund-over-limit: complete=true
	// refund-without-receipt: complete=false
}
