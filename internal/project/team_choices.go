// This file owns worker option admission and durable team preferences.
package project

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"unicode"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
)

type (
	// roleChoice is the project's persisted launch preference for one worker.
	roleChoice struct {
		Client   string  `json:"client"`
		Program  string  `json:"program"`
		Model    *string `json:"model,omitempty"`
		Thinking *string `json:"thinking,omitempty"`
		Yolo     bool    `json:"yolo"`
	}
	// roleLaunch carries the resolved client, its supported launch switches,
	// and any saved work the new terminal should open first.
	roleLaunch struct {
		choice     *genhighbay.RoleAgentChoice
		launchArgs []string
		firstTask  *roleTask
	}
	// roleTask is the instruction already assigned when a terminal starts.
	// Only a saved brief has an ID that a concurrent wake must match.
	roleTask struct {
		instruction string
		briefID     string
	}
)

// AntigravityModelSetsEffort reports whether the model ID specifies its own
// reasoning effort. Launch admits either this suffix or a separate effort flag.
func AntigravityModelSetsEffort(model string) bool {
	separator := strings.LastIndexByte(model, '-')
	if separator < 0 {
		return false
	}
	switch model[separator+1:] {
	case "low", "medium", "high", "xhigh", "max":
		return true
	default:
		return false
	}
}

// ListAgentOptions asks the installed clients for their current options on
// demand. Team snapshot reads never invoke discovery.
func (s *Server) ListAgentOptions(ctx context.Context) (*genhighbay.ListTeamAgentOptionsResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	discover := s.team.dependencies.DiscoverAgents
	if discover == nil {
		return nil, genhighbay.MakeTeamUnavailable(errors.New("coding agent discovery is unavailable"))
	}
	options, err := discover(ctx)
	if err != nil {
		return nil, genhighbay.MakeTeamUnavailable(errors.New("could not read installed coding agents"))
	}
	if options == nil {
		options = []*genhighbay.InstalledAgentOption{}
	}
	choices := s.chooseInstalledRoles([]string{"guide", "skeptic", "builder", "test_writer"}, options, nil)
	return &genhighbay.ListTeamAgentOptionsResult{Agents: options, SuggestedChoices: choices}, nil
}

// ListInstalledAgentClients reads only the client families needed to judge
// whether independent roles can use different coding agents.
func (s *Server) ListInstalledAgentClients(ctx context.Context) ([]string, error) {
	agents, err := s.installedAgents(ctx)
	if err != nil {
		return nil, err
	}
	options := installedOptions(agents)
	clients := make([]string, 0, len(options))
	for _, option := range options {
		if !slices.Contains(clients, option.Client) {
			clients = append(clients, option.Client)
		}
	}
	return clients, nil
}

// PrepareAgentChoices checks explicit preferences against installed clients.
// The returned write only locks and saves the project record. It neither
// starts an agent nor calls back into the change owner.
func (s *Server) PrepareAgentChoices(
	ctx context.Context, choices map[string]*genhighbay.RoleAgentChoice,
) (func() error, error) {
	agents, err := s.installedAgents(ctx)
	if err != nil {
		return nil, err
	}
	if err := validateAgentChoices(choices, installedOptions(agents)); err != nil {
		return nil, err
	}
	return func() error { return s.saveChoices(ctx, choices) }, nil
}

// DismissNotice remembers one known advisory for this project. A repeated
// dismissal is a successful no-op.
func (s *Server) DismissNotice(ctx context.Context, notice string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !knownNotice(notice) {
		return genhighbay.MakeUnprocessable(errors.New("unknown team recommendation"))
	}
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	record := &s.state.Record
	if slices.Contains(record.DismissedNotices, notice) {
		return nil
	}
	before := record.DismissedNotices
	record.DismissedNotices = append(slices.Clone(before), notice)
	if err := s.state.save(); err != nil {
		record.DismissedNotices = before
		return userTeamError(stateUnavailable(ctx, "dismiss_notice", s.recordWriteFailure(err)))
	}
	return nil
}

// resolveChoices validates explicit requests against the current installed
// inventory, fills each required role from its saved or installed default, and
// attaches the internal launch switches observed for each matched executable.
func (s *Server) resolveChoices(
	ctx context.Context, roster []teamRole, requested map[string]*genhighbay.RoleAgentChoice,
) (map[string]roleLaunch, error) {
	if len(roster) == 0 && len(requested) == 0 {
		return nil, nil
	}
	agents, err := s.installedAgents(ctx)
	if err != nil {
		return nil, err
	}
	options := installedOptions(agents)
	if err := validateAgentChoices(requested, options); err != nil {
		return nil, err
	}
	roles := make([]string, 0, len(roster))
	for _, role := range roster {
		roles = append(roles, role.Role)
	}
	choices := s.chooseInstalledRoles(roles, options, requested)
	resolved := make(map[string]roleLaunch, len(roles))
	for _, role := range roles {
		choice := choices[role]
		if choice == nil {
			return nil, genhighbay.MakeTeamUnavailable(errors.New("install a supported coding agent, then start the agents again"))
		}
		var launchArgs []string
		for _, agent := range agents {
			if agent.Option != nil && choice.Client == agent.Option.Client && choice.Program == agent.Option.Program {
				launchArgs = slices.Clone(agent.LaunchArgs)
				break
			}
		}
		resolved[role] = roleLaunch{choice: choice, launchArgs: launchArgs}
	}
	return resolved, nil
}

// chooseInstalledRoles shares the project's client preferences and independence
// defaults between the picker and actual launch. It leaves unselectable roles out.
func (s *Server) chooseInstalledRoles(
	roles []string, options []*genhighbay.InstalledAgentOption,
	requested map[string]*genhighbay.RoleAgentChoice,
) map[string]*genhighbay.RoleAgentChoice {
	s.state.mu.Lock()
	saved := s.state.Record.SavedChoices
	s.state.mu.Unlock()
	choices := make(map[string]*genhighbay.RoleAgentChoice, len(roles))
	seed := make(map[string]*genhighbay.RoleAgentChoice, len(roles)+2)
	guideClient := s.team.observed.attachedGuideClient()
	if guideClient != "" {
		seed["guide"] = &genhighbay.RoleAgentChoice{Client: guideClient}
	} else if guideSaved, ok := saved["guide"]; ok && guideSaved.Client != "" {
		g := genhighbay.RoleAgentChoice(guideSaved)
		seed["guide"] = &g
	}
	if builderSaved, ok := saved["builder"]; ok && builderSaved.Client != "" {
		b := genhighbay.RoleAgentChoice(builderSaved)
		seed["builder"] = &b
	}
	for _, role := range roles {
		selected, explicit := requested[role]
		if !explicit {
			preference := genhighbay.RoleAgentChoice(saved[role])
			if installedChoice(&preference, options) {
				selected = &preference
			} else {
				selected = defaultChoice(role, options, seed)
			}
		}
		if selected != nil {
			choices[role] = selected
			if role != "guide" || guideClient == "" {
				seed[role] = selected
			}
		}
	}
	return choices
}

// validateAgentChoices admits literal options only for each explicitly named
// role and only if the server observed a matching executable and switches.
func validateAgentChoices(
	choices map[string]*genhighbay.RoleAgentChoice, options []*genhighbay.InstalledAgentOption,
) error {
	for role, choice := range choices {
		if !choiceRole(role) || choice == nil || !validChoice(roleChoice(*choice)) ||
			!installedChoice(choice, options) {
			return invalidWorkerChoice()
		}
	}
	return nil
}

// saveChoices stores the selected roles without dropping the preference
// for a test writer when a build uses stored evaluator tests.
func (s *Server) saveChoices(ctx context.Context, choices map[string]*genhighbay.RoleAgentChoice) error {
	if len(choices) == 0 {
		return nil
	}
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	record := &s.state.Record
	before := record.SavedChoices
	next := make(map[string]roleChoice, len(before)+len(choices))
	maps.Copy(next, before)
	for role, choice := range choices {
		value := roleChoice(*choice)
		value.Model = cloneChoiceOption(value.Model)
		value.Thinking = cloneChoiceOption(value.Thinking)
		next[role] = value
	}
	record.SavedChoices = next
	if err := s.state.save(); err != nil {
		record.SavedChoices = before
		return userTeamError(stateUnavailable(ctx, "save_choices", s.recordWriteFailure(err)))
	}
	return nil
}

// cloneChoiceOption never shares a mutable generated payload pointer with
// a durable preference or a caller reading the snapshot.
func cloneChoiceOption(value *string) *string {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

// installedAgents reads only launch facts. Model and account probes belong to
// the picker and do not run during admission or independent review.
func (s *Server) installedAgents(ctx context.Context) ([]InstalledAgent, error) {
	installed := s.team.dependencies.InstalledAgents
	if installed == nil {
		return nil, genhighbay.MakeTeamUnavailable(errors.New("coding agent discovery is unavailable"))
	}
	agents, err := installed(ctx)
	if err != nil {
		return nil, genhighbay.MakeTeamUnavailable(errors.New("could not read installed coding agents"))
	}
	return agents, nil
}

// installedOptions extracts the non-nil public option metadata from probed
// installed agents so validation and role selection never observe nil entries.
func installedOptions(agents []InstalledAgent) []*genhighbay.InstalledAgentOption {
	options := make([]*genhighbay.InstalledAgentOption, 0, len(agents))
	for _, agent := range agents {
		if agent.Option != nil {
			options = append(options, agent.Option)
		}
	}
	return options
}

// installedChoice checks the executable and its launch switches. The client
// resolves the selected model and reasoning effort during launch.
func installedChoice(choice *genhighbay.RoleAgentChoice, options []*genhighbay.InstalledAgentOption) bool {
	if choice.Client == "antigravity" && choice.Model != nil && choice.Thinking != nil &&
		AntigravityModelSetsEffort(*choice.Model) {
		return false
	}
	for _, option := range options {
		if choice.Client == option.Client && choice.Program == option.Program {
			return (choice.Model == nil || option.ModelSupported) &&
				(choice.Thinking == nil || option.ThinkingSupported) &&
				(!choice.Yolo || option.YoloSupported)
		}
	}
	return false
}

// defaultChoice prefers separate families when available and reuses the sole
// installed agent when only one family is installed.
func defaultChoice(
	role string, options []*genhighbay.InstalledAgentOption, selected map[string]*genhighbay.RoleAgentChoice,
) *genhighbay.RoleAgentChoice {
	preferred := "codex"
	var already string
	switch role {
	case "skeptic":
		preferred = "claude"
		if guide := selected["guide"]; guide != nil {
			already = guide.Client
		}
	case "test_writer":
		preferred = "claude"
		if builder := selected["builder"]; builder != nil {
			already = builder.Client
		}
	}
	var first, distinct *genhighbay.InstalledAgentOption
	for _, option := range options {
		if first == nil {
			first = option
		}
		if option.Client != already {
			if option.Client == preferred {
				distinct = option
				break
			}
			if distinct == nil {
				distinct = option
			}
		}
	}
	if distinct != nil {
		first = distinct
	}
	if first == nil {
		return nil
	}
	return &genhighbay.RoleAgentChoice{Client: first.Client, Program: first.Program}
}

// validateTeamPreferences refuses malformed persisted settings before loading
// them into a process capable of starting tools.
func validateTeamPreferences(record Record) error {
	if record.MaxParallelBuilders < 0 || record.MaxParallelBuilders > testwriter.MaxParallelBuilders {
		return errors.New("invalid saved parallel Builder limit")
	}
	for role, choice := range record.SavedChoices {
		if !choiceRole(role) || !validChoice(choice) {
			return errors.New("invalid saved team choice")
		}
	}
	notices := map[string]bool{}
	for _, notice := range record.DismissedNotices {
		if !knownNotice(notice) || notices[notice] {
			return errors.New("invalid dismissed team recommendation")
		}
		notices[notice] = true
	}
	type dismissedKey struct {
		channel string
		seq     int
	}
	dismissed := make(map[dismissedKey]bool, len(record.DismissedMessages))
	for _, item := range record.DismissedMessages {
		key := dismissedKey{channel: item.Channel, seq: item.Seq}
		if !validChannelTarget(item.Channel) || item.Seq < 1 || item.SentAtMs < 0 || dismissed[key] {
			return errors.New("invalid dismissed team message")
		}
		dismissed[key] = true
	}
	return nil
}

// validChannelTarget enforces Chorus #channel and @handle target syntax for persisted message references.
func validChannelTarget(value string) bool {
	return len(value) >= 2 && (value[0] == '#' || value[0] == '@') && validTeamName(value[1:])
}

// validChoice validates the literal fields shared by the transport and
// persisted record before matching a real installed program.
func validChoice(choice roleChoice) bool {
	switch choice.Client {
	case "claude", "codex", "antigravity", "cursor", "opencode":
	default:
		return false
	}
	return literalChoiceValue(choice.Program) &&
		(choice.Model == nil || literalChoiceValue(*choice.Model)) &&
		(choice.Thinking == nil || literalChoiceValue(*choice.Thinking))
}

// literalChoiceValue excludes control delimiters and flag-shaped option values.
func literalChoiceValue(value string) bool {
	return value != "" && value[0] != '-' &&
		strings.TrimSpace(value) == value && !strings.ContainsFunc(value, unicode.IsControl)
}

// workerRole closes the picker and teardown set over the two build roles.
func workerRole(role string) bool {
	return role == "builder" || role == "test_writer"
}

// choiceRole handles optional explicit design roles (guide, skeptic) and both worker roles.
func choiceRole(role string) bool {
	return workerRole(role) || role == "guide" || role == "skeptic"
}

// knownNotice closes the persisted dismissal set.
func knownNotice(notice string) bool {
	return notice == "single_agent_family"
}

// invalidWorkerChoice names a refused role option without echoing caller input.
func invalidWorkerChoice() error {
	return genhighbay.MakeUnprocessable(errors.New("choose a supported installed coding agent and options for each requested role"))
}
