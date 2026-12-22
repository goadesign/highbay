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
	Attribute("log_status", String, "Whether the operation has readable saved output, saved no output, or has output Highbay could not open. Returned only when log_details is true.", func() {
		Enum("available", "absent", "unreadable")
	})
	Attribute("next_cursor", String, "Continuation of this check's failure list, absent on its last page.")
	Required("op_id", "commit", "capture", "failures")
})

// BaselineSourceLocation names a physical line in a file at the tested commit.
var BaselineSourceLocation = Type("BaselineSourceLocation", func() {
	Description("One physical line in a file from the original check, showing the reported failure, the test declaration, or both when they share a line.")
	Attribute("line", Int, "One-based physical line in the file returned with this location.", func() { Minimum(1) })
	Attribute("kind", String, "How Highbay found this line for the selected test.", func() {
		Enum("reported_failure", "test_declaration", "both")
	})
	Required("line", "kind")
})

// BaselineTestSourceFile holds one checked file, with both locations when they share a file.
var BaselineTestSourceFile = Type("BaselineTestSourceFile", func() {
	Description("Original committed source with the reported failure and test declaration lines that could be resolved in this file.")
	Attribute("path", String, "Path of the file relative to the module that the baseline checked.")
	Attribute("text", String, "Exact UTF-8 contents of the file at the tested commit.")
	Attribute("locations", ArrayOf(BaselineSourceLocation), "Verified physical lines to mark in this file.", func() {
		MinLength(1)
		MaxLength(2)
	})
	Required("path", "text", "locations")
})

// BaselineTestSource is the committed source that could be located for one saved failure.
var BaselineTestSource = Type("BaselineTestSource", func() {
	Description("Source resolved for the selected failed test in the original baseline. An empty file list leaves the saved output as the evidence.")
	Attribute("commit", RepositoryCommit, "The commit the starting check read.")
	Attribute("files", ArrayOf(BaselineTestSourceFile), "Files in that commit with a supported location, starting with the reported failure when available.", func() {
		MaxLength(2)
	})
	Required("commit", "files")
})

// baselineTestFailureMethods declares the owner's reads of starting-test evidence.
func baselineTestFailureMethods() {
	Method("get_baseline_test_failures", func() {
		Description("Read failed test names recorded by the baseline shown in Discover or the baseline pinned to the saved repair. A failure cursor opens retained output from that original operation. Old checks may have no named evidence. This read never runs tests.")
		Payload(func() {
			Attribute("op_id", String, "Operation ID from the selected baseline.", func() { Pattern("^[0-9a-f]{32}$") })
			Attribute("log_details", Boolean, "Include log_status by inspecting the saved output without reading the log itself.")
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
			Param("log_details")
			Response(StatusOK)
			Response("forbidden", StatusForbidden)
			Response("not_found", StatusNotFound)
			Response("unprocessable", StatusUnprocessableEntity)
		})
	})
	Method("get_baseline_test_source", func() {
		Description("Open the reported failure location and outer test declaration for one named failure from the original starting check. Only uniquely located text from the tested commit is returned. This read never starts tests or reads a working copy.")
		Payload(func() {
			Attribute("op_id", String, "Operation ID from the selected starting check.", func() { Pattern("^[0-9a-f]{32}$") })
			Attribute("package", String, "Exact Go package from an entry returned by get_baseline_test_failures.", func() { MinLength(1) })
			Attribute("test", String, "Exact failed test name from that entry, including any subtest.", func() { MinLength(1) })
			Required("op_id", "package", "test")
		})
		Result(BaselineTestSource)
		Error("forbidden", ErrorResult, "Only the project owner may open starting-test source.")
		Error("not_found", ErrorResult, "The starting check or the selected failure is no longer available.")
		Error("unavailable", ErrorResult, "Highbay could not read the checked commit.")
		HTTP(func() {
			GET("/workspace/adoption/baseline/{op_id}/test-source")
			Param("package")
			Param("test")
			Response(StatusOK)
			Response("forbidden", StatusForbidden)
			Response("not_found", StatusNotFound)
			Response("unavailable", StatusServiceUnavailable)
		})
	})
}
