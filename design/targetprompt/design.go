// Package targetprompt describes how Highbay lists and edits the prompts
// registered by a live evaluation target. Each target owns its prompt state
// and validates edits before putting them into use.
package targetprompt

import (
	. "goa.design/goa/v3/dsl"
)

// nonBlankPattern matches a string with at least one character outside the
// whitespace strings.TrimSpace removes: ASCII whitespace including vertical
// tab, U+0085, U+00A0 and Unicode White_Space (U+1680, U+2000-U+200A, U+2028,
// U+2029, U+202F, U+205F, U+3000). The characters are literal, not escapes,
// because engines disagree on what \s and \u mean.
const nonBlankPattern = "[^ \t\n\v\f\r\u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]"

var _ = API("targetprompt", func() {
	Title("Live target prompts")
	Description("The operations a live target serves so Highbay can discover registered prompts and replace their text while it runs.")
	Version("1.0.0")
})

// LiveKey is the credential Highbay mints for one live target and passes to it
// through its environment.
var LiveKey = APIKeySecurity("live_key", func() {
	Description("Key Highbay minted for this live target and passed to it at start.")
})

var _ = Service("prompts", func() {
	Description("Prompts registered by this live target. An override replaces a prompt's text for callers of this process until the target exits.")
	Error("unauthorized", String, "The key is missing or is not this target's key.")

	Method("list_prompts", func() {
		Description("List the prompt IDs registered by this live target so the evaluator can route prompt edits to it. Returns an empty list when this service has no registered prompts.")
		Security(LiveKey)
		Payload(func() {
			// Missing keys reach APIKeyAuth and receive the same refusal as wrong keys.
			APIKey("live_key", "key", String, "This live target's key.")
		})
		Result(func() {
			Attribute("prompt_ids", ArrayOf(String, func() { MinLength(1) }), "IDs of prompts this process can edit.", func() {
				Meta("struct:field:name", "PromptIDs")
			})
			Required("prompt_ids")
		})
		HTTP(func() {
			GET("/prompts")
			Header("key:X-Live-Target-Key")
			Response(StatusOK)
			Response("unauthorized", StatusUnauthorized)
		})
	})

	Method("override_prompt", func() {
		Description("Replace the text of a registered prompt. The target renders the template with the prompt's registered spec before it saves it, so text that does not render is rejected and the text in use stays the same. Returns the version of the accepted text.")
		Security(LiveKey)
		Error("unknown_prompt", ErrorResult, "No prompt with this ID is registered.")
		Error("invalid_prompt", ErrorResult, "The template does not render with the prompt's registered spec.")
		Payload(func() {
			APIKey("live_key", "key", String, "This live target's key.")
			Attribute("prompt_id", String, "Registered prompt to replace.", func() {
				MinLength(1)
				Example("homes.helper.system")
			})
			Attribute("template", String, "New prompt text, as a Go text/template.", func() {
				MinLength(1)
			})
			Required("prompt_id", "template")
		})
		Result(func() {
			Attribute("prompt_id", String, "The prompt whose text was replaced.")
			Attribute("version", String, "Version of the accepted text: an opaque identifier that is not blank and has at most 256 characters.", func() {
				// At least one character that strings.TrimSpace would keep. The
				// class lists that whitespace set as literal characters, so Go,
				// JavaScript and other regular expression engines agree on it.
				Pattern(nonBlankPattern)
				// The version comes from the target's own code. Highbay keeps it
				// for as long as the target runs, shows it, and hashes it into
				// the views page's waiting value, so it is bounded here, where
				// the answer is decoded. A content digest such as
				// "sha256:<64 hex digits>" fits with room to spare.
				MaxLength(256)
			})
			Required("prompt_id", "version")
		})
		HTTP(func() {
			PUT("/prompts/{prompt_id}")
			Header("key:X-Live-Target-Key")
			Body(func() {
				Attribute("template")
			})
			Response(StatusOK)
			Response("unauthorized", StatusUnauthorized)
			Response("unknown_prompt", StatusNotFound)
			Response("invalid_prompt", StatusUnprocessableEntity)
		})
	})
})
