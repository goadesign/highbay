// This file verifies that dismissal feedback follows the person question whose save failed.
package controlplane

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// TestViewsPageKeepsDismissFailureWithItsQuestion exercises delayed and
// concurrent dismissals, retry, and questions settled outside the page.
func TestViewsPageKeepsDismissFailureWithItsQuestion(t *testing.T) {
	t.Parallel()
	const reservationError = "Could not save the reservation dismissal. Try again."
	const receiptError = "Could not save the receipt dismissal. Try again."
	const unknownQuestion = "unknown question_id"
	var reservationAttempts atomic.Int32
	var deliveryWithdrawn atomic.Bool
	team := &teamServiceFixture{
		snapshot: genhighbay.TeamSnapshot{
			ChorusStatus: "connected",
			Roles: []*genhighbay.TeamRoleState{{
				Role: "skeptic", Handle: "skeptic-1", Availability: "connected", State: "waiting",
				Attention: "none", Assignment: "nothing_owed",
			}},
		},
		dismissQuestion: func(_ context.Context, id string) error {
			if id == "delivery" && deliveryWithdrawn.Load() {
				return genhighbay.MakeNotFound(errors.New(unknownQuestion))
			}
			if id == "receipt" {
				return genhighbay.MakeTeamUnavailable(errors.New(receiptError))
			}
			if id == "reservation" && reservationAttempts.Add(1) == 1 {
				return genhighbay.MakeTeamUnavailable(errors.New(reservationError))
			}
			return nil
		},
	}
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: team}})
	ps := startPageServer(t, cp)
	addQuestion := func(id, text string, seq int) {
		ps.act(id, func() {
			team.mu.Lock()
			defer team.mu.Unlock()
			message := fixtureTeamMessage(text)
			message.ID, message.Seq, message.SentAtMs = id, seq, int64(seq)
			message.Sender, message.SenderRole = "skeptic-1", "skeptic"
			team.conversation.Messages = append(slices.Clone(team.conversation.Messages), message)
			team.snapshot.RecentMessages = team.conversation.Messages
			team.personQuestions = append(slices.Clone(team.personQuestions), &genhighbay.PersonQuestionRequest{
				QuestionID: id, Role: "skeptic", Handle: "skeptic-1", Question: text,
				Subject: &genhighbay.PersonQuestionSubject{Subject: genhighbay.NewQuestionSubjectProject(&genhighbay.ProjectSubject{})},
				AskedAt: "2026-01-01T00:00:00Z", Message: &genhighbay.TeamMessageRef{
					Channel: fixtureTeamChannel, Seq: seq, SentAtMs: message.SentAtMs,
				},
			})
		})
	}
	addQuestion("reservation", "Should we retry expired reservations?", 1)
	addQuestion("receipt", "What is the receipt window?", 2)
	addQuestion("delivery", "Who confirms delivery?", 3)
	ps.act("answer-receipt", func() {
		team.mu.Lock()
		defer team.mu.Unlock()
		team.personQuestions = slices.DeleteFunc(slices.Clone(team.personQuestions), func(question *genhighbay.PersonQuestionRequest) bool {
			return question.QuestionID == "receipt"
		})
	})
	ps.act("withdraw-delivery", func() {
		team.mu.Lock()
		defer team.mu.Unlock()
		team.personQuestions = slices.DeleteFunc(slices.Clone(team.personQuestions), func(question *genhighbay.PersonQuestionRequest) bool {
			return question.QuestionID == "delivery"
		})
		deliveryWithdrawn.Store(true)
	})
	runPageScript(t, ps, map[string]any{
		"reservationError": reservationError,
		"receiptError":     receiptError,
		"unknownQuestion":  unknownQuestion,
	}, `
const page = await openPage(origin, { link: input.link });
const toast = ".arrival-toast";
const tray = "#highbay-needs-you-tray";
const toggle = () => page.$("#highbay-needs-you-toggle");
const row = (text) => page.$$(tray + ' li[data-kind="person_question"]').find(li => li.textContent.includes(text));
const dismiss = (surface) => surface?.querySelector('button[aria-label$="from Needs you"]');
const reservation = { key: "POST /team/questions/reservation/dismiss" };
const receipt = { key: "POST /team/questions/receipt/dismiss" };
const result = (which, status) => page.sent("POST", which.key.slice(5)).some((entry) => entry.status === status);
const frame = () => new Promise(resolve => page.win.requestAnimationFrame(resolve));

await until(() => page.sent("GET", "/workspace/overview").some(({ status }) => status === 200), "the workspace did not load");
await control(origin, "act", { key: "reservation" });
await until(() => page.text(toast).includes("expired reservations"), "the first question did not appear");
await control(origin, "hold", reservation);
dismiss(page.$(toast)).click();
await control(origin, "wait-held", reservation);
await control(origin, "act", { key: "receipt" });
await until(() => page.text(toast).includes("receipt window"), "the later question did not take the toast");
await control(origin, "release", reservation);
await until(() => result(reservation, 503), "the first dismissal did not return its refusal");
await frame();
expect(!page.text(toast).includes(input.reservationError), "the receipt toast displayed the reservation dismissal failure");

toggle().click();
await until(() => row("expired reservations")?.textContent.includes(input.reservationError),
  "the reservation row lost its dismissal failure after opening Needs you");
expect(!row("receipt window").textContent.includes(input.reservationError), "the receipt row borrowed another question's failure");

toggle().click();
page.$("#highbay-agents-toggle").click();
const channelTab = await until(() => page.$('#highbay-agents [role="tab"][aria-controls$="content-channel"]'),
  "the channel tab did not appear");
channelTab.focus();
const picker = await until(() => page.$('.workspace-channel input[type="file"]'), "the channel did not open");
Object.defineProperty(picker, "files", { value: [new page.win.File([], "empty.txt", { type: "text/plain" })] });
picker.dispatchEvent(new page.win.Event("change", { bubbles: true }));
await until(() => page.text("#channel-message-reservation").includes(input.reservationError),
  "the channel did not keep the failure with the original question");
expect(page.text(".workspace-channel-compose").includes("empty.txt is empty.") &&
  !page.text(".workspace-channel-compose").includes(input.reservationError), "an attachment error replaced a question's dismissal failure");
toggle().click();
await until(() => row("expired reservations")?.textContent.includes(input.reservationError), "opening the tray cleared the failure");
expect(page.$$('[role="alert"]').filter(element => element.textContent === input.reservationError).length === 1,
  "the channel and Needs you both announce the same failure");

await control(origin, "hold", reservation);
dismiss(row("expired reservations")).click();
await control(origin, "wait-held", reservation);
dismiss(row("receipt window")).click();
await until(() => row("receipt window")?.textContent.includes(input.receiptError), "the receipt row did not show its own refusal");
expect(dismiss(row("expired reservations")).disabled && !row("expired reservations").textContent.includes(input.receiptError),
  "one refusal unblocked or mislabeled a different pending dismissal");
await control(origin, "release", reservation);
await until(() => result(reservation, 204) && row("expired reservations") === undefined, "the retry did not remove only the saved dismissal");
expect(row("receipt window").textContent.includes(input.receiptError), "success erased the other question's refusal");

await control(origin, "hold", receipt);
dismiss(row("receipt window")).click();
await control(origin, "wait-held", receipt);
await control(origin, "act", { key: "answer-receipt" });
await until(() => row("receipt window") === undefined, "another tab's answer did not settle the request");
toggle().click();
page.$("#highbay-dock-close").click();
await control(origin, "act", { key: "delivery" });
await until(() => page.text(toast).includes("confirms delivery"), "the next question did not appear");
toggle().focus();
await control(origin, "release", receipt);
await until(() => page.sent("POST", "/team/questions/receipt/dismiss").filter(({status}) => status === 503).length === 2,
  "the late refusal did not arrive");
await frame();
expect(!page.text(toast).includes(input.receiptError), "the settled question's late failure leaked into the new arrival");
expect(page.doc.activeElement === toggle(), "a late dismissal moved focus away from the current control");

// Keep automatic updates paused so only the dismiss response can refresh the row.
const updates = { key: "GET /change-updates" };
const overview = { key: "GET /workspace/overview" };
const overviewReads = () => page.sent("GET", "/workspace/overview");
const delivery = { key: "POST /team/questions/delivery/dismiss" };
const deliveryRow = () => row("confirms delivery");
await control(origin, "hold", updates);
await control(origin, "wait-held", updates);
const readsBeforeOpen = overviewReads().length;
toggle().click();
await until(() => overviewReads().slice(readsBeforeOpen).some(({status}) => status === 200) && deliveryRow(),
  "the tray did not read the delivery question");
const readsBeforeDismiss = overviewReads().length;
await control(origin, "hold", overview);
await control(origin, "hold", delivery);
dismiss(deliveryRow()).click();
await control(origin, "wait-held", delivery);
await control(origin, "act", { key: "withdraw-delivery" });
await control(origin, "release", delivery);
await until(() => result(delivery, 404), "dismiss did not return the withdrawn question's refusal");
const response = page.sent("POST", "/team/questions/delivery/dismiss").at(-1);
expect(JSON.parse(response.answer).name === "not_found", "dismiss did not return the typed refusal");
await until(() => overviewReads().length > readsBeforeDismiss || !dismiss(deliveryRow()).disabled,
  "the browser did not handle the withdrawn question");
expect(dismiss(deliveryRow()).disabled && !deliveryRow().textContent.includes(input.unknownQuestion),
  "a withdrawn question showed a retryable dismissal failure before refresh");
await control(origin, "wait-held", overview);
await control(origin, "release", overview);
await until(() => deliveryRow() === undefined, "refresh did not remove the withdrawn question");
expect(overviewReads().length === readsBeforeDismiss + 1, "dismiss did not refresh the workspace exactly once");
await control(origin, "release", updates);
expect(page.sent("POST", "/team/messages").length === 0, "dismissing posted a message to Project channel");
page.close();
`)
}
