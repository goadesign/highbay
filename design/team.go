// This file declares the browser workspace's team state, Chorus conversation,
// role lifecycle controls, and interactive herdr-core terminal WebSocket stream.
package design

import (
	. "goa.design/goa-ai/dsl"
	. "goa.design/goa/v3/dsl"
)

// projectAgentRole keeps observed agents and their terminal endpoints on the
// same role set, including roles whose launch belongs to a separate workflow.
func projectAgentRole() {
	Enum("guide", "skeptic", "builder", "test_writer", "test_repair", "legacy_cleanup")
}

// ManagedAgentLaunch is the selection used to start one managed terminal.
var ManagedAgentLaunch = Type("ManagedAgentLaunch", func() {
	Description("The coding client and launch options of one managed terminal. Omitted model or effort means the client chose its own default.")
	Attribute("client", String, "Family of the coding client that Highbay started.", func() {
		Enum("claude", "codex", "antigravity", "cursor", "opencode")
	})
	Attribute("model", String, "Model or alias passed when starting this client.", func() { MinLength(1) })
	Attribute("thinking", String, "Reasoning effort passed when starting this client.", func() { MinLength(1) })
	Attribute("skip_permissions", Boolean, "Whether this launch enabled the client's unattended permission setting.")
	Required("client", "skip_permissions")
})

// ProgressStep describes one step in an agent's live work checklist shown in
// the browser workspace while that agent is actively working.
var ProgressStep = Type("ProgressStep", func() {
	Description("One plain-English step in an agent's live work checklist shown in the browser workspace.")
	Attribute("title", String, "Short plain-English description of this step.", func() {
		MinLength(1)
		MaxLength(120)
		Pattern(nonBlank)
	})
	Attribute("status", String, "Current step status.", func() {
		Enum("pending", "in_progress", "done")
	})
	Attribute("detail", String, "Optional short note describing the current observation or what this step is waiting on.", func() {
		MinLength(1)
		MaxLength(160)
		Pattern(nonBlank)
	})
	Required("title", "status")
})

// ProgressMilestone is one milestone row Highbay derives from saved
// assignment state when a checklist is read: a test report the server
// accepted, a slice check the server recorded as passed, the current
// verification attempt's state, a Skeptic review the server saved, or a
// design update the server applied. Agents never write these rows.
var ProgressMilestone = Type("ProgressMilestone", func() {
	Description("One server-owned milestone derived from saved assignment state for the checklist being read. Highbay records the transition itself; report_progress input carries no milestone field.")
	Attribute("kind", String, "Which server-owned transition this row records.", func() {
		Enum("tests_accepted", "slice_check_passed", "verification", "review_submitted", "design_update_taken")
	})
	Attribute("title", String, "Short plain-English name of the milestone, recorded by Highbay.", func() {
		MinLength(1)
		MaxLength(120)
		Pattern(nonBlank)
	})
	Attribute("status", String, "Derived state of this milestone for the exact assignment the checklist belongs to.", func() {
		Enum("in_progress", "done", "failed")
	})
	Attribute("detail", String, "Optional short Highbay-recorded note, such as the verification outcome.", func() {
		MinLength(1)
		MaxLength(160)
		Pattern(nonBlank)
	})
	Required("kind", "title", "status")
})

// TeamRoleProgress holds the last checklist an agent reported for its current
// work. Highbay keeps a Builder or Tester checklist between turns on the same
// assignment.
var TeamRoleProgress = Type("TeamRoleProgress", func() {
	Description("Last work checklist reported by a project agent for the browser workspace. A Builder or Tester keeps the checklist between turns until the assignment finishes or changes.")
	Attribute("change_id", String, "Optional saved change identifier this work belongs to.", func() { MinLength(1) })
	Attribute("stage", String, "Current high-level work phase.", func() {
		Enum("discovering", "designing", "reviewing", "building", "testing", "verifying", "fixing")
	})
	Attribute("headline", String, "One plain-English sentence describing the work in the reported checklist.", func() {
		MinLength(1)
		MaxLength(120)
		Pattern(nonBlank)
	})
	Attribute("next_step", String, "Optional short note describing what the agent plans to do next or what it is waiting on.", func() {
		MinLength(1)
		MaxLength(120)
		Pattern(nonBlank)
	})
	Attribute("steps", ArrayOf(ProgressStep), "Ordered checklist of up to eight steps for the reported work.", func() {
		MaxLength(8)
	})
	Attribute("milestones", ArrayOf(ProgressMilestone), "Server-owned milestone rows Highbay derived from saved state for this exact assignment when the checklist was read. Empty when no milestone binds to this assignment; never accepted from report_progress input.")
	Attribute("updated_at", String, "UTC timestamp recorded by Highbay when this progress update was accepted.", func() {
		Format(FormatDateTime)
	})
	Required("stage", "headline", "updated_at")
})

// RoleDetails describes one registered role's identity and observed session.
var RoleDetails = Type("RoleDetails", func() {
	Description("Identity, observed terminal ownership, assignment and progress of one registered role.")
	Attribute("role", String, "Registered role.", projectAgentRole)
	Attribute("service_key", String, "Assigned service slice key when a multi-service builder worker is bound to one service.", func() {
		MinLength(1)
	})
	Attribute("handle", String, "Registered Chorus handle.")
	Attribute("has_terminal", Boolean, "True when this role has a managed or attached herdr-core terminal that can be opened in the browser workspace.")
	Attribute("terminal_managed", Boolean, "True when has_terminal is a terminal Highbay started and manages interactively; false when has_terminal is a session the user started outside Highbay (observed passively) or when has_terminal is false.")
	Attribute("state_since", String, "UTC time of the latest observed session transition, when known. Highbay uses the terminal's recorded time or the time it received the transition in the live stream.", func() {
		Format(FormatDateTime)
	})
	Attribute("assignment", String, "unread when this worker owes an assignment read; nothing_owed when it has work and owes no read; no_work when the open build needs nothing from it; unknown when assignments could not be read. The guide has no assignments (no_work).", func() {
		Enum("unread", "nothing_owed", "no_work", "unknown")
	})
	Attribute("choice", SavedAgentChoice, "The role's saved model and permission preference, when saved.")
	Attribute("attached_client", String, "Coding-agent client observed for a session the person attached, when known.", func() {
		Enum("claude", "codex", "antigravity", "cursor", "opencode")
	})
	Attribute("launched", ManagedAgentLaunch, "Options used to start this live managed terminal, when observed. Absent for a user-attached session.")
	Attribute("active_change_id", String, "Saved change the role is currently working on, when Highbay knows it.")
	Attribute("activity", String, "Latest observed work step for an active role, when Highbay knows it.")
	Attribute("activity_since", String, "UTC time when Highbay started the operation described by activity, when known.", func() {
		Format(FormatDateTime)
	})
	Attribute("observed_activity", String, "Short description from the working role's live terminal status or foreground process name. Omitted when the terminal reports no displayable activity.", func() {
		MinLength(1)
		MaxLength(120)
		Pattern(nonBlank)
	})
	Attribute("channel_read_seq", Int, "Highest project-channel message sequence number Chorus reports this role has read, when known.", func() {
		Minimum(0)
	})
	Attribute("progress", TeamRoleProgress, "Last checklist this role's program reported, present while Highbay sees the role working or waiting between turns of the assignment the checklist belongs to. Activity shows other reports as dated history.")
	Attribute("milestones", ArrayOf(ProgressMilestone), "Server-owned milestone rows Highbay derived from saved state for this role's exact current assignment, shown whether or not the role has reported progress. Empty when no milestone binds to the assignment.")
	Required("role", "handle", "has_terminal", "terminal_managed", "assignment")
})

// RoleStatus is the CLI's compact projection of the shared agent state.
var RoleStatus = Type("RoleStatus", func() {
	Extend(RoleDetails)
	Description("An agent's current state for the project status command.")
	Attribute("state", String, "Current state of this agent, derived from its observed session and saved work.", func() { MinLength(1) })
	Required("state")
})

// RoleAvailability identifies the session that can act for a project role.
var RoleAvailability = Type("RoleAvailability", String, func() {
	Description("Running means Highbay manages a live agent. Connected means an attached session is reachable and the user controls it there. Stopped means the role can be started when eligible. Unknown means Highbay could not confirm the role's availability.")
	Enum("running", "connected", "stopped", "unknown")
})

// ReviewDelivery is what Highbay currently observes of the Skeptic's ability
// to receive review notices in Project channel.
var ReviewDelivery = Type("ReviewDelivery", String, func() {
	Description("Subscribed means Chorus lists the Skeptic in Project channel and any managed terminal is verified. Joining means Highbay positively observes this managed Skeptic launch starting in its first turn with no competing live connection in Project channel. Unknown means Highbay's terminal or Chorus observation is unavailable, so delivery cannot be checked. Unconfirmed means both observations are healthy and the Skeptic is not subscribed or joining.")
	Enum("subscribed", "joining", "unknown", "unconfirmed")
})

// TeamRoleState adds the role's availability to its observed activity.
var TeamRoleState = Type("TeamRoleState", func() {
	Extend(RoleDetails)
	Attribute("state", String, "Raw session observation used by Highbay to derive agent_state.", func() {
		Enum("not_started", "ended", "starting", "needs_you", "working", "waiting", "error", "unknown")
	})
	Attribute("attention", String, "Kind of block reported by the terminal, or none when it did not report a block.", func() {
		Enum("none", "permission", "question", "auth", "unknown")
	})
	agentState()
	agentLaunchAction()
	Attribute("managed_terminal_ids", ArrayOf(String, func() { MinLength(1) }), "Observed terminals Highbay started that still hold this role. The page sends this list back to authorize ending those sessions. Empty when none hold the role.", func() {
		Meta("struct:field:name", "ManagedTerminalIDs")
	})
	Required("state", "attention", "agent_state", "launch_action", "managed_terminal_ids")
	Description("Current availability, terminal, activity, and assignment of one registered project role.")
	Attribute("availability", RoleAvailability, "Current session available to act for this role, used to offer start, restart, or reconnect guidance.")
	Attribute("review_delivery", ReviewDelivery, "Whether a registered Skeptic can receive review notices in Project channel. Absent for other roles.")
	Attribute("first_turn_without_tools", Boolean, "Whether a running managed role finished its first assigned turn before making an admitted Highbay tool call. A later tool call clears this observation.")
	Required("availability", "first_turn_without_tools")
})

// TeamSnapshot is rebuilt in memory from the project registry, herdr-core, and Chorus.
var TeamSnapshot = Type("TeamSnapshot", func() {
	Description("Current project team roles, saved CLI choices, dismissed notices, and Chorus connectivity.")
	Attribute("team", String, "Stable Chorus swarm name for this project.")
	Attribute("channel", String, "Primary Chorus #channel for this project.")
	Attribute("roles", ArrayOf(TeamRoleState), "Registered roles in Architect, Skeptic, Builder, Tester, and Test repair order; empty before registration.")
	Attribute("recent_messages", ArrayOf(TeamMessage), "Up to five newest messages in the project's primary Chorus channel, oldest first. Empty before any channel message.", func() { MaxLength(5) })
	Attribute("conversation_version", String, "Opaque version of the observed Chorus view. A change can prompt a new full conversation read.", func() { MinLength(1) })
	Attribute("saved_choices", MapOf(String, SavedAgentChoice, roleAgentChoices), "Saved client choices by role.")
	Attribute("max_parallel_builders", Int, "Maximum number of Builder terminals a new build may use.", func() {
		Minimum(1)
		Maximum(4)
	})
	Attribute("dismissed_notices", ArrayOf(String, func() { Enum("single_agent_family") }), "Dismissed project notices.")
	Attribute("chorus_status", String, "Whether Highbay's local Chorus connection is healthy.", func() {
		Enum("connected", "unavailable")
	})
	Required("team", "channel", "roles", "recent_messages", "saved_choices", "max_parallel_builders", "dismissed_notices", "chorus_status")
})

// TeamMessageMention maps one @handle mention in a TeamMessage to its project role.
var TeamMessageMention = Type("TeamMessageMention", func() {
	Description("One @handle token in a TeamMessage resolved by the project server to its team role.")
	Attribute("handle", String, "Exact Chorus handle mentioned after '@' in text.", func() { MinLength(1) })
	Attribute("role", String, "Project role of the mentioned handle for UI presentation.", func() {
		Enum("you", "guide", "skeptic", "builder", "test_writer", "test_repair", "legacy_cleanup", "service")
	})
	Attribute("service_key", String, "Assigned service key when the mentioned handle is a service-scoped Builder.")
	Required("handle", "role")
})

// TeamMessageRef identifies one observed Chorus message by target, sequence number,
// and millisecond send timestamp.
var TeamMessageRef = Type("TeamMessageRef", func() {
	Description("Identity of one observed Project channel message. Highbay compares channel, seq, and sent_at_ms (Chorus's millisecond send timestamp) so channel recreations posted in any later millisecond are rejected rather than matched by sequence number alone.")
	Attribute("channel", String, "Chorus target (#channel or @handle) carrying the message.", func() {
		Pattern("^(#|@)[A-Za-z0-9][A-Za-z0-9_-]{0,31}$")
	})
	Attribute("seq", Int, "Monotonic sequence number of the message within channel.", func() {
		Minimum(1)
	})
	Attribute("sent_at_ms", Int64, "Unix timestamp in milliseconds recorded by Chorus when the message was posted.", func() {
		Minimum(0)
	})
	Required("channel", "seq", "sent_at_ms")
})

// ProjectSubject identifies a question about the whole project rather than one saved change.
var ProjectSubject = Type("ProjectSubject", func() {
	Description("The whole project, used as the subject of a person question that is not about one saved change.")
})

// PersonQuestionSubject is what a person question is about: one saved change, or the whole project.
var PersonQuestionSubject = Type("PersonQuestionSubject", func() {
	Description("What a person question is about: one saved change named by its change_id, or the whole project.")
	OneOf("subject", "Exactly one subject: a saved change, or the whole project.", func() {
		TypeName("QuestionSubject")
		Attribute("change_id", String, "Saved change the question is about.", func() { MinLength(1) })
		Attribute("project", ProjectSubject)
	})
	Required("subject")
})

// PersonQuestionAnswer is one person's answer to an agent's question, delivered to the asking agent.
var PersonQuestionAnswer = Type("PersonQuestionAnswer", func() {
	Description("The person's answer to one agent question, carried in the asking agent's next work-read, ask_person, or withdraw_question result.")
	Attribute("question_id", String, "Saved person question this answer settles.", func() { MinLength(1) })
	Attribute("question", String, "The exact question the agent asked.")
	Attribute("answer", String, "The person's exact answer text.")
	Attribute("answered_at", String, "When the person sent the answer.", func() { Format(FormatDateTime) })
	Required("question_id", "question", "answer", "answered_at")
})

// PersonQuestionRequest is one open agent question awaiting the project owner's response.
var PersonQuestionRequest = Type("PersonQuestionRequest", func() {
	Description("One open question an agent asked the project owner with ask_person. Highbay shows it in Needs you until the person answers, dismisses, or the asker withdraws it.")
	Attribute("question_id", String, "Saved person question identifier; dismiss_person_question and withdraw_question take it.")
	Attribute("role", String, "Project role that asked the question.", projectAgentRole)
	Attribute("handle", String, "Chorus handle that asked the question.")
	Attribute("service_key", String, "The agent's assigned service when a Builder asked from a service slice.")
	Attribute("subject", PersonQuestionSubject, "Saved change or whole project the question is about.")
	Attribute("question", String, "The exact question the agent asked, with none of its context: Needs you shows this text.")
	Attribute("context", String, "The saved Markdown background shown with the question in the asking agent’s Activity. Empty when the agent provided none.")
	Attribute("message", TeamMessageRef, "Exact Project channel service post carrying the context and the question.")
	Attribute("asked_at", String, "When the agent asked the question.", func() { Format(FormatDateTime) })
	Required("question_id", "role", "handle", "subject", "question", "context", "message", "asked_at")
})

// AskPersonPayload is one agent's question to the project owner.
var AskPersonPayload = Type("AskPersonPayload", func() {
	Description("One question an agent asks the project owner, with any background it needs. Highbay saves both parts, posts the context (when any) and then the question to Project channel, and shows only the question in Needs you. The Architect supplies subject; every other role leaves it absent and Highbay derives it from the role's assignment.")
	Attribute("question", String, "The question the person must answer, in Markdown, with no background before it: Needs you shows exactly this text. One short decision, at most 300 characters; for example: \"Should expired drafts be archived or deleted?\" Background belongs in context.", func() {
		MinLength(1)
		MaxLength(300)
		Pattern(nonBlank)
	})
	Attribute("context", String, "Background the person needs before the question, in Markdown, posted before the question in Project channel and never shown in Needs you. Empty string when the question needs none. At its 3698-character maximum, context plus a maximum question and their blank-line separator exactly fill one 4000-character Project channel post.", func() {
		MaxLength(3698)
	})
	Attribute("subject", PersonQuestionSubject, "What the question is about. Required from the Architect; refused from every other role, whose subject Highbay derives.")
	Required("question", "context")
})

// AskPersonResult reports one saved person question and the answers awaiting the asking agent.
var AskPersonResult = Type("AskPersonResult", func() {
	Description("The saved person question ask_person just posted, plus every answer to this asking agent's earlier questions that no earlier result delivered.")
	Attribute("question_id", String, "Saved person question identifier; withdraw_question takes it.")
	Attribute("subject", PersonQuestionSubject, "Saved change or whole project the question is about, as Highbay recorded it.")
	Attribute("message", TeamMessageRef, "Exact Project channel service post carrying the question.")
	Attribute("answers", ArrayOf(PersonQuestionAnswer), "Answers to this agent's earlier questions, each delivered once; empty when none await delivery.")
	Required("question_id", "subject", "message", "answers")
})

// WithdrawQuestionPayload identifies one open person question to withdraw.
var WithdrawQuestionPayload = Type("WithdrawQuestionPayload", func() {
	Description("Withdraw one of the calling agent's own open person questions because the answer is no longer needed.")
	Attribute("question_id", String, "Saved person question to withdraw.", func() { MinLength(1) })
	Attribute("reason", String, "Short reason the question no longer needs the person's answer.", func() {
		MinLength(1)
		MaxLength(160)
		Pattern(nonBlank)
	})
	Required("question_id", "reason")
})

// WithdrawQuestionResult reports one withdrawn person question and the answers awaiting the asking agent.
var WithdrawQuestionResult = Type("WithdrawQuestionResult", func() {
	Description("The withdrawn person question, plus every answer to this asking agent's earlier questions that no earlier result delivered.")
	Attribute("question_id", String, "Saved person question identifier that was withdrawn.")
	Attribute("answers", ArrayOf(PersonQuestionAnswer), "Answers to this agent's questions, each delivered once; empty when none await delivery.")
	Required("question_id", "answers")
})

// TeamMessage is one structured message in the project's Chorus conversation.
var TeamMessage = Type("TeamMessage", func() {
	Description("One message in the project's Chorus channel or direct-message thread.")
	Attribute("id", String, "Unique message key combining target and sequence (for example #ops-8f3a1c902b4e:12).")
	Attribute("target", String, "Chorus target (#channel or @handle) carrying this message.")
	Attribute("seq", Int, "Monotonic sequence number within target.", func() { Minimum(1) })
	Attribute("sender", String, "Chorus handle of the sender.")
	Attribute("sender_role", String, "Project role of the sender for UI presentation.", func() {
		Enum("you", "guide", "skeptic", "builder", "test_writer", "test_repair", "legacy_cleanup", "service", "peer")
	})
	Attribute("model", String, "Reported model or participant kind (for example human, service, or model name).")
	Attribute("text", String, "Markdown message text.")
	Attribute("mentions", ArrayOf(TeamMessageMention), "Project handles mentioned with '@handle' in text, in order of first appearance.")
	Attribute("reply_to", Int, "Optional sequence number in target that this message replies to.", func() { Minimum(1) })
	OneOf("recipient", "Whom the message addresses, as Chorus wakes its readers: in a channel, every handle its text mentions, everyone for @all, and the author of the message it replies to, even after that message is no longer retained; in a direct-message thread, the thread's owner. The sender, the person, Highbay and its role service senders do not count, and a handle the project does not know does.", func() {
		TypeName("MessageRecipient")
		Attribute("one", String, "Exact handle of the only participant the message addresses.", func() { MinLength(1) })
		Attribute("several", SeveralRecipients)
		Attribute("none", NoRecipient)
	})
	Attribute("sent_at_ms", Int64, "Unix timestamp in milliseconds when Chorus recorded the message.")
	Attribute("incoming_generation", String, "Chorus stream generation, included on retained posts by someone other than the person while Highbay's Chorus observation is connected. Service and system notices are excluded. The target, generation, and sequence identify what the person can mark seen after displaying this message. Absence cannot advance that position.", func() {
		MinLength(1)
		MaxLength(128)
	})
	Required("id", "target", "seq", "sender", "sender_role", "text", "mentions", "recipient", "sent_at_ms")
})

// ConversationActivity identifies the latest readable incoming post in each
// target displayed in Project channel.
var ConversationActivity = Type("ConversationActivity", func() {
	Description("The project's channel and the messages sent directly to the person, as observed together in Chorus. A page compares each position with what the person has seen in that target and stream generation.")
	Attribute("channel", ConversationPosition, "Project channel and its latest retained, readable incoming position.")
	Attribute("inbox", ConversationPosition, "The Chorus target holding messages sent directly to the person, and its latest retained, readable incoming position.")
	Required("channel", "inbox")
})

// ConversationPosition names a Chorus target and the latest incoming message
// the person can read there, if any.
var ConversationPosition = Type("ConversationPosition", func() {
	Description("The newest readable incoming message in a Chorus target. Zero means the current view has no such message.")
	Attribute("target", String, "Exact Chorus #channel or @handle address.", func() {
		Pattern("^(#|@)[A-Za-z0-9][A-Za-z0-9_-]{0,31}$")
	})
	Attribute("generation", String, "Chorus stream generation, required whenever latest_incoming_seq is positive. Absent when the current view does not identify the stream, which gives no evidence of a replacement.", func() {
		MinLength(1)
		MaxLength(128)
	})
	Attribute("latest_incoming_seq", Int, "Sequence of the latest retained, readable post by someone other than the person, excluding service and system notices. Zero when the observed target has no such post.", func() {
		Minimum(0)
	})
	Required("target", "latest_incoming_seq")
})

// SeveralRecipients means a message addresses more than one participant.
var SeveralRecipients = Type("SeveralRecipients", func() {
	Description("The message addresses more than one participant, or everyone through @all, so no single reader's position tells whether it was read.")
})

// NoRecipient means a message addresses no participant.
var NoRecipient = Type("NoRecipient", func() {
	Description("The message mentions no one and replies to no one other than its sender, the person or Highbay.")
})

// UnrecordedPersonAnswer returns the posted reply when the answer could not be saved.
var UnrecordedPersonAnswer = Type("UnrecordedPersonAnswer", func() {
	Description("Chorus saved the person's reply to a question, but Highbay could not save the answer for the asker. The browser clears the sent draft and shows the posted reply with the error.")
	Attribute("name", String, "Error name.", func() { Meta("struct:error:name") })
	Attribute("message", String, "Which part of sending the reply succeeded and which part failed.")
	Attribute("posted_message", TeamMessage, "The reply saved to Project channel, including its position in the conversation.")
	Required("name", "message", "posted_message")
})

// TeamConversation is the browser workspace's live Chorus conversation snapshot.
var TeamConversation = Type("TeamConversation", func() {
	Description("Ordered messages and pinned collaboration manifest for the project's Chorus team.")
	Attribute("team", String, "Stable Chorus swarm name.")
	Attribute("channel", String, "Primary Chorus #channel.")
	Attribute("chorus_status", String, "Whether Chorus responded to the latest conversation read.", func() {
		Enum("connected", "unavailable")
	})
	Attribute("pin", TeamMessage, "Pinned collaboration manifest in the primary #channel when set.")
	Attribute("messages", ArrayOf(TeamMessage), "Chronological messages across the project's #channel and @you direct messages.")
	Required("team", "channel", "chorus_status", "messages")
})

// ChangeRevisionRef identifies an existing Change Card revision the user wants revised in free form.
var ChangeRevisionRef = Type("ChangeRevisionRef", func() {
	Description("Existing Change Card and latest request_revision that the user is asking the guide to update with revise_change.")
	Attribute("change_id", String, "Change Card identifier being revised.", func() { MinLength(1) })
	Attribute("request_revision", String, "Latest request_revision visible in the browser workspace.", func() { MinLength(1) })
	Required("change_id", "request_revision")
})

// DraftAmbiguityAnswers carries the user's chosen ambiguity answers when asking the guide to make the draft implement them.
var DraftAmbiguityAnswers = Type("DraftAmbiguityAnswers", func() {
	Description("The answers the user currently chooses for the latest revision of a Change Card, sent when at least one of them needs the guide (the user's own text, or an option other than the question's draft_option) or takes such a request back. Highbay records them on the change, reports them back as draft_answers and pending_answers, and refuses a revise_change that does not implement the pending ones or that keeps a question without accepting its recorded answer.")
	Attribute("change_id", String, "Change Card identifier being revised.", func() { MinLength(1) })
	Attribute("request_revision", String, "request_revision of the change's latest revision, which the answers are for: the proposed revision's when one waits, otherwise the card's own.", func() { MinLength(1) })
	Attribute("answers", MapOf(String, String, func() {
		Elem(func() { Pattern(nonBlank) })
	}), "Map of ambiguity question ID to the user's answer: one of the question's options, or the user's own text; at least one. Each value replaces the answer recorded earlier for that question on this revision.")
	Required("change_id", "request_revision", "answers")
})

// ArchitectureElementRef identifies a C4 diagram element the user is asking about or changing.
var ArchitectureElementRef = Type("ArchitectureElementRef", func() {
	Description("Selected C4 architecture element referenced by the user's message to the guide.")
	Attribute("change_id", String, "Change Card identifier when viewing a specific card's architecture.")
	Attribute("element_id", String, "Stable C4 model element identifier.", func() { MinLength(1) })
	Attribute("element_name", String, "Human-readable C4 element label.", func() { MinLength(1) })
	Required("element_id", "element_name")
})

// StoryFlowRef identifies a Story flow referenced by the user's message to the guide.
var StoryFlowRef = Type("StoryFlowRef", func() {
	Description("Selected Story and flow referenced by the user's message to the guide.")
	Attribute("change_id", String, "Change Card identifier when viewing a saved card's Story.")
	Attribute("story", String, "Story name.", func() { MinLength(1) })
	Attribute("flow_key", String, "Optional flow key within the Story.")
	Required("story")
})

// DesignNoteReference identifies the design item a person is writing about.
var DesignNoteReference = Type("DesignNoteReference", func() {
	Description("The design item the person is writing about. The workspace supplies this as plain context for the Architect to read alongside the person's own words. It does not grant permission to act on the item.")
	Attribute("reference", String, "The saved version and exact row or path the person was reading, including its keys or address when needed.", func() {
		MinLength(1)
		MaxLength(16000)
		Pattern(nonBlank)
	})
	Attribute("quotation", String, "The original wording shown to the person or the passage they selected for sharing. Empty when the reference identifies the subject on its own.", func() {
		MaxLength(16000)
	})
	Required("reference", "quotation")
})

// TeamMessageAttachment carries one user-attached file or screenshot uploaded from the browser composer.
var TeamMessageAttachment = Type("TeamMessageAttachment", func() {
	Description("User-attached file or screenshot uploaded with a browser conversation message and saved to the project's isolated attachment folder so coding agents can read it directly.")
	Attribute("name", String, "Original file name shown in the conversation and used to derive the saved file name.", func() {
		MinLength(1)
		MaxLength(120)
		Pattern(nonBlank)
	})
	Attribute("media_type", String, "MIME media type reported by the browser (for example image/png, text/markdown, or application/pdf).", func() {
		MinLength(1)
		MaxLength(120)
		Pattern(nonBlank)
	})
	Attribute("data", Bytes, "Raw file bytes (up to 5 MiB per attachment).", func() {
		MinLength(1)
		MaxLength(5242880)
	})
	Required("name", "media_type", "data")
})

// LiveTargetTrialRef identifies the candidate the owner asks a Builder to run or exercise.
var LiveTargetTrialRef = Type("LiveTargetTrialRef", func() {
	Description("The exact candidate named in a trial request, and the selected service when the owner names one.")
	Attribute("target_id", BuildTargetID, "The target that assembled the candidate when it belongs to a build target.")
	Attribute("candidate_commit", String, "Full commit ID of the candidate to run or exercise.", func() { Pattern("^([0-9a-f]{40}|[0-9a-f]{64})$") })
	Attribute("service_key", String, "Service the owner chose when asking about one service.", func() { MinLength(1) })
	Required("candidate_commit")
})

// VerificationFailureReply names the check and repair assignment the person saw.
var VerificationFailureReply = Type("VerificationFailureReply", func() {
	Description("Addresses a Project channel post to the Builder repairing a particular public failed check. Highbay verifies the current assignment and derives the quoted text from the saved result.")
	Attribute("run_id", String, "Identifier of the saved verification attempt.", func() { MinLength(1) })
	Attribute("check", VerificationCheckLocation, "Check the person is replying to.")
	Attribute("builder", VerificationRepairBuilder, "Repair assignment the person saw when opening their reply.")
	Required("run_id", "check", "builder")
})

// SendTeamMessagePayload is the user's browser request to message the team or a specific role.
var SendTeamMessagePayload = Type("SendTeamMessagePayload", func() {
	Description("User-authored message posted from the browser workspace to the project's Chorus channel. Address it with a recipient, a role mention or a reply to a message from a present agent. A plain team message goes to the Architect.")
	Attribute("to", String, "Recipient target: team posts to the primary #channel; guide, skeptic, builder, or test_writer mentions that role in the primary #channel.", func() {
		Enum("team", "guide", "skeptic", "builder", "test_writer")
		Default("guide")
	})
	Attribute("service_key", String, "Optional service slice key when targeting a specific multi-service builder worker.", func() {
		MinLength(1)
	})
	Attribute("text", String, "Plain-English or Markdown message text. Use @Architect, @Skeptic, @Tester, @Builder, @Builder(service_key), @Test repair, @Legacy cleanup, or an exact handle to address a project role. Worker role names address the current worker when sent. @all addresses the channel's agents. Text may be empty when at least one attachment is supplied.", func() {
		MaxLength(3500)
	})
	Attribute("reply_to", Int, "Optional sequence number in the primary #channel being replied to.", func() { Minimum(1) })
	Attribute("guide_choice", RoleAgentChoice, "Optional coding-agent CLI selection used if Highbay starts a missing guide for this message.")
	Attribute("attachments", ArrayOf(TeamMessageAttachment), "Optional files or screenshots attached by the user from the browser composer.", func() {
		MaxLength(5)
	})
	OneOf("context", "Optional structured workspace context formatted into the Chorus message by the server.", func() {
		TypeName("TeamMessageSubject")
		Attribute("refine_change", ChangeRevisionRef)
		Attribute("revise_answers", DraftAmbiguityAnswers)
		Attribute("architecture_element", ArchitectureElementRef)
		Attribute("story_flow", StoryFlowRef)
		Attribute("design_note", DesignNoteReference)
		Attribute("live_target", LiveTargetTrialRef)
		Attribute("verification_failure", VerificationFailureReply)
	})
	Required("to", "text")
})

// TerminalTicketResult is a short-lived single-use credential authorizing one WebSocket terminal upgrade.
var TerminalTicketResult = Type("TerminalTicketResult", func() {
	Description("Single-use short-lived ticket passed on the attach_role_terminal WebSocket upgrade query.")
	Attribute("ticket", String, "Opaque single-use ticket valid for at most 30 seconds.", func() { MinLength(16) })
	Attribute("terminal_id", String, "Address of the terminal the ticket opens, so the workspace can verify the observed session.", func() { MinLength(1) })
	Attribute("expires_at", String, "UTC expiration timestamp of the ticket.", func() { Format(FormatDateTime) })
	Required("ticket", "terminal_id", "expires_at")
})

// TerminalResize carries terminal grid dimensions in columns and rows.
var TerminalResize = Type("TerminalResize", func() {
	Description("Terminal viewport dimensions in character cells.")
	Attribute("cols", Int, "Terminal width in columns.", func() { Minimum(20); Maximum(500) })
	Attribute("rows", Int, "Terminal height in rows.", func() { Minimum(5); Maximum(250) })
	Required("cols", "rows")
})

// TerminalClosed reports why an attached herdr-core terminal stream ended.
var TerminalClosed = Type("TerminalClosed", func() {
	Description("Reason a herdr-core terminal attach stream ended, including process exit code or signal when finished.")
	Attribute("reason", String, "Stream end reason reported by herdr-core (for example detached, exited, killed, or lost).")
	Attribute("exit_code", Int, "Process exit status when the terminal process exited normally.", func() { Minimum(0); Maximum(255) })
	Attribute("signal", Int, "Terminating signal number when the terminal process was ended by a signal.", func() { Minimum(1); Maximum(255) })
	Required("reason")
})

// TerminalInputFrame carries raw terminal input bytes typed by the user.
var TerminalInputFrame = Type("TerminalInputFrame", func() {
	Description("Raw UTF-8 or escape-sequence bytes typed by the user in xterm.js.")
	Attribute("data", Bytes, "Raw terminal input bytes.")
	Required("data")
})

// TerminalFocusFrame carries browser terminal focus state changes.
var TerminalFocusFrame = Type("TerminalFocusFrame", func() {
	Description("Browser terminal focus change.")
	Attribute("focused", Boolean, "Whether the browser terminal currently holds focus.")
	Required("focused")
})

// TerminalCreditFrame replenishes the herdr-core stream's 256 KiB flow-control window.
var TerminalCreditFrame = Type("TerminalCreditFrame", func() {
	Description("Byte count rendered by xterm.js, replenishing the herdr-core stream's 256 KiB flow-control window.")
	Attribute("bytes", Int, "Number of output bytes consumed by xterm.js.", func() { Minimum(1); Maximum(16777216) })
	Required("bytes")
})

// TerminalOutputFrame carries raw PTY output bytes emitted by herdr-core.
var TerminalOutputFrame = Type("TerminalOutputFrame", func() {
	Description("Raw VT output bytes emitted by herdr-core for xterm.js.")
	Attribute("data", Bytes, "Raw terminal output bytes.")
	Required("data")
})

// TerminalClientFrame is one browser-to-server frame on the terminal WebSocket.
var TerminalClientFrame = Type("TerminalClientFrame", func() {
	Description("Client-to-server WebSocket message carrying user keystrokes, viewport resize, focus state, or flow-control credit.")
	OneOf("client_frame", "Exactly one client terminal event.", func() {
		TypeName("TerminalClientEvent")
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "kind")
		Attribute("input", TerminalInputFrame)
		Attribute("resize", TerminalResize)
		Attribute("focus", TerminalFocusFrame)
		Attribute("credit", TerminalCreditFrame)
	})
	Required("client_frame")
})

// TerminalServerFrame is one server-to-browser frame on the terminal WebSocket.
var TerminalServerFrame = Type("TerminalServerFrame", func() {
	Description("Server-to-client WebSocket message carrying raw PTY output bytes, external grid resizes, or stream termination.")
	OneOf("server_frame", "Exactly one server terminal event.", func() {
		TypeName("TerminalServerEvent")
		Meta("oneof:json:flatten")
		Meta("oneof:type:field", "kind")
		Attribute("output", TerminalOutputFrame)
		Attribute("resize", TerminalResize)
		Attribute("closed", TerminalClosed)
	})
	Required("server_frame")
})

// teamMethods exposes browser-only team management, Chorus conversation, and live terminal streaming.
func teamMethods() {
	Method("get_team", func() {
		Description("Read the project's registered agent roles and current herdr-core terminal, Chorus liveness, and unread-assignment facts. Reading creates nothing and marks no assignment read. Only the user's browser session may call it; wait_for_changes covers this snapshot.")
		Result(TeamSnapshot)
		HTTP(func() {
			GET("/team")
			Response(StatusOK)
		})
	})
	Method("get_team_conversation", func() {
		Description("Read the project's Chorus conversation messages and active pin for the browser workspace. Only the user's browser session may call it; wait_for_changes advances whenever new Chorus messages arrive.")
		Result(TeamConversation)
		HTTP(func() {
			GET("/team/conversation")
			Response(StatusOK)
		})
	})
	Method("send_team_message", func() {
		Description("Post a message from the user in the browser workspace to the project's Chorus channel. Highbay resolves role mentions to registered handles and addresses a plain team message to the Architect when it does not reply to a present agent. Highbay starts a missing Architect when addressed or when the user writes @all. It starts a missing Skeptic when directly addressed, or when a registered Skeptic is included in @all. Attached files and screenshots are saved in the project's isolated attachment folder for coding agents to read. A verification_failure context addresses only the Builder who still owns the repair assignment and quotes the public failed check from the named run. A revise_answers context has its answers checked against the change's latest revision, and once the message is posted Highbay records them on that revision, each replacing the answer recorded earlier for its question, so get_change reports them as draft_answers and pending_answers and revise_change is held to them; on an agreed revision an answer equal to the confirmed one is recorded only when it replaces a recorded answer. A message that cannot be posted records nothing. Such messages are handled one at a time.")
		Payload(SendTeamMessagePayload)
		Result(TeamMessage)
		Error("team_unavailable", ErrorResult, "Highbay could not check the chosen client's launch options, accept the message in Chorus, or start the addressed design agent.")
		Error("delivery_unknown", ErrorResult, "Highbay sent the request to Chorus and could not confirm whether it posted. Check Project channel before sending again.")
		Error("answer_not_recorded", UnrecordedPersonAnswer, "Chorus accepted the reply to a person question, but Highbay could not save it as the answer.")
		Error("not_found", ErrorResult, "A revise_answers context names a change_id with no Change Card.")
		Error("conflict", ErrorResult, "The person question was already answered or was closed during this send, or a verification check no longer has the repair assignment the person saw. A revise_answers context may also name a request_revision that is not the change's latest revision, or another revision may have become latest during the post, in which case the message was sent and no answer was recorded.")
		Error("unprocessable", ErrorResult, "The message lacks text or an attachment, a design note lacks the person's words, the selected guide client cannot launch, a worker recipient or mention does not identify one worker, the composed message exceeds its limit (4,000 characters, or Chorus's 16,000 characters for a design note, answers to saved questions or a verification reply), an authoring or design note context targets someone other than the Architect, a verification reply supplies a second recipient or subject, or a revise_answers context answers no question or a question the revision does not ask.")
		HTTP(func() {
			POST("/team/messages")
			Response(StatusCreated)
			Response("team_unavailable", StatusServiceUnavailable)
			Response("delivery_unknown", StatusBadGateway)
			Response("answer_not_recorded", StatusInternalServerError)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
		})
	})
	Method("dismiss_person_question", func() {
		Description("Silently dismiss one open person question from Needs you without posting to Chorus or waking any agent. The question's Project channel post stays readable; the asking agent can still withdraw it. Only the user's browser session may call it.")
		Payload(func() {
			Attribute("question_id", String, "Saved person question to dismiss.", func() { MinLength(1) })
			Required("question_id")
		})
		Error("not_found", ErrorResult, "No open or dismissed person question has this question_id; answered and withdrawn questions are already settled.")
		Error("conflict", ErrorResult, "The person already answered this question, so there is nothing to dismiss.")
		Error("team_unavailable", ErrorResult, "The dismissal could not be saved.")
		HTTP(func() {
			POST("/team/questions/{question_id}/dismiss")
			Param("question_id")
			Response(StatusNoContent)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("team_unavailable", StatusServiceUnavailable)
		})
	})
	Method("start_team_agents", func() {
		Description("Start missing project agents in herdr-core using explicit choices, otherwise saved choices and installed cross-family defaults. Never replaces a running guide. Only the user's browser session may call it.")
		Payload(func() {
			Attribute("choices", MapOf(String, RoleAgentChoice, roleAgentChoices), "Choices for missing roles; guide is accepted only when not running. Omitted and empty choices both use saved choices and installed defaults.")
		})
		Result(ProjectTeam)
		Error("team_unavailable", ErrorResult, "Highbay could not check a chosen client's launch options or prepare the team in herdr-core or Chorus.")
		Error("unprocessable", ErrorResult, "A selected client is not installed, does not support the requested options, or the supplied guide choice would replace a running guide.")
		HTTP(func() {
			POST("/team/agents")
			Response(StatusOK)
			Response("team_unavailable", StatusServiceUnavailable)
			Response("unprocessable", StatusUnprocessableEntity)
		})
	})
	Method("start_team_role", func() {
		Description("Start one eligible project role in a managed terminal. A Builder must name the service it is currently assigned. A running or attached role keeps its terminal and a stale request returns conflict.")
		Payload(func() {
			Attribute("role", String, "Role the user selected.", func() { Enum("guide", "skeptic", "builder", "test_writer") })
			Attribute("service_key", String, "Service assigned to the Builder. Required for Builder starts and omitted for other roles.", func() { MinLength(1) })
			Attribute("choice", RoleAgentChoice, "New preference for this role. Otherwise use the project's current preference or installed default.")
			Required("role")
		})
		Error("conflict", ErrorResult, "The role is already running, attached, or the worker no longer has this assignment. Read the team again.")
		Error("unprocessable", ErrorResult, "The role and service selection or the chosen client options are invalid.")
		Error("unavailable", ErrorResult, "The requested terminal did not start because launch options could not be read or herdr-core refused to start it.")
		Error("team_unavailable", ErrorResult, "Highbay could not read the assignments or confirm terminal startup.")
		HTTP(func() {
			POST("/team/roles/{role}/start")
			Param("service_key")
			Response(StatusNoContent)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
			Response("team_unavailable", StatusServiceUnavailable)
		})
	})
	Method("set_parallel_builder_limit", func() {
		Description("Save the maximum number of Builders for the next build. Already assigned workers continue on their current build.")
		Payload(func() {
			Attribute("limit", Int, "Parallel Builder maximum for future builds.", func() { Minimum(1); Maximum(4) })
			Required("limit")
		})
		Error("team_unavailable", ErrorResult, "The project could not save the new Builder limit.")
		HTTP(func() {
			PUT("/team/parallel-builders")
			Response(StatusNoContent)
			Response("team_unavailable", StatusServiceUnavailable)
		})
	})
	Method("set_team_agent_choice", func() {
		Description("Save the role's client, model and effort, or explicitly edit permissions for its selected executable. A currently running role keeps its terminal and settings.")
		Payload(func() {
			Attribute("role", String, "Project role to configure for its next launch.", func() { Enum("guide", "skeptic", "builder", "test_writer") })
			Attribute("choice", RoleAgentModel, "New model preference, or the executable selected when the permission control was edited.")
			Attribute("unattended", Boolean, "Explicit permission edit in Models: true saves unattended for the choice's executable, false saves checks_on, and the saved model stays. Omit when changing the executable, model, or effort only: the role keeps its saved permission, or project_default when it had none.")
			Required("role", "choice")
		})
		Error("conflict", ErrorResult, "The role's saved executable changed before the permission edit was applied.")
		Error("unprocessable", ErrorResult, "The choice names an unavailable client or an unsupported option.")
		Error("team_unavailable", ErrorResult, "Highbay could not check the chosen client's launch options or save the preference.")
		HTTP(func() {
			PUT("/team/roles/{role}/choice")
			Response(StatusNoContent)
			Response("conflict", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("team_unavailable", StatusServiceUnavailable)
		})
	})
	Method("restart_team_role", func() {
		Description("End the listed managed terminals still running for this role. Start one new session if no other managed terminal is live, or report that the one unlisted session was kept. Refuse when several unlisted terminals are live or the role uses a session the owner attached.")
		Payload(func() {
			Attribute("role", String, "Registered role whose managed herdr-core terminal is being restarted.", func() { Enum("guide", "skeptic", "builder", "test_writer") })
			Attribute("agent_handle", String, "Exact handle the owner selected. A stale handle cannot restart a replacement agent.", func() { Pattern("^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$") })
			Attribute("service_key", String, "Optional service slice key when restarting a specific multi-service builder worker.", func() { MinLength(1) })
			Attribute("managed_terminal_ids", ArrayOf(String, func() { MinLength(1) }), "Exact managed terminals the owner saw and authorized Highbay to end. Use an empty list when none were shown.", func() {
				Meta("struct:field:name", "ManagedTerminalIDs")
			})
			Attribute("choice", RoleAgentModel, "Optional model preference to use and save when a new terminal starts. The role's saved permission choice still applies.")
			Required("role", "agent_handle", "managed_terminal_ids")
		})
		Result(func() {
			Attribute("outcome", String, "Whether Highbay launched a new session using the selected choice or kept an unlisted session without saving the choice.", func() { Enum("launched", "kept_running") })
			Required("outcome")
		})
		Error("conflict", ErrorResult, "The selected agent changed, more than one unlisted terminal is still live, or Highbay could not confirm the Skeptic stopped. Refresh the role before confirming another restart.")
		Error("role_not_running", ErrorResult, "The requested role is attached to an external non-managed session rather than a managed herdr-core terminal.")
		Error("unprocessable", ErrorResult, "The selected coding-agent client is not installed or does not support the requested options.")
		Error("unavailable", ErrorResult, "The replacement did not start because launch options could not be read or herdr-core refused to start it. A terminal already ended stays stopped.")
		Error("team_unavailable", ErrorResult, "Highbay could not confirm terminal state, shutdown, or startup.")
		HTTP(func() {
			POST("/team/roles/{role}/restart")
			Param("service_key")
			Response(StatusOK)
			Response("conflict", StatusConflict)
			Response("role_not_running", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("unavailable", StatusServiceUnavailable)
			Response("team_unavailable", StatusServiceUnavailable)
		})
	})
	Method("create_terminal_ticket", func() {
		Description("Mint a single-use 30-second WebSocket upgrade ticket for the live terminal of the registered agent the project owner selected.")
		Payload(func() {
			Attribute("role", String, "Registered role whose terminal is opening.", projectAgentRole)
			Attribute("agent_handle", String, "Exact handle from the selected team entry. A stale handle cannot open a replacement agent's terminal.", func() { Pattern("^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$") })
			Attribute("service_key", String, "Optional service slice key when opening a specific multi-service builder worker's terminal.", func() { MinLength(1) })
			Required("role", "agent_handle")
		})
		Result(TerminalTicketResult)
		Error("terminal_unavailable", ErrorResult, "The requested role has no live herdr-core terminal to attach, or more than one live terminal carries the agent's labels.")
		HTTP(func() {
			POST("/team/roles/{role}/terminal-ticket")
			Param("agent_handle")
			Param("service_key")
			Response(StatusCreated)
			Response("terminal_unavailable", StatusConflict)
		})
	})
	Method("attach_role_terminal", func() {
		Description("Upgrade to a bidirectional WebSocket attached to a role's live herdr-core PTY with 256 KiB credit flow control.")
		Payload(func() {
			Attribute("role", String, "Registered role whose herdr-core terminal is being attached.", projectAgentRole)
			Attribute("service_key", String, "Optional service slice key when attaching to a specific multi-service builder worker.", func() { MinLength(1) })
			Attribute("ticket", String, "Single-use ticket returned by create_terminal_ticket.", func() { MinLength(16) })
			Attribute("cols", Int, "Initial terminal width in columns.", func() { Minimum(20); Maximum(500); Default(100) })
			Attribute("rows", Int, "Initial terminal height in rows.", func() { Minimum(5); Maximum(250); Default(30) })
			Attribute("observe", Boolean, "When true, attaches read-only without changing the terminal's grid size or sending input.", func() { Default(false) })
			Required("role", "ticket")
		})
		StreamingPayload(TerminalClientFrame)
		StreamingResult(TerminalServerFrame)
		Error("terminal_unavailable", ErrorResult, "The requested role has no live herdr-core terminal to attach, or more than one live terminal carries the agent's labels.")
		Error("unprocessable", ErrorResult, "The supplied terminal ticket is expired, invalid, or already consumed.")
		HTTP(func() {
			GET("/team/roles/{role}/terminal")
			Param("service_key")
			Param("ticket")
			Param("cols")
			Param("rows")
			Param("observe")
			Response(StatusOK)
			Response("terminal_unavailable", StatusConflict)
			Response("unprocessable", StatusUnprocessableEntity)
		})
	})
	Method("list_team_installed_agents", func() {
		Description("List the owner's installed coding agents and role choices before a design or build starts. Highbay resolves executable paths without running the clients. Launch still checks the selected executable and required switches.")
		Result(func() {
			Attribute("agents", ArrayOf(InstalledAgentExecutable), "Installed coding-agent executables. Empty when none are on PATH.")
			Attribute("build_roles", ArrayOf(String, func() { Enum("builder", "test_writer") }), "Role choices for starting a build with the project's current verification settings.", func() { MinLength(1); MaxLength(2) })
			Attribute("suggested_choices", MapOf(String, RoleAgentChoice, roleAgentChoices), "Saved choices or installed defaults before checking launch switches. Empty when no suitable client is installed.")
			Required("agents", "build_roles", "suggested_choices")
		})
		Error("team_unavailable", ErrorResult, "Highbay could not read the installed coding-agent executables.")
		HTTP(func() {
			GET("/team/installed-agents")
			Response(StatusOK)
			Response("team_unavailable", StatusServiceUnavailable)
		})
	})
	Method("list_team_agent_options", func() {
		Description("List installed coding-agent executables and check their launch options when the user opens or refreshes the picker. A failed option check is reported beside the executable.")
		Result(func() {
			Attribute("agents", ArrayOf(InstalledAgentOption), "Installed coding agents.")
			Attribute("build_roles", ArrayOf(String, func() { Enum("builder", "test_writer") }), "Worker roles a new build uses with the project's current verification settings.", func() { MinLength(1); MaxLength(2) })
			Attribute("suggested_choices", MapOf(String, RoleAgentChoice, roleAgentChoices), "Choices Highbay would use for newly started roles with this installed inventory. Empty when no suitable client is installed.")
			Required("agents", "build_roles", "suggested_choices")
		})
		Error("team_unavailable", ErrorResult, "Installed coding-agent discovery could not be completed.")
		HTTP(func() {
			GET("/team/agent-options")
			Response(StatusOK)
			Response("team_unavailable", StatusServiceUnavailable)
		})
	})
	Method("dismiss_team_notice", func() {
		Description("Save the user's dismissal of one project notice without changing agent capability or startup behavior.")
		Payload(func() {
			Attribute("notice", String, "Notice to dismiss.", func() { Enum("single_agent_family") })
			Required("notice")
		})
		Error("team_unavailable", ErrorResult, "The project notice preference could not be saved.")
		HTTP(func() {
			POST("/team/notices/dismiss")
			Response(StatusNoContent)
			Response("team_unavailable", StatusServiceUnavailable)
		})
	})
	Method("report_progress", func() {
		Description("Publish the calling agent's work headline and ordered checklist for the browser workspace. Highbay derives the role and handle from authentication, binds a Builder or Tester checklist to the current assignment, and saves the last accepted report for each agent. Highbay derives server-owned milestone rows (such as accepted tests or the verification state) from saved assignment state and adds them to reads and to this result; the payload carries only the agent's own steps.")
		Tool("report_progress", "Publish a headline and ordered checklist of up to eight of your own steps so the person can follow your work in Highbay. Send the full checklist each time a step starts or finishes. Use detail or next_step when waiting for a check or dependency. A Builder or Tester keeps the last checklist between turns on the same assignment. Highbay adds milestone rows it recorded itself, such as accepted tests, a passed slice check, or verification state; list only your own work.")
		Payload(func() {
			Attribute("change_id", String, "Optional saved change identifier this work belongs to. Must identify a saved Change Card or brief owned by this caller (and for build workers, a change included in the active build).", func() { MinLength(1) })
			Attribute("stage", String, "Current high-level work phase.", func() {
				Enum("discovering", "designing", "reviewing", "building", "testing", "verifying", "fixing")
			})
			Attribute("headline", String, "One plain-English sentence describing what you are doing right now.", func() {
				MinLength(1)
				MaxLength(120)
				Pattern(nonBlank)
			})
			Attribute("next_step", String, "Optional short note describing what happens next or what you are waiting on.", func() {
				MinLength(1)
				MaxLength(120)
				Pattern(nonBlank)
			})
			Attribute("steps", ArrayOf(ProgressStep), "Full ordered checklist of up to eight steps for this turn.", func() {
				MaxLength(8)
			})
			Required("stage", "headline")
		})
		Result(TeamRoleProgress)
		Error("not_found", ErrorResult, "The supplied change_id does not match a saved Change Card or brief owned by this caller.")
		Error("unprocessable", ErrorResult, "The supplied change_id is not part of this worker's active build.")
		Error("team_unavailable", ErrorResult, "The project team is not configured to accept agent progress updates.")
		Error("architect_replaced", ErrorResult, "Highbay refused the report because the connection's program ID is missing or differs from the role's current reporting program. Any previous report remains available.")
		HTTP(func() {
			POST("/team/progress")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("team_unavailable", StatusServiceUnavailable)
			Response("architect_replaced", StatusConflict)
		})
	})
	Method("ask_person", func() {
		Description("Ask the project owner one question. Highbay derives the asking role and handle from authentication, saves the question, posts it to Project channel as a service message attributed to the asking role, and shows it in Needs you. The result names the saved question_id and carries every answer to this agent's earlier questions that no earlier result delivered, so an answer still reaches the agent when its Chorus wake was missed.")
		Tool("ask_person", "Ask the person one question you cannot decide yourself. Put only the decision itself in question (at most 300 characters): Needs you shows exactly that text. Put background the person needs first in context, posted before the question in Project channel; use an empty string when there is none. Highbay returns its question_id. The Architect supplies subject (the change_id it is about, or the project); every other role omits subject and Highbay derives it from the assignment. The person's answer arrives in Project channel and in the answers list of your next work read (get_builder_assignment, get_test_writer_assignment, get_skeptic_assignment, or take_design_update), ask_person, or withdraw_question result, whichever comes first. Do not use ask_person for a design Decision the person answers in Design; those stay in the proposal.")
		Payload(AskPersonPayload)
		Result(AskPersonResult)
		Error("not_found", ErrorResult, "The Architect's subject change_id names no saved Change Card or brief owned by the caller.")
		Error("unprocessable", ErrorResult, "The Architect supplied no subject, another role supplied a subject, or the question is blank.")
		Error("team_unavailable", ErrorResult, "The project team is not configured to accept questions, or the question could not be posted to Project channel or saved.")
		HTTP(func() {
			POST("/team/questions")
			Response(StatusCreated)
			Response("not_found", StatusNotFound)
			Response("unprocessable", StatusUnprocessableEntity)
			Response("team_unavailable", StatusServiceUnavailable)
		})
	})
	Method("withdraw_question", func() {
		Description("Withdraw one of the calling agent's own open person questions because the person no longer needs to answer it. Highbay derives the asking agent from authentication and refuses any other agent's question. The result also carries every answer to this agent's questions that no earlier result delivered.")
		Tool("withdraw_question", "Withdraw your own earlier question by its question_id when you have learned the answer elsewhere or it no longer needs asking, with a short reason. The question leaves Needs you.")
		Payload(WithdrawQuestionPayload)
		Result(WithdrawQuestionResult)
		Error("not_found", ErrorResult, "No person question with this question_id was asked by the calling agent, or it was already answered, delivered, and deleted.")
		Error("conflict", ErrorResult, "The person already answered this question, so it cannot be withdrawn.")
		Error("team_unavailable", ErrorResult, "The project team is not configured to accept withdrawals, or the withdrawal could not be saved.")
		HTTP(func() {
			POST("/team/questions/{question_id}/withdraw")
			Param("question_id")
			Response(StatusOK)
			Response("not_found", StatusNotFound)
			Response("conflict", StatusConflict)
			Response("team_unavailable", StatusServiceUnavailable)
		})
	})
}
