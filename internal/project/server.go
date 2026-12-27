// This file implements project management, persistent agent authentication, and
// browser sessions that live only in this server's memory.
package project

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	genhighbayserver "github.com/goadesign/highbay/gen/http/highbay/server"
	genprojectserver "github.com/goadesign/highbay/gen/http/project/server"
	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/selfexe"
	"github.com/gorilla/websocket"
	"go.opentelemetry.io/otel"
	goahttp "goa.design/goa/v3/http"
)

type (
	// Server is the sole owner of credentials for a running project. Browser
	// credentials stay in memory; the only place they go is the memory of
	// the process that replaces this server (BrowserSessions).
	Server struct {
		// state holds durable owner identity and agent credential metadata for this server.
		state *State
		// stop requests the composition root's ordered shutdown.
		stop func()
		// shutdownWork decides with the control plane's work when this process may end.
		// BindShutdownWork sets it once, under mu, before the server listens.
		shutdownWork ShutdownWork
		// mu serializes management revocation, link consumption, session issuance and idle admission.
		mu sync.Mutex
		// idle tracks use of this server's HTTP routes and the idle stop decision.
		idle idleActivity
		// management is created once and cleared irreversibly before the listener closes.
		management string
		// links maps single-use credentials to their expiration, only for this server lifetime.
		links map[string]time.Time
		// sessions maps random session credentials to separately generated
		// attribution caller IDs. The page keeps its credential in storage only
		// its own origin can read and sends it as a bearer header, so it is
		// never sent to another address on this machine, as a cookie would be.
		sessions map[string]string
		// sessionsHandedOver is set, under mu, when a replacement committed
		// with a copy of sessions, which the next server starts with:
		// ExchangeBrowserLink then issues no session that server would not
		// know. Pages already signed in keep working until this server stops.
		sessionsHandedOver bool
		// team owns serialized, bounded team effects.
		team teamOperation
		// status reads the control plane's current project stage for local management.
		status func(context.Context) (*genproject.ProjectStatus, error)
		// openViews is the composition root's local browser opener.
		openViews func(context.Context, string) error
		// now supplies the link-expiration clock; tests replace it deterministically.
		now func() time.Time
		// build is the BuildIdentity read when the server was created, before any later
		// replacement of its executable file can change what that path names.
		build string
		// updates reports this executable's version and installs a newer
		// release; the zero value reports a development build.
		updates UpdateDependencies
		// updating admits one update at a time and stays held once the
		// server is being replaced.
		updating sync.Mutex
	}

	// ShutdownWork is the control plane's account of the work this process
	// owns. The server consults it before it stops while idle, before it stops
	// for an upgrade, and before and while an update replaces it.
	// *controlplane.ControlPlane implements it.
	ShutdownWork interface {
		// StopWhileIdle calls stop with the current admission generation while
		// no work or verification run needs the server.
		StopWhileIdle(
			ctx context.Context, stop func(controlplane.WorkGeneration) bool,
		) (bool, controlplane.ProjectWork, error)
		// InterruptedWork names the work that replacing this process now would interrupt.
		InterruptedWork() controlplane.ProjectWork
		// ReplaceWhileIdle calls replace, with the model state the next
		// server starts with, while a replacement interrupts no work, then
		// ends admission of new work and of model changes.
		ReplaceWhileIdle(replace func(model controlplane.ModelState) bool) (bool, controlplane.ProjectWork)
	}
)

// buildIdentity reads the build this process runs once; see BuildIdentity.
var buildIdentity = sync.OnceValues(selfexe.Digest)

// BuildIdentity is the SHA-256 of the build this process runs, read on first
// use. The project server reports it from Identity. Project startup
// (`highbay` or `highbay --print-link`) and Architect attachment compare it
// with the CLI's build. Registered workers use the running project's MCP
// connection across builds. Distinct local executables can report the same
// version and revision. A server reads its own image (its private copy on
// macOS), so an install that replaces the executable at its original path
// never changes the digest the server reports.
func BuildIdentity() (string, error) { return buildIdentity() }

// NewServer creates fresh management authority for one server lifetime.
// The caller publishes it only after binding the listener and revokes it before closing that listener.
// The herdr-core dialer and the Chorus connector are required but are called
// only when the team is first used. The idle window starts now, so a
// supervisor that starts late still counts the quiet time since construction.
func NewServer(state *State, stop func(), team TeamDependencies) (*Server, error) {
	if team.Lifetime == nil || team.IdleWindow <= 0 || team.DialTerminals == nil || team.ConnectChorus == nil ||
		team.AgentCommand == nil || team.AgentEnv == nil {
		return nil, errors.New("project server requires a team lifetime, a positive idle window, a terminal dialer, a Chorus connector, an agent command builder and an agent environment")
	}
	state.mu.Lock()
	loadErr := state.loadManagedSessions()
	state.mu.Unlock()
	if loadErr != nil {
		return nil, fmt.Errorf("read managed agent sessions: %w", loadErr)
	}
	credential, err := randomCredential()
	if err != nil {
		return nil, err
	}
	build, err := BuildIdentity()
	if err != nil {
		return nil, err
	}
	return &Server{
		build:      build,
		state:      state,
		team:       teamOperation{dependencies: team},
		stop:       stop,
		management: credential,
		links:      map[string]time.Time{},
		sessions:   map[string]string{},
		now:        time.Now,
		idle:       idleActivity{lastRequest: time.Now()},
	}, nil
}

// RestoreBrowserSessions makes the sessions of the server this one replaces
// valid here. It is called once, before the server listens. It refuses, and
// restores nothing, when an entry is not a credential and session id as this
// package issues them, or when two credentials share a session id.
func (s *Server) RestoreBrowserSessions(sessions map[string]string) error {
	ids := make(map[string]bool, len(sessions))
	for credential, id := range sessions {
		random, user := strings.CutPrefix(id, "user-")
		if !user || !issuedCredential(credential) || !issuedCredential(random) || ids[id] {
			return errors.New("the browser sessions to restore are not sessions a project server issued")
		}
		ids[id] = true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	maps.Copy(s.sessions, sessions)
	return nil
}

// PublishRunning atomically publishes this server's private management credential after Listen.
// Publication cannot restore authority after RevokeManagement has permanently withdrawn it.
func (s *Server) PublishRunning(pid int, terminal string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.management == "" {
		return errors.New("project management access has ended")
	}
	return s.state.SaveRunning(Running{PID: pid, Terminal: terminal, ManagementCredential: s.management})
}

// RevokeManagement permanently ends this server's management authority before listener closure.
// A failure to withdraw its private record never restores the memory credential.
func (s *Server) RevokeManagement() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.management = ""
	return s.state.RemoveRunning()
}

// Authenticate derives ownership and caller purpose solely from a trusted
// credential: a bearer credential on every request but one. A browser cannot
// put a header on a WebSocket upgrade, so the terminal stream's upgrade is
// authenticated by its single-use ticket instead, which names the session
// that asked for it and signs nothing but the upgrade of its own role's
// terminal route.
func (s *Server) Authenticate(r *http.Request) (controlplane.Principal, error) {
	principal, err := s.authenticate(r)
	if err != nil {
		return controlplane.Principal{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.admitRequestLocked(r.Context()) {
		return controlplane.Principal{}, errors.New("the project server is stopping")
	}
	return principal, nil
}

// authenticate checks the browser origin and credentials without recording a request.
func (s *Server) authenticate(r *http.Request) (controlplane.Principal, error) {
	owner := s.state.Record.Owner
	if websocket.IsWebSocketUpgrade(r) {
		// A ticket signs one request only: the upgrade that opens its own
		// role's terminal from the project's page.
		grant, ok := s.team.tickets.grant(r.URL.Query().Get("ticket"), s.now())
		if !ok || r.URL.Query().Get("service_key") != grant.serviceKey ||
			r.URL.Path != genhighbayserver.AttachRoleTerminalHighbayPath(grant.role) ||
			r.Header.Get("Origin") != s.state.Origin() {
			return controlplane.Principal{}, errors.New("the terminal ticket is used, expired or not from the project's page")
		}
		return controlplane.Principal{ID: owner, CallerID: grant.caller, Kind: controlplane.CallerUser}, nil
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		return controlplane.Principal{}, errors.New("open the project's views with highbay")
	}
	s.mu.Lock()
	caller := ""
	for credential, id := range s.sessions {
		if credentialEqual(token, credential) {
			caller = id
		}
	}
	management := s.management != "" && credentialEqual(token, s.management)
	s.mu.Unlock()
	if caller != "" {
		// Only the project's own page may use a browser session. A request
		// that changes something must also name that page as its origin,
		// which a browser adds to every such request.
		reads := r.Method == http.MethodGet || r.Method == http.MethodHead
		if r.Header.Get("Sec-Fetch-Site") != "same-origin" || !reads && r.Header.Get("Origin") != s.state.Origin() {
			return controlplane.Principal{}, errors.New("browser session requires a same-origin page request")
		}
		return controlplane.Principal{ID: owner, CallerID: caller, Kind: controlplane.CallerUser}, nil
	}
	if management {
		return controlplane.Principal{ID: owner, CallerID: "management", Kind: controlplane.CallerManagement}, nil
	}
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	for id, role := range s.state.Record.Agents {
		credential, err := readCredential(s.state.AgentFile(id))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return controlplane.Principal{}, err
		}
		if credentialEqual(token, credential) {
			// The program grants nothing: a call without it, or with another
			// program's, is refused only for a report or activity of a role
			// the session no longer runs.
			program := r.Header.Get(ProgramHeader)
			if program != "" && !validProgramID(program) && !validManagedProgramID(program) {
				return controlplane.Principal{}, errors.New("the " + ProgramHeader + " header is not a program_id")
			}
			// The terminal grants nothing either: RecordRoleProgress decides
			// whether a report counts as made in it.
			var terminal string
			if address := r.Header.Get(ManagedTerminalHeader); validTerminalAddress(address) {
				terminal = address
			}
			return controlplane.Principal{
				ID: owner, CallerID: id, Kind: controlplane.CallerKind(role.Role), Program: program,
				Terminal: terminal,
			}, nil
		}
	}
	return controlplane.Principal{}, errors.New("session or credential is no longer valid; run highbay in the project folder, or ask your coding agent to open Highbay views")
}

// Handler mounts the generated project contract and guards every page, HTTP, and MCP response.
// The composition root owns the single public GET /views shell in application.
func (s *Server) Handler(application http.Handler) http.Handler {
	mux := goahttp.NewMuxer()
	endpoints := genproject.NewEndpoints(s)
	server := genprojectserver.New(endpoints, mux, controlplane.StrictJSONRequestDecoder, goahttp.ResponseEncoder, nil, nil)
	server.ApplyUpdate = controlplane.RequireBrowserPageBuild(server.ApplyUpdate)
	genprojectserver.Mount(mux, server)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		if r.Host != s.state.Address() || r.Header.Get("Origin") != "" && r.Header.Get("Origin") != s.state.Origin() {
			writeAccessError(w, r, http.StatusForbidden, "forbidden", "request must use the project's own address and page")
			return
		}
		site := r.Header.Get("Sec-Fetch-Site")
		shell := r.Method == http.MethodGet && r.URL.Path == "/views"
		// Navigation can come from any site, including a browser extension.
		// Only the fixed shell is public; its fragment exchange remains same-origin.
		navigation := shell && r.Header.Get("Sec-Fetch-Mode") == "navigate" &&
			r.Header.Get("Sec-Fetch-Dest") == "document"
		if site != "" && site != "same-origin" && !navigation && !(shell && (site == "none" || site == "same-site")) {
			writeAccessError(w, r, http.StatusForbidden, "forbidden", "request must come from the project's own page; run highbay in the project folder, or ask your coding agent to open Highbay views")
			return
		}
		// A visible workspace waits for changes continuously. It keeps the
		// idle timer awake. The read ends when the server shuts down.
		activity := &requestActivity{
			following: r.Method == http.MethodGet && r.URL.Path == genhighbayserver.WaitForChangesHighbayPath(),
		}
		r = r.WithContext(context.WithValue(r.Context(), requestActivityKey{}, activity))
		defer s.finishRequest(activity)
		if strings.HasPrefix(r.URL.Path, "/project/") {
			if r.URL.Path == "/project/browser-session" && r.Method == http.MethodPost {
				if site != "same-origin" {
					writeAccessError(w, r, http.StatusForbidden, "forbidden", "open the project's views with highbay")
					return
				}
			} else {
				principal, err := s.Authenticate(r)
				if err != nil {
					writeAccessError(w, r, http.StatusUnauthorized, "unauthorized", "open the project's views with highbay")
					return
				}
				r = r.WithContext(controlplane.WithPrincipal(r.Context(), principal))
			}
			mux.ServeHTTP(w, r)
			return
		}
		if address := r.Header.Get(ManagedTerminalHeader); validTerminalAddress(address) {
			r = r.WithContext(controlplane.WithMCPToolObserver(r.Context(), func(principal controlplane.Principal) {
				s.team.observed.managedToolAdmitted(principal.CallerID, address)
			}))
		}
		application.ServeHTTP(w, r)
	})
}

// Identity proves the answering address belongs to the CLI's project.
func (s *Server) Identity(ctx context.Context) (*genproject.ProjectIdentity, error) {
	if err := managementOnly(ctx, "identity"); err != nil {
		return nil, err
	}
	s.state.mu.Lock()
	r := s.state.Record
	s.state.mu.Unlock()
	return &genproject.ProjectIdentity{
		ProjectID: r.ID, Directory: r.Directory, Owner: r.Owner, Build: s.build, Version: s.version(),
	}, nil
}

// Stop requests the composition root's ordered shutdown without blocking its own HTTP request.
func (s *Server) Stop(ctx context.Context) error {
	if err := managementOnly(ctx, "stop"); err != nil {
		return err
	}
	s.stop()
	return nil
}

// BindShutdownWork connects the control plane's work before listening. The
// elapsed-idle stop and an in-place replacement both consult this owner. The
// assignment supervisor starts with the control plane, before this call, so
// the idle stop reads the owner under Server.mu.
func (s *Server) BindShutdownWork(work ShutdownWork) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.shutdownWork = work
}

// BrowserLink creates a short-lived value usable for one browser exchange only.
func (s *Server) BrowserLink(ctx context.Context) (*genproject.BrowserLinkResult, error) {
	if err := managementOnly(ctx, "browser_link"); err != nil {
		return nil, err
	}
	return s.newBrowserLink()
}

// BindStatusReader installs the read-only project view before the server listens.
func (s *Server) BindStatusReader(read func(context.Context) (*genproject.ProjectStatus, error)) {
	s.status = read
}

// Status returns the project's public presentation facts to local management.
func (s *Server) Status(ctx context.Context) (*genproject.ProjectStatus, error) {
	if err := managementOnly(ctx, "status"); err != nil {
		return nil, err
	}
	if s.status == nil {
		return nil, &genproject.TeamUnavailable{Name: "team_unavailable", Cause: "project_state"}
	}
	return s.status(ctx)
}

// BindViewsOpener supplies the local browser effect before the server listens.
func (s *Server) BindViewsOpener(open func(context.Context, string) error) {
	s.openViews = open
}

// OpenViews opens a fresh session link via the local browser integration.
// The control plane checks the caller purpose before invoking this callback.
func (s *Server) OpenViews(ctx context.Context) error {
	if s.openViews == nil {
		return errors.New("local browser opener is unavailable")
	}
	link, err := s.newBrowserLink()
	if err != nil {
		return err
	}
	if err := s.openViews(ctx, link.URL); err != nil {
		// The command error may contain the link, which grants user authority.
		return errors.New("the local browser could not open Highbay views")
	}
	return nil
}

// ExchangeBrowserLink atomically consumes one valid link and creates a random
// session that exists only in this server's memory. The page stores the
// returned credential and sends it as a bearer header.
func (s *Server) ExchangeBrowserLink(ctx context.Context, p *genproject.ExchangeBrowserLinkPayload) (*genproject.BrowserSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var expires time.Time
	link := ""
	for credential, expiry := range s.links {
		if credentialEqual(p.Link, credential) {
			link, expires = credential, expiry
		}
	}
	exists := link != ""
	if !exists || !s.now().Before(expires) {
		delete(s.links, link)
		return nil, genproject.MakeUnprocessable(errors.New("browser link is used or expired; open the project's views with highbay"))
	}
	if !s.admitRequestLocked(ctx) {
		return nil, genproject.MakeUnprocessable(errors.New("the project server is stopping; open a fresh link with highbay"))
	}
	if s.sessionsHandedOver {
		return nil, genproject.MakeUnprocessable(errors.New("the project server is being replaced by another build; open a fresh link with highbay once it answers"))
	}
	token, err := randomCredential()
	if err != nil {
		return nil, err
	}
	id, err := randomCredential()
	if err != nil {
		return nil, err
	}
	delete(s.links, link)
	s.sessions[token] = "user-" + id
	return s.sessionResult(token), nil
}

// GetBrowserSession tells a reloaded page or a sibling tab that the session
// credential it stored is still valid, returning that credential and the
// project's name. Any other caller, and a credential this server does not
// know (every one issued before a restart), is unauthorized.
func (s *Server) GetBrowserSession(ctx context.Context) (*genproject.BrowserSession, error) {
	principal, ok := controlplane.PrincipalFromContext(ctx)
	if ok && controlplane.OperationAllowed(principal.Kind, "get_browser_session") {
		s.mu.Lock()
		defer s.mu.Unlock()
		for token, caller := range s.sessions {
			if caller == principal.CallerID {
				return s.sessionResult(token), nil
			}
		}
	}
	return nil, genproject.MakeUnauthorized(errors.New("open the project's views with highbay"))
}

// issuedCredential reports whether value has the form randomCredential
// returns: 64 lowercase hexadecimal characters.
func issuedCredential(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, c := range value {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// managementOnly checks trusted caller purpose rather than naming conventions or payload claims.
func managementOnly(ctx context.Context, operation string) error {
	p, ok := controlplane.PrincipalFromContext(ctx)
	if !ok || !controlplane.OperationAllowed(p.Kind, operation) {
		return genproject.MakeForbidden(errors.New("this operation requires the highbay command's management credential"))
	}
	return nil
}

// credentialEqual compares opaque credentials without leaking their common prefix.
func credentialEqual(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

// writeAccessError preserves the generated service error shape even before routing or authentication.
func writeAccessError(w http.ResponseWriter, r *http.Request, status int, name, message string) {
	accessErr := genproject.MakeForbidden(errors.New(message))
	accessErr.Name = name
	response := goahttp.NewErrorResponse(r.Context(), accessErr)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := goahttp.ResponseEncoder(r.Context(), w).Encode(response); err != nil {
		otel.Handle(err)
	}
}

// newBrowserLink mints a browser-only authority shared by the CLI and fixed
// opener paths. The opener's caller never receives the credential.
func (s *Server) newBrowserLink() (*genproject.BrowserLinkResult, error) {
	token, err := randomCredential()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for link, expires := range s.links {
		if !now.Before(expires) {
			delete(s.links, link)
		}
	}
	expires := now.Add(2 * time.Minute)
	s.links[token] = expires
	return &genproject.BrowserLinkResult{URL: s.state.Origin() + "/views#link=" + token, ExpiresAt: expires.Format(time.RFC3339Nano)}, nil
}

// sessionResult binds the page's drafts to the saved project, even if a different
// project later uses its folder name and port. The random project ID stays private.
// The server version and page build let an open page detect an upgrade.
func (s *Server) sessionResult(credential string) *genproject.BrowserSession {
	scope := sha256.Sum256([]byte("highbay.browser-drafts\x00" + s.state.Record.ID))
	return &genproject.BrowserSession{
		Session:     credential,
		DraftScope:  hex.EncodeToString(scope[:]),
		ProjectName: filepath.Base(s.state.Record.Directory),
		Version:     s.version(),
		UIBuild:     controlplane.ViewsPageScriptSHA256,
	}
}

// registerAgent saves one singleton role's current folder, preserving its stable handle and credential.
// The team operation lock serializes admissions; state.mu owns record and credential writes.
func (s *Server) registerAgent(handle string, agent agentRecord) (string, error) {
	return s.registerSlotAgent(handle, true, agent)
}

// registerSlotAgent saves one worker or design role's folder and optional service key.
// When matchSingleRole is true, an existing single registration of agent.Role keeps its
// handle and credential; when false, registration targets the exact slot handle.
func (s *Server) registerSlotAgent(handle string, matchSingleRole bool, agent agentRecord) (string, error) {
	if err := validateAgent(handle, agent); err != nil {
		return "", err
	}
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	return s.registerSlotAgentLocked(handle, matchSingleRole, agent)
}

// registerSlotAgentLocked saves a validated registration while the caller
// holds the state lock. A managed Skeptic also reserves its Program there.
func (s *Server) registerSlotAgentLocked(handle string, matchSingleRole bool, agent agentRecord) (string, error) {
	if matchSingleRole {
		for existing, registered := range s.state.Record.Agents {
			if registered.Role != agent.Role {
				continue
			}
			if _, err := readCredential(s.state.AgentFile(existing)); err != nil {
				return "", &teamStateFailure{path: s.state.AgentFile(existing), err: err}
			}
			agent.Terminal = registered.Terminal
			if registered == agent {
				return existing, nil
			}
			s.state.Record.Agents[existing] = agent
			if err := s.state.save(); err != nil {
				if !fileReplaced(err) {
					s.state.Record.Agents[existing] = registered
				}
				return "", s.recordWriteFailure(err)
			}
			return existing, nil
		}
	} else if registered, exists := s.state.Record.Agents[handle]; exists {
		if registered.Role != agent.Role {
			return "", errors.New("agent handle already owns another role")
		}
		if _, err := readCredential(s.state.AgentFile(handle)); err != nil {
			return "", &teamStateFailure{path: s.state.AgentFile(handle), err: err}
		}
		agent.Terminal = registered.Terminal
		if registered == agent {
			return handle, nil
		}
		s.state.Record.Agents[handle] = agent
		if err := s.state.save(); err != nil {
			if !fileReplaced(err) {
				s.state.Record.Agents[handle] = registered
			}
			return "", s.recordWriteFailure(err)
		}
		return handle, nil
	}
	if _, exists := s.state.Record.Agents[handle]; exists {
		return "", errors.New("agent handle already owns another role")
	}
	retired := s.state.Record.RetiredAgentRoles
	retiredRole, wasRetired := retired[handle]
	if wasRetired && retiredRole != agent.Role {
		return "", errors.New("agent handle already belongs to another recorded role")
	}
	token, err := randomCredential()
	if err != nil {
		return "", err
	}
	agents := filepath.Join(s.state.Dir, "agents")
	if err := os.MkdirAll(agents, 0o700); err != nil {
		return "", &teamStateFailure{path: agents, dir: true, write: true, err: err}
	}
	if err := privateDirectory(agents); err != nil {
		return "", &teamStateFailure{path: agents, dir: true, err: err}
	}
	if err := writePrivate(s.state.AgentFile(handle), []byte(token)); err != nil {
		return "", &teamStateFailure{path: s.state.AgentFile(handle), write: true, err: err}
	}
	if wasRetired {
		history := maps.Clone(retired)
		delete(history, handle)
		s.state.Record.RetiredAgentRoles = history
	}
	s.state.Record.Agents[handle] = agent
	if err := s.state.save(); err != nil {
		if fileReplaced(err) {
			// The saved record names the agent, so its credential stays.
			return "", s.recordWriteFailure(err)
		}
		delete(s.state.Record.Agents, handle)
		s.state.Record.RetiredAgentRoles = retired
		return "", errors.Join(s.recordWriteFailure(err), os.Remove(s.state.AgentFile(handle)))
	}
	return handle, nil
}

// retireAgentLocked revokes one agent's credential while preserving the role
// used to display its past messages. The caller holds state.mu. If the record
// write fails, a retry can finish retirement after the credential was removed.
func (s *Server) retireAgentLocked(handle string) error {
	agent, found := s.state.Record.Agents[handle]
	if !found {
		return s.state.saveManagedSessionLocked(handle, managedAgentSession{})
	}
	path := s.state.AgentFile(handle)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return &teamStateFailure{path: path, write: true, err: err}
	}
	before := s.state.Record.RetiredAgentRoles
	after := make(map[string]string, len(before)+1)
	maps.Copy(after, before)
	after[handle] = agent.Role
	s.state.Record.RetiredAgentRoles = after
	delete(s.state.Record.Agents, handle)
	if err := s.state.save(); err != nil {
		if !fileReplaced(err) {
			s.state.Record.Agents[handle] = agent
			s.state.Record.RetiredAgentRoles = before
		}
		return s.recordWriteFailure(err)
	}
	return s.state.saveManagedSessionLocked(handle, managedAgentSession{})
}
