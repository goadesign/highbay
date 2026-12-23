// The service commit file types describe what a finished service's commits
// changed in the current build: every path between the commit the service
// started from and the commit Highbay checked. The project owner reads them
// in Build after the Builder finishes the service. Highbay reads the
// project's commits, never a Builder's working copy.
package design

import . "goa.design/goa/v3/dsl"

// ServiceCommitFile describes one path a finished service's commits changed.
var ServiceCommitFile = Type("ServiceCommitFile", func() {
	Description("A path the commits of a finished service changed, from the commit the service started from to its checked commit.")
	Attribute("key", GitPathKey, "Identity to send when the owner opens this file.")
	Attribute("name", String, "The path's label. Characters a reader can't tell apart are escaped one path part at a time, the same way the Builder's working-copy listing labels them.")
	Attribute("status", String, "How the commits change the path: added, modified, deleted, or changed in type.", func() {
		Enum("A", "M", "D", "T")
	})
	Required("key", "name", "status")
})

// ServiceCommitFiles is a page of a finished service's changed paths.
var ServiceCommitFiles = Type("ServiceCommitFiles", func() {
	Description("A page of the paths a finished service's commits changed, read from the project's commits. The owner opens a file with this listing's commit.")
	Attribute("base", RepositoryCommit, "The commit the service started from.")
	Attribute("commit", RepositoryCommit, "The service's checked commit. Opening a file sends it, so a later check never shows a different version silently.")
	Attribute("total", Int, "How many changed paths match the search.", func() { Minimum(0) })
	Attribute("files", ArrayOf(ServiceCommitFile), "The matching paths on this page, in byte order.")
	Attribute("next_cursor", String, "Continuation for the next page of the same listing and search.")
	Required("base", "commit", "total", "files")
})
