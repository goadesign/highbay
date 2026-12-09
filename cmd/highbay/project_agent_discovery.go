// This file reads the installed coding clients' launch flags, model catalogs
// and sign-in state. Only picker reads ask for a catalog or sign-in state.
package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/project"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
)

// codingClient describes the executable names and launch flags Highbay supports.
type codingClient struct {
	key, title, effortFlag, yoloFlag, yoloEffect string
	names, helpArgs                              []string
}

const (
	// agentDiscoveryTimeout bounds one read across all installed clients.
	agentDiscoveryTimeout = 5 * time.Second
	// claudeCatalogInput asks the CLI for options without submitting a prompt.
	claudeCatalogInput = `{"type":"control_request","request_id":"highbay-discovery","request":{"subtype":"initialize"}}` + "\n"
)

var (
	// codingClients orders executable discovery and the choices it presents.
	codingClients = []codingClient{
		{
			key: "codex", title: "Codex", names: []string{"codex"}, effortFlag: "--config",
			yoloFlag:   "--dangerously-bypass-approvals-and-sandbox",
			yoloEffect: "Disables approval prompts and runs commands without Codex sandboxing.",
		},
		{
			key: "claude", title: "Claude Code", names: []string{"claude"}, effortFlag: "--effort",
			yoloFlag:   "--dangerously-skip-permissions",
			yoloEffect: "Bypasses Claude Code tool permission checks in this project folder.",
		},
		{
			key: "antigravity", title: "Antigravity", names: []string{"agy", "antigravity"}, effortFlag: "--effort",
			yoloFlag:   "--dangerously-skip-permissions",
			yoloEffect: "Automatically approves tool requests in this project folder.",
		},
		{
			key: "cursor", title: "Cursor", names: []string{"cursor-agent", "agent"},
			yoloFlag:   "--yolo",
			yoloEffect: "Allows commands without prompting, subject to your Cursor deny rules and sandbox setting.",
		},
		{key: "opencode", title: "OpenCode", names: []string{"opencode"}, helpArgs: []string{"run", "--help"}},
	}
	// effortOption extracts the effort values from a client's option help.
	effortOption = regexp.MustCompile(`--effort[^\n()]*(?:\n[ \t]+)?\((?:choices:[ \t]*)?([a-z0-9_, |\t-]+)\)`)
)

// installedAgents reads only the facts that agent launch and review need.
func (c teamCommands) installedAgents(ctx context.Context) ([]project.InstalledAgent, error) {
	return c.readInstalledAgents(ctx, nil)
}

// discoverAgents enriches the installed clients for an explicit picker read.
func (c teamCommands) discoverAgents(ctx context.Context) ([]*genhighbay.InstalledAgentOption, error) {
	agents, err := c.readInstalledAgents(ctx, c.readAgentDiscovery)
	if err != nil {
		return nil, err
	}
	options := make([]*genhighbay.InstalledAgentOption, len(agents))
	for i, agent := range agents {
		options[i] = agent.Option
	}
	return options, nil
}

// readInstalledAgents resolves each client once and reads them concurrently
// under one deadline. The lightweight callers pass no catalog reader.
func (c teamCommands) readInstalledAgents(
	ctx context.Context, read func(context.Context, *genhighbay.InstalledAgentOption, string),
) ([]project.InstalledAgent, error) {
	bounded, cancel := context.WithTimeout(ctx, agentDiscoveryTimeout)
	defer cancel()
	agents := make([]project.InstalledAgent, len(codingClients))
	var attempted int
	var probes sync.WaitGroup
	for index, client := range codingClients {
		program := installedAgentProgram(client.names)
		if program == "" {
			continue
		}
		attempted++
		probes.Go(func() {
			agents[index] = c.readAgentFlags(bounded, client, program, read)
		})
	}
	probes.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	agents = slices.DeleteFunc(agents, func(agent project.InstalledAgent) bool {
		return agent.Option == nil
	})
	if len(agents) == 0 && attempted > 0 {
		return nil, errors.New("installed coding agents did not report their launch options")
	}
	return agents, nil
}

// installedAgentProgram picks the first absolute executable on PATH for a client.
func installedAgentProgram(names []string) string {
	for _, name := range names {
		if path, err := exec.LookPath(name); err == nil && filepath.IsAbs(path) {
			return path
		}
	}
	return ""
}

// readAgentFlags admits an executable with a usable help response, records any
// internal isolation switches it advertises (such as Codex's --no-daemon), and
// then lets the picker read details that never affect launch admission.
func (c teamCommands) readAgentFlags(
	ctx context.Context, client codingClient, program string,
	read func(context.Context, *genhighbay.InstalledAgentOption, string),
) project.InstalledAgent {
	help, err := c.readAgentHelp(ctx, client.key, program, "--help")
	if err != nil {
		return project.InstalledAgent{}
	}
	if len(client.helpArgs) != 0 {
		if commandHelp, err := c.readAgentHelp(ctx, client.key, program, client.helpArgs...); err == nil {
			help = commandHelp
		}
	}
	thinkingSupported := client.effortFlag != "" && helpContains(help, client.effortFlag)
	var launchArgs []string
	if client.key == "codex" {
		thinkingSupported = thinkingSupported || helpContains(help, "-c")
		if helpContains(help, "--no-daemon") {
			launchArgs = []string{"--no-daemon"}
		}
	}
	option := &genhighbay.InstalledAgentOption{
		Client: client.key, Program: program, Title: client.title,
		ModelSupported: helpContains(help, "--model"), ThinkingSupported: thinkingSupported,
		YoloSupported:  client.yoloFlag != "" && helpContains(help, client.yoloFlag),
		Models:         []*genhighbay.InstalledAgentModel{},
		DefaultEfforts: []string{},
		CatalogStatus:  "unavailable", SignInStatus: "unknown",
	}
	if option.YoloSupported {
		option.YoloEffect = &client.yoloEffect
	}
	if read != nil {
		read(ctx, option, help)
	}
	return project.InstalledAgent{Option: option, LaunchArgs: launchArgs}
}

// readAgentHelp reads switches from the client or the command used for launch.
func (c teamCommands) readAgentHelp(ctx context.Context, client, program string, args ...string) (string, error) {
	var help string
	err := c.runAgentProbe(ctx, client, "help", "", program, args, func(raw []byte, err error) error {
		help = string(raw)
		return err
	})
	return help, err
}

// readAgentDiscovery reads models and authentication independently so either
// result can be used when the other probe stalls or fails.
func (c teamCommands) readAgentDiscovery(
	ctx context.Context, option *genhighbay.InstalledAgentOption, help string,
) {
	if option.ThinkingSupported && (option.Client == "claude" || option.Client == "antigravity") {
		option.DefaultEfforts = helpEfforts(help)
	}
	var probes sync.WaitGroup
	probes.Go(func() { c.readAgentCatalog(ctx, option, help) })
	probes.Go(func() { c.readAgentSignIn(ctx, option) })
	probes.Wait()
}

// readAgentCatalog selects the installed client's model discovery command.
func (c teamCommands) readAgentCatalog(
	ctx context.Context, option *genhighbay.InstalledAgentOption, help string,
) {
	if !option.ModelSupported {
		return
	}
	var (
		input string
		args  []string
		parse func([]byte) ([]*genhighbay.InstalledAgentModel, error)
	)
	switch option.Client {
	case "claude":
		if !helpContains(help, "--bare") {
			setClaudeCatalogFallback(option)
			return
		}
		input = claudeCatalogInput
		args = []string{
			"--bare", "--print", "--verbose", "--input-format", "stream-json",
			"--output-format", "stream-json", "--no-session-persistence",
		}
		parse = claudeAgentModels
	case "codex":
		args, parse = []string{"debug", "models"}, codexAgentModels
	case "antigravity":
		args = []string{"models"}
		parse = func(raw []byte) ([]*genhighbay.InstalledAgentModel, error) {
			return listedAgentModels(raw, "\t")
		}
	case "cursor":
		args = []string{"--list-models"}
		parse = func(raw []byte) ([]*genhighbay.InstalledAgentModel, error) {
			return listedAgentModels(raw, " - ")
		}
	case "opencode":
		args = []string{"models"}
		parse = func(raw []byte) ([]*genhighbay.InstalledAgentModel, error) {
			return listedAgentModels(raw, "")
		}
	default:
		return
	}
	err := c.runAgentProbe(ctx, option.Client, "catalog", input, option.Program, args, func(raw []byte, err error) error {
		if err != nil {
			return err
		}
		models, err := parse(raw)
		if err != nil {
			return err
		}
		for _, model := range models {
			switch {
			case !option.ThinkingSupported:
				model.Efforts = []string{}
				model.DefaultEffort = nil
			case option.Client == "claude" && model.ID == "default":
				option.DefaultEfforts = model.Efforts
			case option.Client == "antigravity" && !project.AntigravityModelSetsEffort(model.ID):
				model.Efforts = option.DefaultEfforts
			}
		}
		option.Models, option.CatalogStatus = models, "reported"
		return nil
	})
	if err != nil && option.Client == "claude" {
		setClaudeCatalogFallback(option)
	}
}

// readAgentSignIn exposes only a reported sign-in fact and the corresponding
// login command, never account identity or credentials.
func (c teamCommands) readAgentSignIn(ctx context.Context, option *genhighbay.InstalledAgentOption) {
	var args, loginArgs []string
	switch option.Client {
	case "claude":
		args, loginArgs = []string{"auth", "status", "--json"}, []string{"auth", "login"}
	case "codex":
		args, loginArgs = []string{"login", "status"}, []string{"login"}
	case "cursor":
		args, loginArgs = []string{"status", "--format", "json"}, []string{"login"}
	default:
		return
	}
	login := filepath.Base(option.Program) + " " + strings.Join(loginArgs, " ")
	option.LoginCommand = &login
	err := c.runAgentProbe(ctx, option.Client, "sign_in", "", option.Program, args, func(raw []byte, err error) error {
		var exit teamCommandExit
		if err != nil && (!errors.As(err, &exit) || exit.code != 1) {
			return err
		}
		var signedIn bool
		if option.Client == "codex" {
			if err != nil && !exit.codexSignedOut {
				return err
			}
			signedIn = err == nil
		} else {
			reply := struct {
				LoggedIn        *bool `json:"loggedIn"`
				IsAuthenticated *bool `json:"isAuthenticated"`
			}{}
			if json.Unmarshal(raw, &reply) != nil {
				return errors.New("client returned an invalid sign-in response")
			}
			reported := reply.LoggedIn
			if option.Client == "cursor" {
				reported = reply.IsAuthenticated
			}
			if reported == nil || (err != nil && *reported) {
				return errors.New("client did not report a valid sign-in state")
			}
			signedIn = *reported
		}
		option.SignInStatus = "signed_out"
		if signedIn {
			option.SignInStatus = "signed_in"
		}
		return nil
	})
	if err != nil {
		option.SignInStatus = "unknown"
	}
}

// runAgentProbe keeps process output private and records unexpected failures
// with the probe's own elapsed time and exit status.
func (c teamCommands) runAgentProbe(
	ctx context.Context, client, probe, input, program string, args []string,
	read func([]byte, error) error,
) error {
	ctx, span := otel.Tracer("highbay/team").Start(ctx, "highbay.agent.probe")
	defer span.End()
	span.SetAttributes(attribute.String("agent.client", client), attribute.String("agent.probe", probe))
	raw, runErr := c.run(ctx, c.agentEnv, input, program, args...)
	var exit teamCommandExit
	if errors.As(runErr, &exit) {
		span.SetAttributes(attribute.Int("agent.exit_code", exit.code))
	} else if runErr == nil {
		span.SetAttributes(attribute.Int("agent.exit_code", 0))
	}
	if err := read(raw, runErr); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "agent probe failed")
		return err
	}
	return nil
}

// setClaudeCatalogFallback offers the built-in aliases when the client cannot
// list models. Each alias uses the installed CLI help's effort choices.
func setClaudeCatalogFallback(option *genhighbay.InstalledAgentOption) {
	option.CatalogStatus = "fallback"
	option.Models = []*genhighbay.InstalledAgentModel{
		{ID: "default", DisplayName: "Default", Efforts: option.DefaultEfforts},
		{ID: "opus", DisplayName: "Opus", Efforts: option.DefaultEfforts},
		{ID: "sonnet", DisplayName: "Sonnet", Efforts: option.DefaultEfforts},
		{ID: "haiku", DisplayName: "Haiku", Efforts: option.DefaultEfforts},
	}
}

// helpEfforts reads the installed client's explicit list of effort choices.
func helpEfforts(help string) []string {
	match := effortOption.FindStringSubmatch(help)
	if len(match) != 2 {
		return []string{}
	}
	return strings.FieldsFunc(match[1], func(r rune) bool {
		return r == ',' || r == '|' || unicode.IsSpace(r)
	})
}

// claudeAgentModels decodes only the initialize response and its model fields.
func claudeAgentModels(raw []byte) ([]*genhighbay.InstalledAgentModel, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	for {
		frame := struct {
			Type     string `json:"type"`
			Response struct {
				Subtype   string `json:"subtype"`
				RequestID string `json:"request_id"`
				Response  struct {
					Models []struct {
						Value                 string   `json:"value"`
						DisplayName           string   `json:"displayName"`
						ResolvedModel         string   `json:"resolvedModel"`
						SupportedEffortLevels []string `json:"supportedEffortLevels"`
					} `json:"models"`
				} `json:"response"`
			} `json:"response"`
		}{}
		if decoder.Decode(&frame) != nil {
			break
		}
		if frame.Type != "control_response" || frame.Response.RequestID != "highbay-discovery" {
			continue
		}
		entries := frame.Response.Response.Models
		if frame.Response.Subtype != "success" || entries == nil {
			break
		}
		models := make([]*genhighbay.InstalledAgentModel, 0, len(entries))
		for _, entry := range entries {
			models = appendCatalogModel(models, entry.Value, entry.DisplayName, entry.ResolvedModel, "", entry.SupportedEffortLevels)
		}
		return models, nil
	}
	return nil, errors.New("Claude Code did not return an initialize model catalog")
}

// codexAgentModels reads each visible model's own advertised reasoning levels.
func codexAgentModels(raw []byte) ([]*genhighbay.InstalledAgentModel, error) {
	catalog := struct {
		Models []struct {
			Slug               string `json:"slug"`
			DisplayName        string `json:"display_name"`
			Visibility         string `json:"visibility"`
			DefaultEffort      string `json:"default_reasoning_level"`
			SupportedReasoning []struct {
				Effort string `json:"effort"`
			} `json:"supported_reasoning_levels"`
		} `json:"models"`
	}{}
	if json.Unmarshal(raw, &catalog) != nil || catalog.Models == nil {
		return nil, errors.New("Codex returned an invalid model catalog")
	}
	models := make([]*genhighbay.InstalledAgentModel, 0, len(catalog.Models))
	for _, entry := range catalog.Models {
		if entry.Visibility != "list" {
			continue
		}
		efforts := make([]string, 0, len(entry.SupportedReasoning))
		for _, level := range entry.SupportedReasoning {
			efforts = append(efforts, level.Effort)
		}
		models = appendCatalogModel(models, entry.Slug, entry.DisplayName, "", entry.DefaultEffort, efforts)
	}
	return models, nil
}

// listedAgentModels reads titled rows from Antigravity and Cursor, or plain
// provider/model rows from OpenCode, without inferring reasoning capabilities.
func listedAgentModels(raw []byte, separator string) ([]*genhighbay.InstalledAgentModel, error) {
	models := []*genhighbay.InstalledAgentModel{}
	empty := true
	for line := range strings.SplitSeq(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || (separator == " - " && strings.TrimSuffix(line, ":") == "Available models") {
			continue
		}
		empty = false
		if separator == "" {
			provider, model, found := strings.Cut(line, "/")
			if found && provider != "" && model != "" {
				models = appendCatalogModel(models, line, "", "", "", nil)
			}
			continue
		}
		if id, title, found := strings.Cut(line, separator); found && strings.TrimSpace(title) != "" {
			models = appendCatalogModel(models, id, title, "", "", nil)
		}
	}
	if len(models) == 0 && !empty {
		return nil, errors.New("client returned an unrecognized model catalog")
	}
	return models, nil
}

// appendCatalogModel keeps exact selectable IDs and only literal effort flags.
func appendCatalogModel(
	models []*genhighbay.InstalledAgentModel, id, label, resolved, defaultEffort string, efforts []string,
) []*genhighbay.InstalledAgentModel {
	if !agentOptionID(id) || slices.ContainsFunc(models, func(model *genhighbay.InstalledAgentModel) bool {
		return model.ID == id
	}) {
		return models
	}
	model := &genhighbay.InstalledAgentModel{
		ID: id, DisplayName: cmp.Or(strings.TrimSpace(label), id), Efforts: []string{},
	}
	if agentOptionID(resolved) {
		model.ResolvedModel = &resolved
	}
	for _, effort := range efforts {
		if agentOptionID(effort) && !slices.Contains(model.Efforts, effort) {
			model.Efforts = append(model.Efforts, effort)
		}
	}
	if slices.Contains(model.Efforts, defaultEffort) {
		model.DefaultEffort = &defaultEffort
	}
	return append(models, model)
}

// helpContains matches a complete switch or subcommand token.
func helpContains(help, token string) bool {
	for field := range strings.FieldsFuncSeq(help, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-'
	}) {
		if field == token {
			return true
		}
	}
	return false
}

// agentOptionID limits catalog entries to literal model or effort IDs.
func agentOptionID(value string) bool {
	return value != "" && value[0] != '-' && len(value) <= 256 && !strings.ContainsFunc(value, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("-._:/[],=+", r)
	})
}
