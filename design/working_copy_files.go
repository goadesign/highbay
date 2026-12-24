// The working-copy file types describe what the Builder working on one service
// changed: its commits since the assignment's base and the changes it has not
// committed yet. The project owner reads them in Build while the Builder works,
// including while deciding how to clear a working-copy review.
package design

import . "goa.design/goa/v3/dsl"

// WorkingCopyListingRevision identifies the exact working-copy listing used for selection.
var WorkingCopyListingRevision = Type("WorkingCopyListingRevision", String, func() {
	Description("Identity of one Builder's assignment, its registered working copy, its commits and its current Git status. A changed listing requires the owner to reopen it before selecting another file.")
	Pattern("^[0-9a-f]{64}$")
})

// WorkingCopyFile describes one path the Builder changed, committed or not.
var WorkingCopyFile = Type("WorkingCopyFile", func() {
	Description("A path the Builder changed in its commits since the assignment's base, in its copy without committing, or both.")
	Attribute("key", GitPathKey, "Identity to send when the owner opens this file.")
	Attribute("name", String, "Repository-relative label to show as is. Each part between slashes doubles backslashes and escapes control, format, default-ignorable and non-space whitespace characters, spaces at its edges or in runs, and bytes that are not UTF-8, so two paths never share a label.", func() { MinLength(1) })
	Attribute("committed_status", String, "How the Builder's commits change the path from the assignment's base to HEAD: A added, M modified, D deleted or T type changed. A space when the commits leave it unchanged, and always a space when the listing does not compare the commits.", func() {
		Enum(" ", "A", "M", "D", "T")
	})
	Attribute("index_status", String, "Git's first status column, describing the index or a merge conflict.", workingCopyStatusColumn)
	Attribute("worktree_status", String, "Git's second status column, describing the file in the working copy or a merge conflict.", workingCopyStatusColumn)
	Required("key", "name", "committed_status", "index_status", "worktree_status")
})

// ComparedCommits marks a listing whose files state their committed change.
var ComparedCommits = Type("ComparedCommits", func() {
	Description("HEAD is on the assigned branch and contains the assignment's base, so each file's committed_status compares that base with HEAD.")
})

// BaseNotContained marks an assigned branch that no longer contains its base.
var BaseNotContained = Type("BaseNotContained", func() {
	Description("HEAD is on the assigned branch but does not contain the assignment's base commit, so the commits are not compared with it.")
})

// MissingBaseCommit marks an assignment whose base the repository no longer has.
var MissingBaseCommit = Type("MissingBaseCommit", func() {
	Description("The repository no longer has the assignment's base commit, so the commits cannot be compared with it.")
})

// CommittedChanges says whether a listing compares the Builder's commits with its base.
var CommittedChanges = Type("CommittedChanges", func() {
	Description("Whether the Builder's commits are compared with the assignment's base. When they are not, the reason applies to the whole listing, which then lists only the changes not committed yet.")
	OneOf("state", "Compared, or the reason the commits are not compared.", func() {
		TypeName("CommittedChangesState")
		Attribute("compared", ComparedCommits)
		Attribute("other_branch", WorkingCopyBranch, "The copy is checked out on a branch other than the assigned one.")
		Attribute("detached", DetachedWorkingCopy, "The copy is checked out directly at HEAD, on no branch.")
		Attribute("base_not_contained", BaseNotContained)
		Attribute("base_missing", MissingBaseCommit)
	})
	Required("state")
})

// WorkingCopyPathMatch links one saved last-check path to an exact current file.
var WorkingCopyPathMatch = Type("WorkingCopyPathMatch", func() {
	Description("A path named in the last check that still appears in the current changes with the same exact path bytes.")
	Attribute("name", String, "The full, printable path saved by the last check.", func() { MinLength(1) })
	Attribute("key", GitPathKey, "The same identity the current list uses to open this file.")
	Required("name", "key")
})

// WorkingCopyFiles contains a bounded part of one listing of a Builder's changes.
var WorkingCopyFiles = Type("WorkingCopyFiles", func() {
	Description("A page of the files the Builder of one service changed, in repository path order, as Highbay read them from its working copy at read_at.")
	Attribute("revision", WorkingCopyListingRevision, "Listing identity to send when the owner opens a selected file.")
	Attribute("builder", String, "Handle of the Builder whose copy Highbay read.", func() { MinLength(1) })
	Attribute("branch", String, "The branch Highbay assigned to this service's Builder.", func() { MinLength(1) })
	Attribute("base", RepositoryCommit, "The commit on which Highbay based the assignment.")
	Attribute("head", RepositoryCommit, "The commit checked out in the copy when Highbay read it.")
	Attribute("read_at", String, "When Highbay read the copy. The listing does not change after this time.", func() { Format(FormatDateTime) })
	Attribute("committed", CommittedChanges, "Whether the files state the Builder's committed changes.")
	Attribute("files", ArrayOf(WorkingCopyFile), "Matching paths in this page.")
	Attribute("total", Int, "Number of paths in the current listing that match the search.", func() { Minimum(0) })
	Attribute("next_cursor", String, "Continuation for the same listing and search when more paths match.", func() { MaxLength(256) })
	Attribute("last_check_matches", ArrayOf(WorkingCopyPathMatch), "Exact matches for paths named by the last check of an unresolved working-copy review. This is an empty array when the service has no unresolved review, and on search results and continuation pages. Ambiguous display names have no match.", func() {
		MaxLength(5)
	})
	Required("revision", "builder", "branch", "base", "head", "read_at", "committed", "files", "total", "last_check_matches")
})

// ResolvedWorkingCopyIndex holds the comparisons through a single index entry.
var ResolvedWorkingCopyIndex = Type("ResolvedWorkingCopyIndex", func() {
	Description("The index has at most one entry for the path. An untracked path has no entry, so both comparisons are unchanged and its text is the current file.")
	Attribute("staged", FilePatch, "Changes from the current HEAD entry to the index entry.")
	Attribute("unstaged", FilePatch, "Changes from the index entry to the working file.")
	Required("staged", "unstaged")
})

// UnresolvedWorkingCopyIndex marks a path whose merge stages are still in the index.
var UnresolvedWorkingCopyIndex = Type("UnresolvedWorkingCopyIndex", func() {
	Description("The index holds unresolved merge stages for the path, so there is no single index version to compare with HEAD or with the working file. The current working file can still have text.")
})

// NotComparedCommits marks a file read from a listing that does not compare commits.
var NotComparedCommits = Type("NotComparedCommits", func() {
	Description("The listing this file was selected from does not compare the Builder's commits with the assignment's base. Its committed state says why.")
})

// CommittedFileChange holds one path's change in the Builder's commits.
var CommittedFileChange = Type("CommittedFileChange", func() {
	Description("How the Builder's commits change the file from the assignment's base to HEAD, or that they are not compared.")
	OneOf("content", "The comparison from the base to HEAD, or that the commits are not compared.", func() {
		TypeName("CommittedFileChangeContent")
		Attribute("compared", FilePatch, "Changes from the assignment's base to HEAD.")
		Attribute("not_compared", NotComparedCommits)
	})
	Required("content")
})

// WorkingCopyFileDetail holds the current text and the committed, staged and unstaged comparisons.
var WorkingCopyFileDetail = Type("WorkingCopyFileDetail", func() {
	Description("One changed path read from the Builder's working copy and its exact Git entries. These versions describe a live read, not a historical snapshot.")
	Attribute("file", WorkingCopyFile, "The selected path and the statuses used to read it.")
	Attribute("head", RepositoryCommit, "The checked-out commit used for the committed and staged comparisons.")
	Attribute("current", FileText, "The current working file.")
	Attribute("committed", CommittedFileChange, "Changes from the assignment's base to HEAD.")
	OneOf("index", "The path's index state: one entry with its staged and unstaged comparisons, or unresolved merge stages with neither.", func() {
		TypeName("WorkingCopyIndex")
		Attribute("resolved", ResolvedWorkingCopyIndex)
		Attribute("unresolved", UnresolvedWorkingCopyIndex)
	})
	Required("file", "head", "current", "committed", "index")
})

// workingCopyStatusColumn describes one character of NUL-delimited Git porcelain status.
func workingCopyStatusColumn() {
	Enum(" ", "M", "T", "A", "D", "U", "?")
}
