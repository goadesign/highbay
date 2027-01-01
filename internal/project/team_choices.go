// This file owns worker option admission and durable team preferences.
package project

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"unicode"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
)

type (
	// roleChoice is the project's saved model and permission preference for
	// one role. project.json stores it in the SavedAgentChoice shape the team
	// snapshot returns, written by the generated encoder. Reading it ignores
	// keys the shape does not name and reads an absent or damaged permission
	// as none, so validateTeamPreferences, not the decoder, refuses that
	// choice by role, and the record still reserves its port (see
	// otherProjects).
	roleChoice genhighbay.SavedAgentChoice
	// damagedSavedChoice is a saved choice in project.json that Highbay
	// refuses to start a role from. It names the role and what is unusable,
	// so the person repairs that one choice. Deleting it would also drop the
	// role's permission, and the role would then start with the project
	// default, which runs unattended.
	damagedSavedChoice struct {
		// role is the choice's key in saved_choices.
		role string
		// reason says what is unusable, as a predicate of the choice.
		reason string
		// permissionOnly is true when the choice is valid except for its
		// absent or damaged permission, so setting permission prompts on
		// repairs it and keeps its model.
		permissionOnly bool
	}
	// agentPreferences is the saved launch input for one resolution. Previous
	// programs are keyed by role because one resolution launches at most one
	// permission configuration per role.
	agentPreferences struct {
		saved map[string]roleChoice
		// previous records an exact prior unattended executable by role. An
		// empty entry means a program ran without it or the programs differ.
		previous map[string]string
	}
	// roleLaunch carries the resolved client, its supported launch switches,
	// and any saved work the new terminal should open first.
	roleLaunch struct {
		choice     *genhighbay.RoleAgentChoice
		launchArgs []string
		firstTask  *roleTask
	}
	// roleTask pairs the startup instruction with the saved work identity that
	// a later wake can match against the terminal.
	roleTask struct {
		instruction string
		key         launchTaskKey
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

// ListInstalledAgents reads executable paths and chooses the project's suggested
// clients without starting a process. Launch still verifies needed switches.
func (s *Server) ListInstalledAgents(ctx context.Context) (*genhighbay.ListTeamInstalledAgentsResult, error) {
	agents, err := s.installedAgents(ctx)
	if err != nil {
		return nil, err
	}
	options := installedOptions(agents)
	executables := make([]*genhighbay.InstalledAgentExecutable, 0, len(options))
	for _, option := range options {
		executables = append(executables, &genhighbay.InstalledAgentExecutable{
			Client: option.Client, Program: option.Program, Title: option.Title,
		})
	}
	return &genhighbay.ListTeamInstalledAgentsResult{
		Agents: executables, SuggestedChoices: s.suggestedAgentChoices(options),
	}, nil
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
	return &genhighbay.ListTeamAgentOptionsResult{
		Agents: options, SuggestedChoices: s.suggestedAgentChoices(options),
	}, nil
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

// PrepareAgentModels checks model preferences against installed clients.
// The returned write only locks and saves the project record. It neither
// starts an agent nor calls back into the change owner.
func (s *Server) PrepareAgentModels(
	ctx context.Context, models map[string]*genhighbay.RoleAgentModel,
) (func() error, error) {
	agents, err := s.installedAgents(ctx)
	if err != nil {
		return nil, err
	}
	choices := make(map[string]*genhighbay.RoleAgentChoice, len(models))
	for role, model := range models {
		choices[role] = agentModelChoice(model)
	}
	if err := s.validateAgentChoices(ctx, choices, nil, nil, agents); err != nil {
		return nil, err
	}
	return func() error {
		return s.saveAgentModels(ctx, choices)
	}, nil
}

// saveAgentModels writes model preferences while keeping each role's saved permission.
func (s *Server) saveAgentModels(ctx context.Context, models map[string]*genhighbay.RoleAgentChoice) error {
	return s.writeChoices(ctx, func(saved map[string]roleChoice) error {
		for role, model := range models {
			permission := genhighbay.NewRolePermissionProjectDefault(&genhighbay.ProjectDefaultPermission{})
			if current, configured := saved[role]; configured {
				permission = current.Permission
			}
			saved[role] = recordChoice(model, permission)
		}
		return nil
	})
}

// SetAgentPermissions stores the user's explicit permission edit for the
// role. It checks only the executable and permission switch. A stale edit
// cannot authorize a different executable or overtake a managed start.
func (s *Server) SetAgentPermissions(
	ctx context.Context, role string, selection *genhighbay.RoleAgentModel, unattended bool,
) error {
	if selection == nil {
		return invalidWorkerChoice()
	}
	agents, err := s.installedAgents(ctx)
	if err != nil {
		return err
	}
	choice := &genhighbay.RoleAgentChoice{
		Client: selection.Client, Program: selection.Program, Yolo: unattended,
	}
	if err := s.validateAgentChoices(ctx, map[string]*genhighbay.RoleAgentChoice{role: choice}, nil, nil, agents); err != nil {
		return err
	}
	// A managed start holds this lock from resolution through its terminal
	// request. The permission edit waits for any already authorized start,
	// and is refused once the server has closed its team to stop or update.
	s.team.Lock()
	defer s.team.Unlock()
	if s.team.closed {
		return userTeamError(teamUnavailable(ctx, "lifetime", "stopping"))
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.writeChoices(ctx, func(saved map[string]roleChoice) error {
		current, configured := saved[role]
		if configured && (current.Client != choice.Client || current.Program != choice.Program) {
			return genhighbay.MakeConflict(errors.New("The role's coding client changed. Review its settings and try again."))
		}
		if configured {
			current.Permission = permissionFor(choice)
		} else {
			current = recordChoice(choice, permissionFor(choice))
		}
		saved[role] = current
		return nil
	})
}

// DismissNotice remembers one known advisory for this project. A repeated
// dismissal is a successful no-op. When saving project.json fails, the call
// is refused; the team view keeps the dismissal only if the save replaced the
// file, so it always shows what project.json holds (see fileReplaced).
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
		if !fileReplaced(err) {
			record.DismissedNotices = before
		}
		return userTeamError(stateUnavailable(ctx, "dismiss_notice", s.recordWriteFailure(err)))
	}
	return nil
}

// suggestedAgentChoices applies the same selection rules to either the
// installed inventory or the inventory with advertised switches checked.
func (s *Server) suggestedAgentChoices(options []*genhighbay.InstalledAgentOption) map[string]*genhighbay.RoleAgentChoice {
	_, roster := s.currentTeam()
	choices, _ := s.chooseInstalledRoles(
		[]string{"guide", "skeptic", "builder", "test_writer"}, options, s.agentPreferences(roster), nil,
	)
	return choices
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
	return s.resolveInstalledChoices(ctx, roster, agents, s.agentPreferences(roster), requested)
}

// resolveInstalledChoices selects and validates launch flags from one installed inventory.
func (s *Server) resolveInstalledChoices(
	ctx context.Context, roster []teamRole, agents []InstalledAgent, preferences agentPreferences,
	requested map[string]*genhighbay.RoleAgentChoice,
) (map[string]roleLaunch, error) {
	roles := make([]string, 0, len(roster))
	for _, role := range roster {
		roles = append(roles, role.Role)
	}
	// Select by presence first. Read options for all selected executables in
	// parallel, then exclude any saved setting the executable refused.
	choices, defaults := s.chooseInstalledRoles(roles, installedOptions(agents), preferences, requested)
	if err := s.validateAgentChoices(ctx, requested, choices, defaults, agents); err != nil {
		return nil, err
	}
	choices, _ = s.chooseInstalledRoles(roles, installedOptions(agents), preferences, requested)
	resolved := make(map[string]roleLaunch, len(roles))
	for _, role := range roles {
		choice := choices[role]
		if choice == nil {
			return nil, genhighbay.MakeTeamUnavailable(errors.New("install a supported coding agent, then start the agents again"))
		}
		agent := matchInstalledAgent(agents, choice)
		if choice.Client == "codex" {
			// A definitively unsupported saved setting can pick a different
			// default. Check Codex isolation if it is that new default.
			if err := s.checkAgentOptions(ctx, agent); err != nil {
				return nil, err
			}
		}
		resolved[role] = roleLaunch{choice: choice, launchArgs: slices.Clone(agent.LaunchArgs)}
	}
	return resolved, nil
}

// resolveRestartChoice checks the requested model and resolves its permission
// from the current role preference, without storing either as a side effect.
func (s *Server) resolveRestartChoice(
	ctx context.Context, role teamRole, model *genhighbay.RoleAgentChoice,
) (roleLaunch, error) {
	roster := []teamRole{role}
	agents, err := s.installedAgents(ctx)
	if err != nil {
		return roleLaunch{}, err
	}
	preferences := s.agentPreferences(roster)
	if model != nil {
		if err := s.validateAgentChoices(ctx, map[string]*genhighbay.RoleAgentChoice{role.Role: model}, nil, nil, agents); err != nil {
			return roleLaunch{}, err
		}
		saved := make(map[string]roleChoice, len(preferences.saved)+1)
		maps.Copy(saved, preferences.saved)
		saved[role.Role] = recordChoice(model, saved[role.Role].Permission)
		preferences.saved = saved
	}
	choices, err := s.resolveInstalledChoices(ctx, roster, agents, preferences, nil)
	return choices[role.Role], err
}

// agentPreferences reads the current preferences and whether any of the
// requested roles have a previous program. A preference write replaces the
// immutable saved map under the same lock.
func (s *Server) agentPreferences(roster []teamRole) agentPreferences {
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	previous := make(map[string]string, len(roster))
	for _, role := range roster {
		program := s.state.sessions[role.Handle]
		if program.Program == "" {
			continue
		}
		prior, exists := previous[role.Role]
		if exists && prior != program.UnattendedProgram {
			previous[role.Role] = ""
			continue
		}
		previous[role.Role] = program.UnattendedProgram
	}
	return agentPreferences{saved: s.state.Record.SavedChoices, previous: previous}
}

// chooseInstalledRoles shares the project's client preferences and independence
// defaults between the picker and actual launch. It leaves unselectable roles
// out and identifies installed defaults that still need a permission check.
func (s *Server) chooseInstalledRoles(
	roles []string, options []*genhighbay.InstalledAgentOption,
	preferences agentPreferences,
	requested map[string]*genhighbay.RoleAgentChoice,
) (map[string]*genhighbay.RoleAgentChoice, []string) {
	saved := preferences.saved
	var uncheckedDefaults []string
	choices := make(map[string]*genhighbay.RoleAgentChoice, len(roles))
	seed := make(map[string]*genhighbay.RoleAgentChoice, len(roles)+2)
	guideClient := s.state.guideClient()
	if guideClient != "" {
		seed["guide"] = &genhighbay.RoleAgentChoice{Client: guideClient}
	} else if guideSaved, ok := saved["guide"]; ok && guideSaved.Client != "" {
		seed["guide"] = guideSaved.modelChoice()
	}
	if builderSaved, ok := saved["builder"]; ok && builderSaved.Client != "" {
		seed["builder"] = builderSaved.modelChoice()
	}
	for _, role := range roles {
		selected, explicit := requested[role]
		if !explicit {
			savedChoice := saved[role]
			preference := savedChoice.modelChoice()
			agent := installedChoice(preference, options)
			if agent == nil {
				agent = defaultAgent(role, options, seed)
				if agent != nil {
					preference = &genhighbay.RoleAgentChoice{Client: agent.Client, Program: agent.Program}
				}
			}
			if agent != nil {
				selected = preference
				prior, restarting := preferences.previous[role]
				switch savedChoice.Permission.Kind() {
				case genhighbay.RolePermissionKindChecksOn:
				case genhighbay.RolePermissionKindUnattended:
					// The saved opt-in authorizes only the executable it names.
					executable, _ := savedChoice.Permission.AsUnattended()
					selected.Yolo = executable.Client == agent.Client && executable.Program == agent.Program &&
						(agent.LaunchOptionsStatus != "reported" || agent.YoloSupported)
				default:
					// A role saved with project_default, or with no saved
					// choice, starts unattended where supported, except after
					// a session of this role that kept prompts or was attached.
					if !restarting || prior == agent.Program {
						if agent.LaunchOptionsStatus == "reported" {
							selected.Yolo = agent.YoloSupported
						} else {
							uncheckedDefaults = append(uncheckedDefaults, role)
						}
					}
				}
			}
		}
		if selected != nil {
			choices[role] = selected
			if role != "guide" || guideClient == "" {
				seed[role] = selected
			}
		}
	}
	return choices, uncheckedDefaults
}

// validateAgentChoices checks explicit preferences and the switches selected
// launches need. Each executable is checked once for the whole operation.
func (s *Server) validateAgentChoices(
	ctx context.Context, requested, launches map[string]*genhighbay.RoleAgentChoice,
	uncheckedDefaults []string, agents []InstalledAgent,
) error {
	var checks []*InstalledAgent
	for _, role := range slices.Sorted(maps.Keys(requested)) {
		choice := requested[role]
		if !choiceRole(role) || choice == nil || !validChoice(choice.Client, choice.Program, choice.Model, choice.Thinking) ||
			hasConflictingAgentOptions(choice) {
			return invalidWorkerChoice()
		}
		agent := matchInstalledAgent(agents, choice)
		if agent == nil {
			return invalidWorkerChoice()
		}
		if requiresAgentOptions(choice) {
			checks = append(checks, agent)
		}
	}
	for _, role := range slices.Sorted(maps.Keys(launches)) {
		choice := launches[role]
		if requiresAgentOptions(choice) || choice.Client == "codex" {
			checks = append(checks, matchInstalledAgent(agents, choice))
		}
	}
	required := len(checks)
	// An unanswered probe keeps the client eligible with its own permissions.
	// The same executable can still require a successful probe for an
	// explicit option or for Codex launch isolation.
	for _, role := range uncheckedDefaults {
		checks = append(checks, matchInstalledAgent(agents, launches[role]))
	}
	failures := make([]error, len(checks))
	seen := make(map[*InstalledAgent]bool, len(checks))
	var probes sync.WaitGroup
	for i, agent := range checks {
		if seen[agent] {
			continue
		}
		seen[agent] = true
		probes.Go(func() {
			err := s.checkAgentOptions(ctx, agent)
			if i < required || ctx.Err() != nil {
				failures[i] = err
			}
		})
	}
	probes.Wait()
	for _, err := range failures {
		if err != nil {
			return err
		}
	}
	for _, choice := range requested {
		if requiresAgentOptions(choice) && !supportsAgentOptions(choice, matchInstalledAgent(agents, choice).Option) {
			return invalidWorkerChoice()
		}
	}
	return nil
}

// checkAgentOptions reads an executable at most once in this operation. A
// failed check stops admission without removing the installed executable.
func (s *Server) checkAgentOptions(ctx context.Context, agent *InstalledAgent) error {
	if agent.Option.LaunchOptionsStatus == "reported" {
		return nil
	}
	checked, err := s.team.dependencies.CheckAgentOptions(ctx, *agent)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return ctx.Err()
		}
		title := agent.Option.Title
		if errors.Is(err, context.DeadlineExceeded) {
			return genhighbay.MakeTeamUnavailable(fmt.Errorf(
				"%s did not respond when Highbay checked its launch options. Try again.", title,
			))
		}
		return genhighbay.MakeTeamUnavailable(fmt.Errorf(
			"Highbay could not read %s's launch options. Try again.", title,
		))
	}
	*agent = checked
	return nil
}

// saveChoices stores the selected roles without dropping the preference
// for a test writer when a build uses stored evaluator tests. When saving
// project.json fails, memory keeps the new choices only if the save replaced
// the file (see fileReplaced).
func (s *Server) saveChoices(ctx context.Context, choices map[string]*genhighbay.RoleAgentChoice) error {
	if len(choices) == 0 {
		return nil
	}
	return s.writeChoices(ctx, func(saved map[string]roleChoice) error {
		for role, choice := range choices {
			saved[role] = recordChoice(choice, permissionFor(choice))
		}
		return nil
	})
}

// writeChoices applies a preference edit to current project state in the same
// lock that saves it. A model-only write therefore sees the latest permission.
func (s *Server) writeChoices(ctx context.Context, edit func(map[string]roleChoice) error) error {
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	record := &s.state.Record
	before := record.SavedChoices
	next := make(map[string]roleChoice, len(before))
	maps.Copy(next, before)
	if err := edit(next); err != nil {
		return err
	}
	record.SavedChoices = next
	if err := s.state.save(); err != nil {
		if !fileReplaced(err) {
			record.SavedChoices = before
		}
		return userTeamError(stateUnavailable(ctx, "save_choices", s.recordWriteFailure(err)))
	}
	return nil
}

// agentModelChoice turns a model-only request into the literal fields checked
// by the installed-client validator without requesting a permission switch.
func agentModelChoice(model *genhighbay.RoleAgentModel) *genhighbay.RoleAgentChoice {
	if model == nil {
		return nil
	}
	return &genhighbay.RoleAgentChoice{
		Client: model.Client, Program: model.Program, Model: model.Model, Thinking: model.Thinking,
	}
}

// recordChoice owns the model fields in the durable record and carries the
// specified permission decision independently of that model selection.
func recordChoice(choice *genhighbay.RoleAgentChoice, permission genhighbay.RolePermission) roleChoice {
	return roleChoice{
		Client: choice.Client, Program: choice.Program, Model: cloneChoiceOption(choice.Model),
		Thinking: cloneChoiceOption(choice.Thinking), Permission: permission,
	}
}

// MarshalJSON writes the generated SavedAgentChoice shape and refuses a
// choice without a valid permission, so project.json never holds one.
func (choice roleChoice) MarshalJSON() ([]byte, error) {
	return genhighbay.EncodeSavedAgentChoice((*genhighbay.SavedAgentChoice)(&choice))
}

// UnmarshalJSON reads a saved choice as project.json stores it. A permission
// that is absent or does not decode reads as none, which checkSavedChoice
// refuses by role; Highbay never assumes a permission for it.
func (choice *roleChoice) UnmarshalJSON(data []byte) error {
	var model genhighbay.RoleAgentModel
	if err := json.Unmarshal(data, &model); err != nil {
		return err
	}
	var stored struct {
		Permission json.RawMessage `json:"permission"`
	}
	if err := json.Unmarshal(data, &stored); err != nil {
		return err
	}
	*choice = roleChoice{Client: model.Client, Program: model.Program, Model: model.Model, Thinking: model.Thinking}
	var permission genhighbay.RolePermission
	if len(stored.Permission) > 0 && json.Unmarshal(stored.Permission, &permission) == nil {
		choice.Permission = permission
	}
	return nil
}

// Error names the role's saved choice and what is unusable.
func (damaged damagedSavedChoice) Error() string {
	return fmt.Sprintf("saved choice %q %s", damaged.role, damaged.reason)
}

// repair is the smallest edit that fixes only this choice in the record at
// path, so no newer setting is lost and no older permission comes back. A
// repaired role starts with permission prompts on, and the person chooses
// another permission in Models once the project opens. A key that names no
// role is renamed, never onto an entry the record already has: that would
// replace it or leave the key twice in the file.
func (damaged damagedSavedChoice) repair(path string) string {
	const unchanged = "leaving the rest of the record as it is, then try again"
	const prompts = `{"type":"checks_on","value":{}}`
	const later = "Models can change its permission once the project opens"
	switch {
	case !choiceRole(damaged.role):
		return fmt.Sprintf("in %s, rename saved_choices.%q to the role key a known-good copy of that file uses for it, %s. "+
			"If saved_choices already has an entry under that key, keep that entry as it is and remove saved_choices.%q instead",
			path, damaged.role, unchanged, damaged.role)
	case damaged.permissionOnly:
		return fmt.Sprintf(`in %s, set "permission" in saved_choices.%q to %s, %s: `+
			"the role keeps its model and starts with permission prompts on, and %s",
			path, damaged.role, prompts, unchanged, later)
	default:
		return fmt.Sprintf(`in %s, copy saved_choices.%q from a known-good copy of that file and set its "permission" to %s, %s: `+
			"the role starts with permission prompts on, and %s", path, damaged.role, prompts, unchanged, later)
	}
}

// modelChoice supplies the saved model fields for installed-client selection.
func (choice roleChoice) modelChoice() *genhighbay.RoleAgentChoice {
	return &genhighbay.RoleAgentChoice{
		Client: choice.Client, Program: choice.Program, Model: choice.Model, Thinking: choice.Thinking,
	}
}

// snapshot copies the saved choice for a team snapshot reader without
// sharing a pointer with the record.
func (choice roleChoice) snapshot() *genhighbay.SavedAgentChoice {
	copied := genhighbay.SavedAgentChoice(choice)
	copied.Model, copied.Thinking = cloneChoiceOption(choice.Model), cloneChoiceOption(choice.Thinking)
	if executable, ok := choice.Permission.AsUnattended(); ok {
		copied.Permission = genhighbay.NewRolePermissionUnattended(&genhighbay.AgentExecutable{
			Client: executable.Client, Program: executable.Program,
		})
	}
	return &copied
}

// permissionFor records an explicit permission change: unattended for exactly
// the chosen executable, or checks_on for whatever executable the role uses.
func permissionFor(choice *genhighbay.RoleAgentChoice) genhighbay.RolePermission {
	if choice.Yolo {
		return genhighbay.NewRolePermissionUnattended(&genhighbay.AgentExecutable{
			Client: choice.Client, Program: choice.Program,
		})
	}
	return genhighbay.NewRolePermissionChecksOn(&genhighbay.PermissionPrompts{})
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

// installedAgents reads executable presence. A caller checks launch switches
// only when its chosen options require them.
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

// installedChoice retains a matching preference while its switches are
// unknown. A successful check can rule out an unsupported preference.
func installedChoice(choice *genhighbay.RoleAgentChoice, options []*genhighbay.InstalledAgentOption) *genhighbay.InstalledAgentOption {
	if hasConflictingAgentOptions(choice) {
		return nil
	}
	for _, option := range options {
		if choice.Client == option.Client && choice.Program == option.Program &&
			(option.LaunchOptionsStatus != "reported" || supportsAgentOptions(choice, option)) {
			return option
		}
	}
	return nil
}

// matchInstalledAgent finds the exact executable a choice refers to. A client
// name alone never authorizes executing a supplied program path.
func matchInstalledAgent(agents []InstalledAgent, choice *genhighbay.RoleAgentChoice) *InstalledAgent {
	for i := range agents {
		option := agents[i].Option
		if option != nil && choice.Client == option.Client && choice.Program == option.Program {
			return &agents[i]
		}
	}
	return nil
}

// requiresAgentOptions reports whether a choice needs an advertised switch.
func requiresAgentOptions(choice *genhighbay.RoleAgentChoice) bool {
	return choice.Model != nil || choice.Thinking != nil || choice.Yolo
}

// hasConflictingAgentOptions rejects two ways to set effort for Antigravity.
func hasConflictingAgentOptions(choice *genhighbay.RoleAgentChoice) bool {
	return choice.Client == "antigravity" && choice.Model != nil && choice.Thinking != nil &&
		AntigravityModelSetsEffort(*choice.Model)
}

// supportsAgentOptions checks requested switches against a completed probe.
func supportsAgentOptions(choice *genhighbay.RoleAgentChoice, option *genhighbay.InstalledAgentOption) bool {
	return (choice.Model == nil || option.ModelSupported) &&
		(choice.Thinking == nil || option.ThinkingSupported) &&
		(!choice.Yolo || option.YoloSupported)
}

// defaultAgent prefers separate families when available and reuses the sole
// installed agent when only one family is installed.
func defaultAgent(
	role string, options []*genhighbay.InstalledAgentOption, selected map[string]*genhighbay.RoleAgentChoice,
) *genhighbay.InstalledAgentOption {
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
		return distinct
	}
	return first
}

// validateTeamPreferences refuses malformed persisted settings before loading
// them into a process capable of starting tools.
func validateTeamPreferences(record Record) error {
	if record.MaxParallelBuilders < 0 || record.MaxParallelBuilders > testwriter.MaxParallelBuilders {
		return errors.New("invalid saved parallel Builder limit")
	}
	for _, role := range slices.Sorted(maps.Keys(record.SavedChoices)) {
		if err := checkSavedChoice(role, record.SavedChoices[role]); err != nil {
			return err
		}
	}
	notices := map[string]bool{}
	for _, notice := range record.DismissedNotices {
		if !knownNotice(notice) || notices[notice] {
			return errors.New("invalid dismissed team recommendation")
		}
		notices[notice] = true
	}
	questionIDs := make(map[string]bool, len(record.PersonQuestions))
	for _, question := range record.PersonQuestions {
		if !validPersonQuestion(question) || questionIDs[question.ID] {
			return errors.New("invalid saved person question")
		}
		questionIDs[question.ID] = true
	}
	return nil
}

// checkSavedChoice refuses a saved choice Highbay could not start its role
// from as saved. It tests the model fields with permission prompts on, so the
// refusal says whether setting prompts on would repair the choice.
func checkSavedChoice(role string, choice roleChoice) error {
	withPrompts := choice
	withPrompts.Permission = genhighbay.NewRolePermissionChecksOn(&genhighbay.PermissionPrompts{})
	switch {
	case !choiceRole(role):
		return damagedSavedChoice{role: role, reason: "names no Highbay role"}
	case !validSavedChoice(withPrompts):
		return damagedSavedChoice{role: role, reason: "has no valid model"}
	case !validSavedChoice(choice):
		return damagedSavedChoice{role: role, reason: "has no valid permission", permissionOnly: true}
	}
	return nil
}

// validSavedChoice checks a saved choice against the generated contract,
// which requires a permission, and the literal values it would launch.
func validSavedChoice(choice roleChoice) bool {
	if genhighbay.ValidateSavedAgentChoiceValue((*genhighbay.SavedAgentChoice)(&choice)) != nil ||
		!validChoice(choice.Client, choice.Program, choice.Model, choice.Thinking) {
		return false
	}
	executable, unattended := choice.Permission.AsUnattended()
	return !unattended || validChoice(executable.Client, executable.Program, nil, nil)
}

// validChoice validates the literal fields shared by the transport and
// persisted record before matching a real installed program.
func validChoice(client, program string, model, thinking *string) bool {
	switch client {
	case "claude", "codex", "antigravity", "cursor", "opencode":
	default:
		return false
	}
	return literalChoiceValue(program) &&
		(model == nil || literalChoiceValue(*model)) &&
		(thinking == nil || literalChoiceValue(*thinking))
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
