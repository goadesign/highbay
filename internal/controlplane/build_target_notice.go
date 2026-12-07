// This file correlates service slice updates with their exact Chorus notices.
package controlplane

import "time"

// studioSliceNotice names the assignment that is owed for this slice. An
// accepted notice for an older generation does not cover a new target.
func studioSliceNotice(saved buildFile, slice sliceAssignment, handle string) (AssignmentGeneration, error) {
	noticeKind := slice.RepairNoticeKind
	pendingGen := -1
	if slice.PendingBaseGen != nil {
		pendingGen, noticeKind = *slice.PendingBaseGen, ""
	}
	var (
		generation string
		err        error
	)
	if noticeKind != "" && saved.LastRepairedRunID != "" {
		generation, err = studioRepairGeneration(saved, saved.LastRepairedRunID, noticeKind, slice.WorkerSlot)
	} else {
		generation, err = assignmentGeneration(struct {
			Change, Revision                  string
			Started                           time.Time
			Slot                              int
			ServiceKey                        string
			BaseGen, PendingGen               int
			Accepted, RepairRunID, NoticeKind string
		}{
			saved.ChangeID, saved.RequestRevision, saved.StartedAt,
			slice.WorkerSlot, slice.ServiceKey, slice.BaseGeneration, pendingGen, saved.TestWriter.Commit,
			saved.LastRepairedRunID, noticeKind,
		})
	}
	return AssignmentGeneration{Role: "builder", Handle: handle, Generation: generation, NoticeKind: noticeKind}, err
}
