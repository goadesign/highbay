// Package project owns the private state and credentials of one local Highbay project.
package project

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/testwriter"
)

type (
	// State is one physical project's durable identity. The server holds its card-store lock while changing it.
	State struct {
		// Dir holds every private artifact belonging to this project.
		Dir string
		// Record's ID, Directory, Owner, and Port are immutable while the server runs.
		// Access mutable fields or copy the whole record under mu.
		Record Record
		// sessions holds the project's managed-agent lifecycle record under mu.
		sessions map[string]managedAgentSession
		// syncFolder makes the state folder's entries durable after a file
		// in it was replaced. Every State this package returns uses
		// syncDirectory; a test replaces it to make that step fail.
		syncFolder func(dir string) error
		// mu serializes the running server's credential and record changes.
		// Progress reporting takes the control plane's lock before mu.
		// Read assignments before taking mu.
		mu sync.Mutex
	}
	// Record is the durable project identity; agent credentials live in separate private files.
	Record struct {
		// ID is the stable project identity checked by the CLI at the saved address.
		ID string `json:"id"`
		// Directory is the physical folder, independent of any Git root.
		Directory string `json:"directory"`
		// Owner is the immutable operating-system account identity.
		Owner string `json:"owner"`
		// Port is selected once and reused so existing agent connections survive restart.
		Port int `json:"port"`
		// Team is the stable Chorus team name, selected once by the server.
		Team string `json:"team,omitempty"`
		// SavedChoices remembers the last valid worker settings for each role.
		SavedChoices map[string]roleChoice `json:"saved_choices,omitempty"`
		// MaxParallelBuilders is the maximum for future builds. Zero means the owner
		// has not chosen a cap and the project uses its supported maximum.
		MaxParallelBuilders int `json:"max_parallel_builders,omitempty"`
		// DismissedNotices contains the known recommendations dismissed by this user.
		DismissedNotices []string `json:"dismissed_notices,omitempty"`
		// PersonQuestions holds the agent questions awaiting the owner,
		// answered-not-yet-delivered answers, and silently dismissed
		// questions. A record is deleted once its answer is delivered or it
		// is withdrawn; Project channel holds the history.
		PersonQuestions []personQuestion `json:"person_questions,omitempty"`
		// Agents maps each stable actor ID to its trusted role and working folder; secrets are separate files.
		Agents map[string]agentRecord `json:"agents"`
		// RetiredAgentRoles preserves author roles after credentials are revoked.
		// Writers replace the map so readers can use it after releasing State.mu.
		RetiredAgentRoles map[string]string `json:"retired_agent_roles,omitempty"`
	}
	// agentRecord is the sole persisted role and working-folder contract for one stable handle.
	agentRecord struct {
		Role       string `json:"role"`
		Folder     string `json:"folder"`
		ServiceKey string `json:"service_key,omitempty"`
		Terminal   string `json:"terminal,omitempty"`
	}
	// personQuestion is one agent question to the project owner, saved when
	// the agent calls ask_person and deleted once its answer has been
	// delivered to the asker or the asker withdraws it. State is open while
	// Needs you shows it, answered while its answer awaits delivery in the
	// asker's next work-read, ask_person, or withdraw_question result, and dismissed
	// when the owner silently dismissed it. ChangeID empty means the
	// question is about the whole project. Seq and SentAtMs identify the
	// Project channel service post carrying the question (0 until posted).
	personQuestion struct {
		ID         string     `json:"id"`
		Role       string     `json:"role"`
		Handle     string     `json:"handle"`
		ServiceKey string     `json:"service_key,omitempty"`
		ChangeID   string     `json:"change_id,omitempty"`
		Question   string     `json:"question"`
		Context    string     `json:"context"`
		State      string     `json:"state"`
		Seq        int        `json:"seq,omitempty"`
		SentAtMs   int64      `json:"sent_at_ms,omitempty"`
		AskedAt    time.Time  `json:"asked_at"`
		Answer     string     `json:"answer,omitempty"`
		AnsweredAt *time.Time `json:"answered_at,omitempty"`
	}
	// Lock serializes CLI starts until an answering server owns the existing store lock.
	Lock struct {
		// file holds the exclusive project start lock until Close.
		file *os.File
	}
	// Running publishes one server's management access, never the authority for liveness.
	Running struct {
		// PID identifies the owned process for diagnostics, never for liveness decisions.
		PID int `json:"pid"`
		// Terminal identifies the herdr-core terminal that owns this server program.
		Terminal string `json:"terminal"`
		// ManagementCredential is accepted only by the server that published this record.
		ManagementCredential string `json:"management_credential"`
	}
	// unsyncedReplace reports a private file whose new content replaced the
	// old content, so every reader on this machine already sees it, but whose
	// folder could not be synced afterwards: the replacement may not survive
	// a power loss or an operating-system crash. writePrivate and writeJSON
	// return it; fileReplaced recognizes it.
	unsyncedReplace struct {
		// err is the failure to open, sync or close the folder.
		err error
	}
)

const (
	// SkepticFolder names the isolated working directory inside the private
	// skeptic-<id> sibling folder so highbay stdio identifies CallerSkeptic
	// deterministically and never runs inside the project's Git workspace.
	SkepticFolder = ".highbay-skeptic"
	// freePortAttempts bounds how many free ports Initialize asks the kernel for while each
	// offer is a port another project saved. The kernel offers ports across its ephemeral
	// range, so even many saved ports rarely take a second try; the bound only ends the loop.
	freePortAttempts = 20
	// projectAttachmentsPrefix names the private sibling folder under root that stores
	// user-uploaded conversation attachments separately from State.Dir credentials and
	// outside the project's Git workspace.
	projectAttachmentsPrefix = "attachments-"
	// projectSkepticPrefix names the private sibling folder under root where the
	// read-only Skeptic coding agent runs outside both State.Dir credentials and
	// the project's Git workspace.
	projectSkepticPrefix = "skeptic-"
)

var (
	// ErrProjectReplaced reports that a project's state folder was removed, or
	// now holds another project, since the caller read it. Reopen returns it.
	ErrProjectReplaced = errors.New("the project's state folder was removed or now holds another project")
	// errNotPrivateFolder refuses a state folder that is a link, can be opened by another
	// account, or belongs to another account; stateFolderError names its repair.
	errNotPrivateFolder = errors.New("project state directory must be private and owned by this account")
	// errNotPrivateFile refuses a state file that is a link, can be read by another account,
	// or belongs to another account; stateFileError names its repair.
	errNotPrivateFile = errors.New("project state file must be private and owned by this account")
)

// Discover finds the nearest existing physical project record, or prepares a new project folder.
// It never considers the Git root. Call Initialize only after StartLock.
func Discover(root, directory string) (*State, error) {
	physical, err := abspath.Stored(directory)
	if err != nil {
		return nil, err
	}
	if st, found, repairErr := discoverRepositoryWorktreeState(root, physical); repairErr != nil {
		return nil, repairErr
	} else if found {
		return st, nil
	}
	if st, found, skepticErr := discoverSkepticState(root, physical); skepticErr != nil {
		return nil, skepticErr
	} else if found {
		return st, nil
	}
	for candidate := physical; ; candidate = filepath.Dir(candidate) {
		dir := projectDirectory(root, candidate)
		var record Record
		err := readJSON(filepath.Join(dir, "project.json"), &record)
		if err == nil {
			if err := validateRecord(record, candidate); err != nil {
				return nil, stateFileError(dir, candidate, err)
			}
			return &State{Dir: dir, Record: record, syncFolder: syncDirectory}, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, recordReadError(dir, candidate, err)
		}
		if filepath.Dir(candidate) == candidate {
			break
		}
	}
	return &State{Dir: projectDirectory(root, physical), Record: Record{Directory: physical}, syncFolder: syncDirectory}, nil
}

// Open loads the initialized project whose private state folder dir the
// `highbay` command found with Discover and passed to the project server it
// launched, so the server serves exactly that state and never derives a
// folder from its own environment. dir must be the absolute, physical
// (symlink-free) path of a folder private to this account, hold a valid
// project record whose project folder exists and is named by its stored
// physical path, carry the name Discover derives from that folder, and lie
// outside it; otherwise Open refuses, naming dir and
// never a credential. A folder without a record was never initialized by `highbay`.
func Open(dir string) (*State, error) {
	if !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("project state folder %q is not an absolute path; start the project with highbay", dir)
	}
	if err := privateDirectory(dir); err != nil {
		return nil, fmt.Errorf("project state folder %s: %w", dir, err)
	}
	physical, err := abspath.Eval(dir)
	if err != nil {
		return nil, fmt.Errorf("project state folder %s: %w", dir, err)
	}
	if physical != dir {
		return nil, fmt.Errorf("project state folder %s is not its physical path %s; start the project with highbay", dir, physical)
	}
	var record Record
	err = readJSON(filepath.Join(dir, "project.json"), &record)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("project state folder %s holds no project; start the project with highbay", dir)
	}
	if err != nil {
		return nil, fmt.Errorf("project state folder %s: %w", dir, err)
	}
	// The record's project folder is compared with the path the volume stores
	// for it, resolved here as Discover resolves it and never taken from the
	// record itself: a record that names its folder by a relative path, through
	// a link or in another spelling is not one `highbay` wrote.
	if !filepath.IsAbs(record.Directory) {
		return nil, fmt.Errorf("project state folder %s: invalid project record", dir)
	}
	project, err := abspath.Stored(record.Directory)
	if err != nil {
		return nil, fmt.Errorf("project state folder %s: project folder %s: %w", dir, record.Directory, err)
	}
	if project != record.Directory {
		return nil, fmt.Errorf("project state folder %s names its project folder %s, which is not that folder's stored path %s", dir, record.Directory, project)
	}
	if err := validateRecord(record, project); err != nil {
		return nil, fmt.Errorf("project state folder %s: %w", dir, err)
	}
	if projectDirectory(filepath.Dir(dir), record.Directory) != dir {
		return nil, fmt.Errorf("project state folder %s does not belong to the project folder %s", dir, record.Directory)
	}
	inside, err := abspath.Within(record.Directory, dir)
	if err != nil {
		return nil, fmt.Errorf("project state folder %s: %w", dir, err)
	}
	if inside {
		return nil, fmt.Errorf("project state folder %s must lie outside the project folder %s", dir, record.Directory)
	}
	return &State{Dir: dir, Record: record, syncFolder: syncDirectory}, nil
}

// InspectProjects reads the saved records of every project folder in root, the
// operator directory where Discover places all projects of this account. A
// missing root returns nil, nil; a root this account cannot list returns its
// repair error. Every valid project is returned alongside per-folder errors for
// any project-* directory that is not private, has an unreadable or damaged
// project.json, or is missing project.json after creating state beyond start.lock.
func InspectProjects(root string) ([]*State, []error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, []error{stateFolderError(root, err)}
	}
	states := make([]*State, 0, len(entries))
	var errs []error
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "project-") {
			continue
		}
		dir := filepath.Join(root, entry.Name())
		if err := privateDirectory(dir); err != nil {
			errs = append(errs, stateFolderError(dir, err))
			continue
		}
		var record Record
		err := readJSON(filepath.Join(dir, "project.json"), &record)
		if errors.Is(err, os.ErrNotExist) {
			uninitialized, checkErr := isUninitializedProjectDir(dir)
			if checkErr != nil {
				errs = append(errs, checkErr)
				continue
			}
			if uninitialized {
				continue
			}
			errs = append(errs, fmt.Errorf(
				"the Highbay project state folder %s is missing project.json; restore it from a backup or move %s out of %s, then try again",
				dir, dir, root,
			))
			continue
		}
		if err != nil {
			errs = append(errs, inspectRecordError(dir, err))
			continue
		}
		if !filepath.IsAbs(record.Directory) || projectDirectory(root, record.Directory) != dir {
			errs = append(errs, inspectRecordError(dir, errors.New("project state folder does not match stored directory")))
			continue
		}
		if err := validateRecord(record, record.Directory); err != nil {
			errs = append(errs, stateFileError(dir, record.Directory, err))
			continue
		}
		states = append(states, &State{Dir: dir, Record: record, syncFolder: syncDirectory})
	}
	return states, errs
}

// StartLock bounds waiting for a concurrent start and serializes start, attach,
// stop and project-state removal. Each attempt opens the current lock path,
// creating the state folder when it is missing.
func (s *State) StartLock(ctx context.Context) (*Lock, error) {
	return awaitStartLock(ctx, func() (*Lock, error) {
		if err := os.MkdirAll(s.Dir, 0o700); err != nil {
			return nil, fmt.Errorf("project state folder %s could not be created: %w; make %s a folder this account can write, then try again", s.Dir, err, filepath.Dir(s.Dir))
		}
		lock, err := s.tryStartLock()
		if errors.Is(err, os.ErrNotExist) {
			// A removal took the folder after MkdirAll: the next attempt
			// creates it again.
			return nil, nil
		}
		return lock, err
	})
}

// Reopen takes the start lock of a project this process read earlier and
// reloads its record under that lock, as a reconnecting `highbay stdio`
// session does before it starts the project's server. It refuses with
// ErrProjectReplaced when the state folder or its record is gone, or when the
// record now names a project other than id: a removal, or a new project for
// the same folder, finished since the earlier read. Unlike StartLock and
// Initialize, it never creates a folder or a record. The caller closes the
// returned lock.
func (s *State) Reopen(ctx context.Context, id string) (*Lock, error) {
	lock, err := awaitStartLock(ctx, func() (*Lock, error) {
		lock, err := s.tryStartLock()
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrProjectReplaced
		}
		return lock, err
	})
	if err != nil {
		return nil, err
	}
	if err := s.reload(id); err != nil {
		return nil, errors.Join(err, lock.Close())
	}
	return lock, nil
}

// Close releases a start lock after the server has answered or the attempt has failed.
func (l *Lock) Close() error {
	return errors.Join(syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN), l.file.Close())
}

// Error says that the file was replaced and why its folder was not synced.
func (e *unsyncedReplace) Error() string {
	return "the file was replaced but its folder could not be synced: " + e.err.Error()
}

// Unwrap returns the folder failure.
func (e *unsyncedReplace) Unwrap() error { return e.err }

// LockGuideLaunch serializes a managed guide's terminal launch and terminal-ID
// persistence against early-starting `highbay stdio` children in the same project.
func (s *State) LockGuideLaunch(ctx context.Context) (*Lock, error) {
	if err := privateDirectory(s.Dir); err != nil {
		return nil, stateFolderError(s.Dir, err)
	}
	path := filepath.Join(s.Dir, "guide-launch.lock")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, stateFolderError(s.Dir, err)
	}
	for {
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
			return &Lock{file: f}, nil
		} else if !errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errors.Join(err, f.Close())
		}
		select {
		case <-ctx.Done():
			return nil, errors.Join(ctx.Err(), f.Close())
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// WaitForGuideLaunch waits until any in-flight managed guide launch finishes
// persisting its terminal address in project.json. It never creates files.
func (s *State) WaitForGuideLaunch(ctx context.Context) (err error) {
	path := filepath.Join(s.Dir, "guide-launch.lock")
	f, openErr := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if errors.Is(openErr, os.ErrNotExist) {
		return nil
	}
	if openErr != nil {
		return openErr
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	for {
		if lockErr := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); lockErr == nil {
			return syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		} else if !errors.Is(lockErr, syscall.EWOULDBLOCK) {
			return lockErr
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// Initialize creates the owner and fixed port once under StartLock.
func (s *State) Initialize(owner string) (bool, error) {
	return s.initialize(owner, freeLoopbackPort)
}

// initialize is Initialize with the source of free ports, which tests replace.
func (s *State) initialize(owner string, freePort func() (int, error)) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	record, found, err := s.readRecord()
	if err != nil {
		return false, err
	}
	if found {
		s.Record = record
		return false, s.clearObservedAbsence()
	}
	id, err := randomCredential()
	if err != nil {
		return false, err
	}
	others, err := s.otherProjects()
	if err != nil {
		return false, err
	}
	saved := make(map[int]bool, len(others))
	for _, other := range others {
		saved[other.Record.Port] = true
	}
	port := 0
	for attempt := 0; port == 0; attempt++ {
		if attempt == freePortAttempts {
			return false, fmt.Errorf("no free loopback port that another Highbay project has not saved was found in %d tries; try again", freePortAttempts)
		}
		offered, err := freePort()
		if err != nil {
			return false, err
		}
		if !saved[offered] {
			port = offered
		}
	}
	s.Record = Record{ID: id, Directory: s.Record.Directory, Owner: owner, Port: port, Agents: map[string]agentRecord{}}
	if err := s.save(); err != nil {
		return false, err
	}
	return true, nil
}

// Address is the sole permitted HTTP authority, reused after every server restart.
func (s *State) Address() string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(s.Record.Port)) }

// Origin is the exact browser origin; localhost and other loopback spellings are refused.
func (s *State) Origin() string { return "http://" + s.Address() }

// TeamName returns the project's Chorus swarm name: the saved Team field when
// persisted, or the deterministic name derived from Directory and ID before the
// team's first save.
func (s *State) TeamName() string {
	if s.Record.Team != "" {
		return s.Record.Team
	}
	return teamName(filepath.Base(s.Record.Directory), s.Record.ID)
}

// CardsDir is the existing writer-lock owner's directory inside this project's state.
func (s *State) CardsDir() string { return filepath.Join(s.Dir, "cards") }

// AttachmentsDir returns the private sibling directory under the project state root that
// stores user-uploaded conversation attachments separately from credentials and worktrees.
func (s *State) AttachmentsDir() string {
	return filepath.Join(filepath.Dir(s.Dir), projectAttachmentsPrefix+s.Record.ID)
}

// SkepticDir returns the isolated working directory under the project state root
// where the read-only Skeptic role runs outside both credentials and the Git workspace.
func (s *State) SkepticDir() string {
	parent := filepath.Dir(s.Dir)
	if stored, err := abspath.Stored(parent); err == nil {
		parent = stored
	}
	return filepath.Join(parent, projectSkepticPrefix+s.Record.ID, SkepticFolder)
}

// AgentFile names a private credential whose contents never belong in an argument or label.
func (s *State) AgentFile(id string) string { return filepath.Join(s.Dir, "agents", id) }

// AgentCredential reads the bearer credential of the registered agent handle,
// which `highbay stdio` presents to /mcp on that agent's behalf. A missing file
// returns an error that matches os.ErrNotExist; a file that is not private to
// this account or does not hold a credential is refused without its bytes.
func (s *State) AgentCredential(handle string) (string, error) {
	return readCredential(s.AgentFile(handle))
}

// SaveRunning records a server that already holds the existing writer lock and listener.
func (s *State) SaveRunning(record Running) error {
	if err := s.clearObservedAbsence(); err != nil {
		return err
	}
	return writeJSON(filepath.Join(s.Dir, "running.json"), record, s.syncFolder)
}

// RemoveRunning withdraws management access before the listener closes, or removes stale startup state.
func (s *State) RemoveRunning() error {
	err := os.Remove(filepath.Join(s.Dir, "running.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// ReadRunning reads the last server record; only the writer lock establishes liveness.
func (s *State) ReadRunning() (Running, error) {
	var r Running
	if err := readJSON(filepath.Join(s.Dir, "running.json"), &r); err != nil {
		return Running{}, err
	}
	if len(r.ManagementCredential) != 64 {
		return Running{}, errors.New("invalid running management credential")
	}
	if _, err := hex.DecodeString(r.ManagementCredential); err != nil {
		return Running{}, errors.New("invalid running management credential")
	}
	return r, nil
}

// ReadSettings returns one owner-private startup configuration. The CLI validates it before SaveSettings.
func (s *State) ReadSettings(kind string) ([]byte, error) {
	if kind != "verification" && kind != "promotion" {
		return nil, errors.New("unknown project settings")
	}
	return readPrivate(filepath.Join(s.Dir, kind+".json"))
}

// SaveSettings atomically replaces a validated startup configuration under the caller's StartLock.
func (s *State) SaveSettings(kind string, raw []byte) error {
	if kind != "verification" && kind != "promotion" {
		return errors.New("unknown project settings")
	}
	return writePrivate(filepath.Join(s.Dir, kind+".json"), raw)
}

// RemoveSettings removes only the named startup settings, taking effect at the next server start.
func (s *State) RemoveSettings(kind string) error {
	if kind != "verification" && kind != "promotion" {
		return errors.New("unknown project settings")
	}
	err := os.Remove(filepath.Join(s.Dir, kind+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// otherProjects reads the saved records of the other projects in this project's operator
// folder, where Discover places every project of this account. A record that cannot be
// read is skipped rather than failing this project: its own project cannot start until
// it is repaired, and Discover reports it, with its path, in that project's folder. An
// operator folder this account cannot list is reported with that folder's repair.
func (s *State) otherProjects() ([]*State, error) {
	root := filepath.Dir(s.Dir)
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, stateFolderError(root, err)
	}
	others := make([]*State, 0, len(entries))
	for _, entry := range entries {
		dir := filepath.Join(root, entry.Name())
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "project-") || dir == s.Dir {
			continue
		}
		var record Record
		if err := readJSON(filepath.Join(dir, "project.json"), &record); err != nil {
			continue
		}
		others = append(others, &State{Dir: dir, Record: record, syncFolder: syncDirectory})
	}
	return others, nil
}

// freeLoopbackPort briefly binds and releases a loopback port the kernel reports free.
// The answer is a snapshot: another process can take the port before the server binds it.
func freeLoopbackPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		return 0, err
	}
	return port, nil
}

// recordReadError explains why the record of the project folder project, kept in its
// private state folder dir, could not be read. A permission error can come from a folder
// above the record rather than from the record: when dir, or the operator folder that
// holds every project's state folder, is closed to this account or belongs to another
// account, the record's repair cannot be applied (chmod on a file inside a folder this
// account cannot search fails too), so that folder is named with its own repair. The
// folder's message does not claim a project exists, since a closed folder hides whether
// it holds a record.
func recordReadError(dir, project string, err error) error {
	if !errors.Is(err, os.ErrPermission) {
		return stateFileError(dir, project, err)
	}
	folderErr := privateDirectory(dir)
	switch {
	case folderErr == nil:
		return stateFileError(dir, project, err)
	case errors.Is(folderErr, os.ErrPermission):
		return stateFolderError(filepath.Dir(dir), folderErr)
	default:
		return stateFolderError(dir, folderErr)
	}
}

// stateFileError names the record of the project folder project, kept in its private
// state folder dir, and the step that repairs it: a record this account cannot read
// gets its permissions back, and a damaged one is restored, or its folder set aside so
// the project folder starts again as a new, empty project. Discovery walks up through
// parent folders, so project can be a parent of the folder where Highbay starts; the step
// names project as the folder to start Highbay in, since a start in a subfolder would
// create a new project for that subfolder instead.
func stateFileError(dir, project string, err error) error {
	path := filepath.Join(dir, "project.json")
	if errors.Is(err, errNotPrivateFile) || errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.ELOOP) {
		return fmt.Errorf("the record of the Highbay project in %s cannot be read: %s: %w; make it a regular file of this account that only this account can read and write (chmod 600 %s, and chown it to this account if another account owns it), then try again", project, path, err, path)
	}
	return fmt.Errorf("the record of the Highbay project in %s is damaged: %s: %w; restore it from a backup and try again, or move the folder %s out of %s, then start Highbay in %s again to make that project folder a new, empty Highbay project", project, path, err, dir, filepath.Dir(dir), project)
}

// lockNamesCurrentFile checks that a held descriptor still protects the published path.
func lockNamesCurrentFile(f *os.File, path string) (bool, error) {
	held, err := f.Stat()
	if err != nil {
		return false, err
	}
	current, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return os.SameFile(held, current), nil
}

// stateFolderError names a private Highbay state folder this account cannot use and its
// repair: either one project's state folder or the operator folder that holds them all,
// which must both be folders of this account that only this account can open.
func stateFolderError(dir string, err error) error {
	return fmt.Errorf("the Highbay state folder %s cannot be used: %w; make it a folder of this account that only this account can open (chmod 700 %s, and chown -R it to this account if another account owns it), then try again", dir, err, dir)
}

// isUninitializedProjectDir reports whether dir holds nothing beyond start.lock,
// meaning StartLock created the directory before Initialize ever wrote a project.
func isUninitializedProjectDir(dir string) (bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, stateFolderError(dir, err)
	}
	for _, entry := range entries {
		if entry.Name() != "start.lock" {
			return false, nil
		}
	}
	return true, nil
}

// inspectRecordError reports an unreadable or damaged project.json discovered
// during an operator-root scan where the project folder path itself could not be read.
func inspectRecordError(dir string, err error) error {
	path := filepath.Join(dir, "project.json")
	if errors.Is(err, errNotPrivateFile) || errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.ELOOP) {
		return fmt.Errorf(
			"the Highbay project record %s cannot be read: %w; make it a regular file of this account that only this account can read and write (chmod 600 %s, and chown it to this account if another account owns it), then try again",
			path, err, path,
		)
	}
	return fmt.Errorf(
		"the Highbay project record %s is damaged: %w; restore it from a backup or move %s out of %s, then try again",
		path, err, dir, filepath.Dir(dir),
	)
}

// projectDirectory derives one private state folder from the canonical folder identity.
func projectDirectory(root, directory string) string {
	sum := sha256.Sum256([]byte(directory))
	return filepath.Join(root, "project-"+hex.EncodeToString(sum[:]))
}

// discoverSkepticState resolves a working folder inside <root>/skeptic-<id>/
// back to its owning project State without scanning unrelated filesystem trees.
func discoverSkepticState(root, physical string) (*State, bool, error) {
	rootStored, err := abspath.Stored(root)
	if err != nil {
		return nil, false, nil
	}
	within, err := abspath.Within(rootStored, physical)
	if err != nil || !within {
		return nil, false, nil
	}
	rel, err := filepath.Rel(rootStored, physical)
	if err != nil {
		return nil, false, nil
	}
	firstSeg, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
	id, ok := strings.CutPrefix(firstSeg, projectSkepticPrefix)
	if !ok || len(id) != 64 {
		return nil, false, nil
	}
	if _, hexErr := hex.DecodeString(id); hexErr != nil {
		return nil, false, nil
	}
	states, errs := InspectProjects(rootStored)
	for _, st := range states {
		if st.Record.ID == id {
			return st, true, nil
		}
	}
	if len(errs) > 0 {
		return nil, false, errs[0]
	}
	return &State{}, true, nil
}

// validateRecord rejects missing or changed durable identity instead of silently creating another store.
func validateRecord(r Record, directory string) error {
	if len(r.ID) != 64 || r.Owner == "" || r.Directory != directory || r.Port < 1 || r.Port > 65535 || r.Agents == nil {
		return errors.New("invalid project record")
	}
	if _, err := hex.DecodeString(r.ID); err != nil {
		return errors.New("invalid project identity")
	}
	if r.Team != "" && !validTeamName(r.Team) {
		return errors.New("invalid project team name")
	}
	if err := validateTeamPreferences(r); err != nil {
		return err
	}
	for actor, role := range r.RetiredAgentRoles {
		_, active := r.Agents[actor]
		if active || !validTeamName(actor) || !validAgentRole(role) {
			return errors.New("invalid retired agent role")
		}
	}
	seenRoles := map[string]int{}
	builderFolders := map[string]bool{}
	builderMissingService := false
	for actor, agent := range r.Agents {
		if err := validateAgent(actor, agent); err != nil {
			return fmt.Errorf("invalid stored agent: %w", err)
		}
		seenRoles[agent.Role]++
		if agent.Role != "builder" && seenRoles[agent.Role] > 1 {
			return fmt.Errorf("invalid stored role %q: more than one agent is registered", agent.Role)
		}
		if agent.Role == "builder" {
			if seenRoles["builder"] > testwriter.MaxParallelBuilders || builderFolders[agent.Folder] {
				return fmt.Errorf("invalid stored role %q: more than one agent is registered", agent.Role)
			}
			builderFolders[agent.Folder] = true
			if agent.ServiceKey == "" {
				builderMissingService = true
			}
		}
	}
	if seenRoles["builder"] > 1 && builderMissingService {
		return errors.New("invalid stored role \"builder\": parallel builders require service_key")
	}
	return nil
}

// save persists the single project record while its owning lock is held.
func (s *State) save() error {
	return writeJSON(filepath.Join(s.Dir, "project.json"), s.Record, s.syncFolder)
}

// randomCredential provides opaque credentials; no durable key can recreate browser sessions.
func randomCredential() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// readJSON rejects trailing data and unsafe private files. Unknown fields
// are ignored: every record it reads (project.json, running.json, managed
// sessions) is written only by the project server into its private state
// folder, so a field a later build removed must not make the record
// unreadable.
func readJSON(path string, value any) error {
	raw, err := readPrivate(path)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(value); err != nil {
		return fmt.Errorf("decode project state: %w", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("trailing project state")
	}
	return nil
}

// writeJSON writes the complete owner-private current-format document, then
// syncs its folder with syncFolder (see replacePrivate).
func writeJSON(path string, value any, syncFolder func(string) error) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return replacePrivate(path, raw, syncFolder)
}

// privateDirectory refuses symlinks, permissive directories, and another account's state.
func privateDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !ownedDirectory(info) || info.Mode().Perm() != 0o700 {
		return errNotPrivateFolder
	}
	return nil
}

// ownedDirectory verifies that info names a real directory of this account.
func ownedDirectory(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && info.IsDir() && int(st.Uid) == os.Geteuid()
}

// readPrivate refuses links and non-private files before reading their credential-bearing bytes.
func readPrivate(path string) (raw []byte, err error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || int(st.Uid) != os.Geteuid() {
		return nil, errNotPrivateFile
	}
	return io.ReadAll(f)
}

// writePrivate atomically publishes and syncs a private file, never following
// a destination symlink (see replacePrivate).
func writePrivate(path string, raw []byte) error {
	return replacePrivate(path, raw, syncDirectory)
}

// replacePrivate atomically replaces a private file, never following a
// destination symlink, then syncs its folder with syncFolder. When the file
// was replaced but that sync failed, it returns an *unsyncedReplace: the
// caller already changed what every reader sees, so it keeps any matching
// change it made in memory.
func replacePrivate(path string, raw []byte, syncFolder func(string) error) error {
	published, err := publishPrivate(context.Background(), path, raw, syncFolder)
	if published && err != nil {
		return &unsyncedReplace{err: err}
	}
	return err
}

// fileReplaced reports whether a write that failed with err still replaced
// its file: only syncing the file's folder failed. Memory the caller changed
// before writing then matches the file and stays.
func fileReplaced(err error) bool {
	var unsynced *unsyncedReplace
	return errors.As(err, &unsynced)
}

// syncDirectory makes the entries of the folder dir durable.
func syncDirectory(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

// publishPrivate stages a private file before checking the caller at the
// replacement, then syncs the containing folder with syncFolder. It reports
// whether the replacement went through even if that sync failed.
func publishPrivate(
	ctx context.Context, path string, raw []byte, syncFolder func(string) error,
) (published bool, err error) {
	f, err := os.CreateTemp(filepath.Dir(path), ".write-")
	if err != nil {
		return false, err
	}
	name := f.Name()
	defer func() {
		if published {
			return
		}
		removeErr := os.Remove(name)
		if !errors.Is(removeErr, os.ErrNotExist) {
			err = errors.Join(err, removeErr)
		}
	}()
	_, writeErr := f.Write(raw)
	if err = errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		return false, err
	}
	if err = ctx.Err(); err != nil {
		return false, err
	}
	if err = os.Rename(name, path); err != nil {
		return false, err
	}
	return true, syncFolder(filepath.Dir(path))
}

// readCredential validates the persisted random-token format without exposing credential bytes in errors.
func readCredential(path string) (string, error) {
	raw, err := readPrivate(path)
	if err != nil {
		return "", err
	}
	if len(raw) != 64 {
		return "", errors.New("invalid credential file")
	}
	if _, err := hex.DecodeString(string(raw)); err != nil {
		return "", errors.New("invalid credential file")
	}
	return string(raw), nil
}

// validateAgent checks the private stored contract without relying on removed HTTP methods.
func validateAgent(actor string, agent agentRecord) error {
	if !validTeamName(actor) {
		return errors.New("agent handle must be a Chorus identifier of at most 32 characters")
	}
	if !validAgentRole(agent.Role) {
		return errors.New("agent role must be guide, skeptic, builder, test_writer, test_repair or legacy_cleanup")
	}
	if !filepath.IsAbs(agent.Folder) || filepath.Clean(agent.Folder) != agent.Folder || strings.ContainsRune(agent.Folder, 0) {
		return errors.New("agent folder must be an absolute clean directory path")
	}
	if agent.ServiceKey != "" && (agent.Role != "builder" || !validTeamName(agent.ServiceKey)) {
		return errors.New("agent service_key is valid only for builder workers")
	}
	if agent.Terminal != "" && (agent.Role != "guide" || !validTerminalAddress(agent.Terminal)) {
		return errors.New("agent terminal is valid only for a managed guide")
	}
	return nil
}

// validTerminalAddress checks a persisted herdr-core terminal identifier.
func validTerminalAddress(terminal string) bool {
	if terminal == "" || len(terminal) > 256 {
		return false
	}
	for _, r := range terminal {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

// validAgentRole recognizes the coding roles that Highbay registers.
func validAgentRole(role string) bool {
	switch role {
	case "guide", "skeptic", "builder", "test_writer",
		string(controlplane.CallerTestRepair), string(controlplane.CallerLegacyCleanup):
		return true
	default:
		return false
	}
}

// awaitStartLock repeats attempt every 25ms until it returns a lock or an
// error, or ctx ends. attempt returns neither while another process holds the
// lock.
func awaitStartLock(ctx context.Context, attempt func() (*Lock, error)) (*Lock, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		lock, err := attempt()
		if err != nil || lock != nil {
			return lock, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}

// reload replaces the record in memory with the saved record of project id,
// under the start lock Reopen holds.
func (s *State) reload(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	record, found, err := s.readRecord()
	if err != nil {
		return err
	}
	if !found || record.ID != id {
		return ErrProjectReplaced
	}
	s.Record = record
	return s.clearObservedAbsence()
}

// readRecord reads and checks the saved project.json; found is false when
// the state folder holds none. The caller holds s.mu.
func (s *State) readRecord() (record Record, found bool, err error) {
	err = readJSON(filepath.Join(s.Dir, "project.json"), &record)
	if errors.Is(err, os.ErrNotExist) {
		return Record{}, false, nil
	}
	if err != nil {
		return Record{}, false, recordReadError(s.Dir, s.Record.Directory, err)
	}
	if err := validateRecord(record, s.Record.Directory); err != nil {
		return Record{}, false, stateFileError(s.Dir, s.Record.Directory, err)
	}
	return record, true, nil
}

// tryStartLock acquires the current project start lock without waiting or creating
// a project directory. A competing owner or a retired lock file yields no lock.
func (s *State) tryStartLock() (*Lock, error) {
	if err := privateDirectory(s.Dir); err != nil {
		return nil, stateFolderError(s.Dir, err)
	}
	path := filepath.Join(s.Dir, "start.lock")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, stateFolderError(s.Dir, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, f.Close()
		}
		return nil, errors.Join(err, f.Close())
	}
	lock := &Lock{file: f}
	// A cleanup can rename the directory between open and flock. A lock on the
	// retired inode cannot serialize a start against the new directory.
	current, err := lockNamesCurrentFile(f, path)
	if err != nil || !current {
		return nil, errors.Join(err, lock.Close())
	}
	return lock, nil
}
