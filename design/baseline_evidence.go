package design

import . "goa.design/goa/v3/dsl"

// BaselineTestFailure locates one Go-reported failure in the original check.
var BaselineTestFailure = Type("BaselineTestFailure", func() {
	Description("One named failure Go reported while testing the baseline. An output cursor opens the retained output for this test in the original chronological check log.")
	Attribute("package", String, "Go import path of the package that ran the test.", func() { MinLength(1) })
	Attribute("test", String, "Full Go test name, including any subtest.", func() { MinLength(1) })
	Attribute("output_cursor", String, "Pass as cursor to read_check_output to start at this test's output. Absent when that output was not retained.")
	Required("package", "test")
})

// BaselineTestFailurePage reports recorded evidence for one starting check.
var BaselineTestFailurePage = Type("BaselineTestFailurePage", func() {
	Description("One page of named failures from the selected baseline at its tested commit. A partial or unavailable report does not alter the check verdict.")
	Attribute("op_id", String, "Identifier of the original starting check.")
	Attribute("commit", RepositoryCommit, "Commit from which the original check copied the selected module.")
	Attribute("capture", String, "Whether the named failure report is complete, partial, or unavailable for this check.", func() {
		Enum("complete", "partial", "unavailable")
	})
	Attribute("failures", ArrayOf(BaselineTestFailure), "Named failures recorded on this page. A package or setup failure may have no named failed tests.")
	Attribute("next_cursor", String, "Continuation of this check's failure list, absent on its last page.")
	Required("op_id", "commit", "capture", "failures")
})

// baselineTestFailureMethods declares the owner's read of starting-test evidence.
func baselineTestFailureMethods() {
	Method("get_baseline_test_failures", func() {
		Description("Read failed test names recorded by the baseline shown in Discover or the baseline pinned to the saved repair. A failure cursor opens retained output from that original operation. Old checks may have no named evidence. This read never runs tests.")
		Payload(func() {
			Attribute("op_id", String, "Operation ID from the selected baseline.", func() { Pattern("^[0-9a-f]{32}$") })
			Attribute("cursor", String, "Continuation returned by the previous page of this same baseline.", func() {
				MinLength(1)
				MaxLength(128)
			})
			Required("op_id")
		})
		Result(BaselineTestFailurePage)
		Error("forbidden", ErrorResult, "Only the project owner may open starting-test evidence.")
		Error("not_found", ErrorResult, "Discover and the saved test repair do not address this baseline.")
		Error("unprocessable", ErrorResult, "The continuation is invalid for this baseline.")
		HTTP(func() {
			GET("/workspace/adoption/baseline/{op_id}/failures")
			Param("op_id")
			Param("cursor")
			Response(StatusOK)
			Response("forbidden", StatusForbidden)
			Response("not_found", StatusNotFound)
			Response("unprocessable", StatusUnprocessableEntity)
		})
	})
}
