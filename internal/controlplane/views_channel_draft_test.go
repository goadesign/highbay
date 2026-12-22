// This file exercises saved Project channel drafts through the workspace page.
package controlplane

import (
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// TestViewsPageRestoresChannelDraft verifies that an empty reply can change
// directly, a draft with content requires confirmation, and reopening restores
// the text and routing. A reply chosen during a send opens after delivery.
func TestViewsPageRestoresChannelDraft(t *testing.T) {
	t.Parallel()
	messages := []*genhighbay.TeamMessage{
		{
			ID: "channel-7", Seq: 7, Sender: "guide-1", SenderRole: "guide",
			Target: fixtureTeamChannel, Text: "Review the payment flow.",
			Mentions: []*genhighbay.TeamMessageMention{}, Recipient: genhighbay.NewMessageRecipientNone(&genhighbay.NoRecipient{}),
			SentAtMs: 1,
		},
		{
			ID: "direct-2", Seq: 2, Sender: "skeptic-1", SenderRole: "skeptic",
			Target: "@you", Text: "How should failed receipts be retried?",
			Mentions: []*genhighbay.TeamMessageMention{}, Recipient: genhighbay.NewMessageRecipientNone(&genhighbay.NoRecipient{}),
			SentAtMs: 2,
		},
		{
			ID: "channel-8", Seq: 8, Sender: "guide-1", SenderRole: "guide",
			Target: fixtureTeamChannel, Text: "Review the refund flow.",
			Mentions: []*genhighbay.TeamMessageMention{}, Recipient: genhighbay.NewMessageRecipientNone(&genhighbay.NoRecipient{}),
			SentAtMs: 3,
		},
	}
	team := &teamServiceFixture{
		snapshot: genhighbay.TeamSnapshot{
			ChorusStatus: "connected", RecentMessages: messages,
			Roles: []*genhighbay.TeamRoleState{
				{Role: "guide", Handle: "guide-1", Availability: "connected", State: "working", Attention: "none", Assignment: "nothing_owed"},
				{Role: "skeptic", Handle: "skeptic-1", Availability: "connected", State: "waiting", Attention: "none", Assignment: "nothing_owed"},
				{Role: "test_writer", Handle: "tester-1", Availability: "connected", State: "waiting", Attention: "none", Assignment: "nothing_owed"},
			},
		},
		conversation: genhighbay.TeamConversation{Messages: messages},
	}
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: team}})
	ps := startPageServer(t, cp)

	runPageScript(t, ps, nil, `
const composer = (page) => page.$(".workspace-channel textarea");
const recipient = '.channel-recipient-select button[role="combobox"]';
const openChannel = async (page) => {
  const channel = () => page.$$("#highbay-agents [role=tab]").find(tab => tab.textContent.trim() === "Project channel");
  // A reopened page can restore the open panel, which hides the Agents box.
  const entry = await until(() => channel() || page.$("#highbay-agents-toggle"), "Agents did not appear");
  if (entry.id === "highbay-agents-toggle") entry.click();
  const tab = await until(channel, "Project channel did not appear in Agents");
  tab.focus();
  return await until(() => tab.getAttribute("aria-selected") === "true" && composer(page), "Project channel did not open");
};
const reopen = async (page) => {
  const reopened = await openPage(origin, { storage: page.win.localStorage });
  page.close();
  return reopened;
};
const chooseChannelReply = async (page, seq) => {
  const reply = await until(() => page.$('#channel-message-channel-' + seq + ' button[aria-label="Reply to Architect"]'),
    "the Architect's channel message did not offer Reply");
  reply.focus();
  reply.click();
};
const chooseSkepticReply = async (page) => {
  const directReply = await until(() => page.$('#channel-message-direct-2 button[aria-label="Reply in Project channel to Skeptic"]'),
    "the Skeptic's direct message did not name the destination on Reply");
  expect(directReply.textContent.trim() === "Reply in Project channel", "the reply destination was hidden in an accessible label");
  directReply.click();
};

let page = await openPage(origin, { link: input.link });
await openChannel(page);
expect(page.text(".workspace-channel-compose").includes("Everyone in Project channel can read your message."),
  "the composer must show the audience before the first keystroke");
const directHeader = await until(() => page.$("#channel-message-direct-2 .channel-message-head"), "the direct message did not load");
const channelHeader = await until(() => page.$("#channel-message-channel-7 .channel-message-head"), "the shared message did not load");
expect(directHeader.textContent.includes("Direct to you") && !channelHeader.textContent.includes("Direct to you"),
  "only the direct message should name the route in the visible message header");
await chooseSkepticReply(page);
await until(() => page.text(recipient).trim() === "Notify Skeptic" && page.doc.activeElement === composer(page),
  "an empty reply to a direct message did not open the shared composer and name the notified agent");
expect(composer(page).value === "" && page.$(".channel-reply-draft") === null,
  "opening the reply copied the direct message or attached it as the parent");
await chooseChannelReply(page, 7);
await until(() => page.text(".channel-reply-draft").includes("Review the payment flow."), "the first reply did not open");
await chooseChannelReply(page, 8);
await until(() => page.doc.activeElement === composer(page) || page.$(".channel-draft-feedback"),
  "the second reply did not move keyboard focus");
expect(page.text(".channel-reply-draft").includes("Review the refund flow.") &&
  !page.$(".channel-draft-feedback") && page.doc.activeElement === composer(page),
  "choosing the second empty reply should update the parent and focus the composer directly");
expect(composer(page).value === "" && page.sent("POST", "/team/messages").length === 0,
  "changing an empty reply wrote words or sent a message");
page = await reopen(page);
const initial = await openChannel(page);
await until(() => page.text(".channel-reply-draft").includes("Review the refund flow."), "reopening lost the second reply's parent");
await chooseChannelReply(page, 7);
await until(() => page.text(".channel-reply-draft").includes("Review the payment flow."), "switching back did not restore the first parent");
page.type(initial, "Retry the receipt after an hour.");
page = await reopen(page);
let draft = await openChannel(page);
expect(draft.value === "Retry the receipt after an hour.", "reopening lost the channel reply's words");
await until(() => page.text(".channel-reply-draft").includes("Replying to “Review the payment flow.”"),
  "reopening lost the channel reply's parent");
page.$("#highbay-dock-close").click();
page.win.document.dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "j", metaKey: true, bubbles: true }));
const quickParent = await until(() => {
  const parent = page.$(".quick-message-popover .channel-reply-message button");
  return parent?.textContent.trim() === "“Review the payment flow.”" && parent;
}, "Quick Message did not show the same parent");
expect(page.text(".quick-message-popover .channel-composer-audience") === "Everyone in Project channel can read your message." &&
  page.text('.quick-message-popover [role="combobox"]') === "Notify automatically", "Quick Message hid audience or default notification");
const parentFrames = [];
const requestFrame = page.win.requestAnimationFrame;
page.win.requestAnimationFrame = callback => parentFrames.push(callback);
let parentMessage;
try {
  quickParent.click();
  parentMessage = await until(() => page.doc.activeElement?.id === "channel-message-channel-7" && page.doc.activeElement,
    "Quick Message did not open the full parent in the channel");
} finally {
  page.win.requestAnimationFrame = requestFrame;
}
expect(parentFrames.length > 0, "opening the parent did not schedule a layout check");
draft = composer(page);
expect(draft.value === "Retry the receipt after an hour.", "reading the full parent replaced the draft");
const transcript = page.$(".workspace-transcript");
const readingPosition = transcript.scrollTop;
const parentBounds = parentMessage.getBoundingClientRect;
parentMessage.getBoundingClientRect = () => ({ ...parentBounds.call(parentMessage), top: 250 });
draft.focus();
try {
  for (const callback of parentFrames) callback(page.win.performance.now());
} finally {
  parentMessage.getBoundingClientRect = parentBounds;
}
expect(page.doc.activeElement === draft && transcript.scrollTop === readingPosition,
  "the earlier parent took focus or scrolled after the person moved to the composer");

await chooseSkepticReply(page);
const switchButton = () => page.$$('.channel-draft-feedback button').find(button => button.textContent.trim() === "Switch");
await until(switchButton, "the reply did not ask before moving the draft");
expect(page.text(".channel-draft-feedback").includes("Notify Skeptic instead?") &&
  !page.text(".channel-draft-feedback").includes("How should failed receipts be retried?"),
  "switching must name the notification and leave the text on its original post");
expect(page.text(".channel-reply-draft").includes("Replying to “Review the payment flow.”") && draft.value === "Retry the receipt after an hour.",
  "selecting another reply changed the original draft before confirmation");
const keep = page.$$('.channel-draft-feedback button').find(button => button.textContent.trim() === "Keep draft");
expect(keep !== undefined, "switching did not offer to keep the original draft");
keep.focus();
keep.click();
await until(() => page.$(".channel-draft-feedback") === null && page.doc.activeElement === draft,
  "keeping the draft did not close the choice and return focus to the editor");
expect(draft.value === "Retry the receipt after an hour." && page.text(".channel-reply-draft").includes("Review the payment flow."),
  "keeping the draft changed its words or parent");
await chooseSkepticReply(page);
const move = await until(switchButton, "the switch choice did not reopen");
await until(() => page.win.document.activeElement === move, "the draft move choice did not get keyboard focus");
const readOriginal = page.$$('.channel-draft-feedback button').find(button => button.textContent.trim() === "Read original message");
expect(readOriginal !== undefined, "the choice lost its original direct message");
readOriginal.click();
await until(() => page.doc.activeElement?.id === "channel-message-direct-2", "the source link did not open the original direct message");
expect(draft.value === "Retry the receipt after an hour.", "reading the original message changed the current draft");
move.click();
await until(() => page.text(recipient).trim() === "Notify Skeptic", "moving the draft did not select the Skeptic");
await until(() => page.win.document.activeElement === composer(page), "moving the draft did not return focus to the composer");
expect(!page.$(".channel-reply-draft"), "the direct reply retained the unrelated channel parent");

const picker = page.$(recipient);
picker.focus();
picker.dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
const tester = await until(() => page.$$('[role="option"]').find(option => option.textContent.includes("Tester")),
  "the Tester recipient did not appear");
tester.focus();
tester.dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
await until(() => page.text(recipient).trim() === "Notify Tester", "the Tester recipient was not selected");

page = await reopen(page);
const restored = await openChannel(page);
expect(restored.value === "Retry the receipt after an hour.", "reopening lost the draft text");
expect(page.text(recipient).trim() === "Notify Tester", "reopening lost the selected recipient");
expect(!page.$(".channel-reply-draft"), "reopening restored the unrelated channel parent");
const attachment = "receipts.txt";
const inputFile = page.$('.workspace-channel input[type="file"]');
Object.defineProperty(inputFile, "files", { value: [new page.win.File(["retry interval"], attachment, { type: "text/plain" })] });
inputFile.dispatchEvent(new page.win.Event("change", { bubbles: true }));
await until(() => page.text(".workspace-channel .brief-files").includes(attachment), "the draft did not attach the file");
// The composer stays editable while the replacement session reads the conversation.
// Its Send button becomes available only when the whole refresh finishes.
const channel = { key: "GET /team/conversation" };
const sendButton = () => page.$('.workspace-channel button[type="submit"]');
await control(origin, "hold", channel);
page.win.location.hash = "link=" + input.link + "-message";
await control(origin, "wait-held", channel);
await until(() => page.sent("POST", "/project/browser-session").some(({ status }) => status === 201) &&
  sendButton()?.disabled === true, "the new link did not pause sending during the conversation read");
await control(origin, "release", channel);
await until(() => sendButton()?.disabled === false, "the channel did not finish reconnecting");
expect(composer(page).value === "Retry the receipt after an hour." && page.text(recipient).trim() === "Notify Tester" &&
  page.text(".workspace-channel .brief-files").includes(attachment) && page.sent("POST", "/team/messages").length === 0,
  "the new link sent or replaced the channel draft");
const send = { key: "POST /team/messages" };
await chooseSkepticReply(page);
await until(() => sendButton()?.textContent.includes("Send current draft"), "the button did not name the draft the shortcut would send");
await control(origin, "hold", send);
composer(page).dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "Enter", metaKey: true, bubbles: true }));
await control(origin, "wait-held", send);
const request = page.sent("POST", "/team/messages")[0];
expect(request.body.to === "test_writer" && request.body.reply_to === undefined
  && request.body.text === "Retry the receipt after an hour.", "the restored draft sent with the wrong recipient or parent");
expect(request.body.attachments[0]?.name === attachment, "the sent draft lost its attachment");
await chooseSkepticReply(page);
await until(() => page.text(".channel-draft-feedback").includes("Notify Skeptic when you send the next draft."),
  "the composer did not explain that the next draft requires Send");
expect(!page.text(".channel-draft-feedback").includes("How should failed receipts be retried?"), "the next draft copied the private question");
await new Promise(resolve => page.win.requestAnimationFrame(resolve));
const focusedNext = page.doc.activeElement === composer(page);
expect(composer(page).readOnly && sendButton().disabled && page.text(recipient).trim() === "Notify Tester",
  "selecting the next reply changed the draft while the send was pending");
const dockClose = page.$("#highbay-dock-close");
dockClose.focus();
await control(origin, "release", send);
await until(() => composer(page)?.readOnly === false, "sending did not finish");
await new Promise(resolve => page.win.requestAnimationFrame(resolve));
expect(focusedNext, "choosing the next reply did not focus the composer");
expect(page.doc.activeElement === dockClose, "opening the queued reply moved focus back after the send");
expect(composer(page).value === "", "changing the reply during a send kept the sent text");
expect(!page.$(".workspace-channel .brief-files"), "changing the reply during a send kept the sent attachment");
expect(page.text(recipient).trim() === "Notify Skeptic", "sending cleared the recipient of the next reply");
expect(page.sent("POST", "/team/messages").length === 1, "the next draft sent itself when the first send finished");

page = await reopen(page);
expect((await openChannel(page)).value === "" && page.text(recipient).trim() === "Notify Skeptic",
  "reopening changed the next reply or brought back the sent text");
expect(page.sent("POST", "/team/messages").length === 0, "the queued draft sent itself after reload");
page.type(composer(page), "@Tester Verify the retry interval.");
const file = page.$('.workspace-channel input[type="file"]');
Object.defineProperty(file, "files", { value: [new page.win.File(["one hour"], "interval.txt", { type: "text/plain" })] });
file.dispatchEvent(new page.win.Event("change", { bubbles: true }));
await until(() => page.text(".workspace-channel .brief-files").includes("interval.txt"), "the next draft did not attach the file");
composer(page).dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "Enter", metaKey: true, bubbles: true }));
const shared = await until(() => page.sent("POST", "/team/messages")[0]?.body, "keyboard submit did not send the reopened reply");
expect(shared.to === "skeptic" && shared.text === "@Tester Verify the retry interval." && shared.reply_to === undefined && shared.context === undefined,
  "the shared reply must carry the selected notification, typed mention and no private parent or context");
expect(shared.attachments?.length === 1 && shared.attachments[0].name === "interval.txt" && shared.attachments[0].data === "b25lIGhvdXI=",
  "the shared reply lost or replaced the person's attachment");
page.close();
`)
}

// TestViewsPageKeepsComposerFocusWhenSending exercises both Send buttons.
// The sender can write again after success or move focus during the request.
func TestViewsPageKeepsComposerFocusWhenSending(t *testing.T) {
	t.Parallel()
	for _, editor := range []string{"Project channel", "Quick Message"} {
		t.Run(editor, func(t *testing.T) {
			t.Parallel()
			earlier := fixtureTeamMessage("Earlier project note.")
			earlier.ID = "earlier-note"
			team := &teamServiceFixture{
				snapshot: genhighbay.TeamSnapshot{
					ChorusStatus:   "connected",
					RecentMessages: []*genhighbay.TeamMessage{earlier},
					Roles: []*genhighbay.TeamRoleState{
						{Role: "guide", Handle: "guide-1", Availability: "connected", State: "waiting", Attention: "none", Assignment: "nothing_owed"},
					},
				},
				conversation: genhighbay.TeamConversation{Messages: []*genhighbay.TeamMessage{earlier}},
			}
			cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: team}})
			ps := startPageServer(t, cp)
			runPageScript(t, ps, map[string]any{"quick": editor == "Quick Message"}, `
const page = await openPage(origin, { link: input.link });
const agents = await until(() => page.$("#highbay-agents-toggle"), "Agents did not appear");
if (input.quick) {
  page.doc.dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "j", metaKey: true, bubbles: true }));
} else {
  agents.click();
  const channel = await until(() => page.$$("#highbay-agents [role=tab]").find(
    tab => tab.textContent.trim() === "Project channel"), "Project channel did not appear");
  channel.focus();
}
const form = input.quick ? ".quick-message-form" : ".workspace-channel-compose";
const composer = await until(() => page.$(form + " textarea"), "the composer did not appear");
const send = () => page.$(form + ' button[type="submit"]');
// The person moves away to the Agents box, or to Close while the panel hides the box.
const away = input.quick ? agents : page.$("#highbay-dock-close");
const delivery = { key: "POST /team/messages" };
for (const [text, moveFocus] of [["First message", false], ["Next message", true]]) {
  page.type(composer, text);
  const button = await until(() => !send()?.disabled && send(), "Send did not become available");
  await control(origin, "hold", delivery);
  button.focus();
  button.click();
  await control(origin, "wait-held", delivery);
  expect(composer.readOnly && send().disabled, "a second send was available while the request was held");
  if (moveFocus) away.focus();
  await control(origin, "release", delivery);
  await until(() => !composer.readOnly && composer.value === "", "the accepted draft did not clear");
  await new Promise(resolve => page.win.requestAnimationFrame(() => page.win.requestAnimationFrame(resolve)));
  expect(page.doc.activeElement === (moveFocus ? away : composer), moveFocus
    ? "the send result took focus from the person who moved away"
    : "the send button left focus outside the editor");
}
expect(page.sent("POST", "/team/messages").map(({ body }) => body.text).join("|") === "First message|Next message",
  "Send did not submit each draft once");
page.close();
`)
		})
	}
}
