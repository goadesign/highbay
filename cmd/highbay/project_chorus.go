// This file resolves the local Chorus server and binds Chorus's generated
// client to it.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	genchorusclient "github.com/goadesign/chorus/gen/http/view/client"
	genchorus "github.com/goadesign/chorus/gen/view"
	"github.com/goadesign/highbay/internal/depinstall"
	"github.com/goadesign/highbay/internal/project"
	goahttp "goa.design/goa/v3/http"
	"golang.org/x/mod/semver"
)

type (
	// chorusStatus describes the origin and version of the running server.
	chorusStatus struct {
		// BaseURL is the HTTP origin shared by Chorus's view and MCP endpoints.
		BaseURL string `json:"base_url"`
		// ServerVersion comes from the actual daemon's health check.
		ServerVersion string `json:"version"`
	}

	// runningChorus is the validated address and version returned by status.
	runningChorus struct {
		// host is the hostname and port used by the generated Chorus client.
		host string
		// version is the daemon's semantic version, with a v prefix.
		version string
	}
)

// chorusRequestTimeout bounds one request to Chorus. Reading the swarm waits
// up to 60 seconds for a change, so the bound leaves room after that wait.
const chorusRequestTimeout = 65 * time.Second

// errChorusStopped requires a connection refusal at the address Chorus reports.
var errChorusStopped = errors.New("Chorus is not running")

// chorusClient binds Chorus's generated view client to the server at host,
// over a private transport that uses no proxy and follows no redirect.
func chorusClient(host string) *genchorus.Client {
	doer := &http.Client{
		Timeout:       chorusRequestTimeout,
		Transport:     &http.Transport{Proxy: nil},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	client := genchorusclient.NewClient(
		"http", host, doer, goahttp.RequestEncoder, goahttp.ResponseDecoder, false, nil, nil,
	)
	return &genchorus.Client{
		SwarmsEndpoint:      client.Swarms(),
		ViewEndpoint:        client.View(),
		PostMessageEndpoint: client.PostMessage(),
	}
}

// parseChorusStatusHost decodes the JSON output of `chorus status -json` and
// validates its HTTP loopback/local origin, returning host:port.
func parseChorusStatusHost(raw []byte) (string, error) {
	status, err := decodeChorusStatus(raw)
	if err != nil {
		return "", err
	}
	return parseChorusOriginHost(status.BaseURL)
}

// decodeChorusStatus reads the known fields of one machine-readable status.
func decodeChorusStatus(raw []byte) (chorusStatus, error) {
	var status chorusStatus
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if err := decoder.Decode(&status); err != nil {
		return chorusStatus{}, errors.New("Chorus returned invalid managed-address JSON")
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return chorusStatus{}, errors.New("Chorus returned trailing managed-address data")
	}
	return status, nil
}

// parseChorusOriginHost validates an `http://host:port` origin reported by
// Chorus and returns `host:port`.
func parseChorusOriginHost(rawURL string) (string, error) {
	origin, err := url.Parse(rawURL)
	if err != nil || origin.Scheme != "http" || origin.Hostname() == "" || rawURL != "http://"+origin.Host {
		return "", errors.New("Chorus returned an invalid managed HTTP origin")
	}
	return origin.Host, nil
}

// readRunningChorus distinguishes a stopped daemon from an unreadable status.
// A failed status command alone never authorizes replacing a listener.
func readRunningChorus(ctx context.Context, env []string, executable string) (runningChorus, error) {
	ctx, cancel := context.WithTimeout(ctx, companionProbeTimeout)
	defer cancel()
	raw, stderr, err := probeChorusStatus(ctx, env, executable)
	if err != nil {
		if host, stopped := chorusNotRunningHost(stderr, err); stopped {
			if _, absent, probeErr := probeChorusHealthz(ctx, host); probeErr == nil && absent {
				return runningChorus{}, errChorusStopped
			}
		}
		return runningChorus{}, errors.New("Chorus status is unavailable")
	}
	status, err := decodeChorusStatus(raw)
	if err != nil {
		return runningChorus{}, err
	}
	host, err := parseChorusOriginHost(status.BaseURL)
	if err != nil {
		return runningChorus{}, err
	}
	version := "v" + strings.TrimPrefix(status.ServerVersion, "v")
	if !semver.IsValid(version) {
		return runningChorus{}, errors.New("Chorus did not report a valid running version")
	}
	return runningChorus{host: host, version: version}, nil
}

// connectChorus resolves the healthy local Chorus server and returns Chorus's
// generated client for it. When Chorus is not running it starts it with
// `CHORUS_NO_SETUP=1 chorus up` using a Chorus with the lifecycle guard. It
// leaves provider settings and global client setup out of the startup command.
// The team calls it when it first needs Chorus and again after a failed call.
func (c teamCommands) connectChorus(ctx context.Context) (project.TeamChorus, error) {
	chorus, err := c.resolveChorus(ctx)
	if err != nil {
		return nil, err
	}
	status, err := c.chorusStatus(ctx, c.chorusEnv, chorus.Path)
	if errors.Is(err, errChorusStopped) {
		startup, resolveErr := c.resolveChorusForStartup(ctx, chorus)
		if resolveErr != nil {
			return nil, resolveErr
		}
		if _, upErr := c.run(ctx, c.chorusUpEnv(), "", startup.Path, "up"); upErr != nil {
			return nil, errors.New("Chorus managed address is unavailable")
		}
		status, err = c.chorusStatus(ctx, c.chorusEnv, startup.Path)
	}
	if err != nil {
		return nil, err
	}
	if semver.Compare(status.version, depinstall.ChorusMinimum) < 0 {
		return nil, fmt.Errorf("Highbay needs Chorus %s or later. Run highbay up, then try again", depinstall.ChorusMinimum)
	}
	return chorusClient(status.host), nil
}

// chorusUpEnv builds the environment for auto-starting Chorus (`CHORUS_NO_SETUP=1`)
// and prepends the resolved hc directory to PATH when outside the server's PATH
// so Chorus's Herdr Core driver stays enabled across Homebrew and desktop-IDE runs.
func (c teamCommands) chorusUpEnv() []string {
	var hcDir string
	if c.resolveHC != nil {
		if hcPath, err := c.resolveHC(); err == nil {
			hcDir = filepath.Dir(hcPath)
		}
	}
	upEnv := make([]string, 0, len(c.chorusEnv)+2)
	sawPath := false
	for _, entry := range c.chorusEnv {
		if strings.HasPrefix(entry, "CHORUS_NO_SETUP=") {
			continue
		}
		if hcDir != "" && strings.HasPrefix(entry, "PATH=") {
			sawPath = true
			existing := filepath.SplitList(strings.TrimPrefix(entry, "PATH="))
			if !slices.Contains(existing, hcDir) {
				existing = append([]string{hcDir}, existing...)
			}
			upEnv = append(upEnv, "PATH="+strings.Join(existing, string(os.PathListSeparator)))
			continue
		}
		upEnv = append(upEnv, entry)
	}
	if hcDir != "" && !sawPath {
		upEnv = append(upEnv, "PATH="+hcDir)
	}
	return append(upEnv, "CHORUS_NO_SETUP=1")
}
