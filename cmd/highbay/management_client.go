// This file holds the management client of the per-project server: how highbay
// commands and highbay stdio reach a running project server through its generated
// clients, with the published credential, one retry after a changed credential, and
// fixed wording for every failure.
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	genhighbayclient "github.com/goadesign/highbay/gen/http/highbay/client"
	genprojectclient "github.com/goadesign/highbay/gen/http/project/client"
	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/modelsettings"
	"github.com/goadesign/highbay/internal/project"
	goahttp "goa.design/goa/v3/http"
	goa "goa.design/goa/v3/pkg"
)

// projectClient uses the literal project address with a private, proxy-free transport.
// Each generated management request obtains the currently published credential.
func projectClient(state *project.State) *genproject.Client {
	client := projectHTTPClient()
	teamClient := teamHTTPClient()
	return genproject.NewClient(
		managementEndpoint(state, client, (*genprojectclient.Client).Identity),
		managementEndpoint(state, client, (*genprojectclient.Client).EnsureTeam),
		managementEndpoint(state, teamClient, (*genprojectclient.Client).AttachGuide),
		managementEndpoint(state, client, (*genprojectclient.Client).Status),
		managementEndpoint(state, client, (*genprojectclient.Client).Stop),
		managementEndpoint(state, client, (*genprojectclient.Client).StopForUpgrade),
		managementEndpoint(state, updateHTTPClient(), (*genprojectclient.Client).ReplaceBuild),
		managementEndpoint(state, client, (*genprojectclient.Client).BrowserLink),
		managementEndpoint(state, client, (*genprojectclient.Client).ExchangeBrowserLink),
		managementEndpoint(state, client, (*genprojectclient.Client).GetBrowserSession),
		managementEndpoint(state, teamClient, (*genprojectclient.Client).GetUpdateStatus),
		managementEndpoint(state, updateHTTPClient(), (*genprojectclient.Client).ApplyUpdate),
	)
}

// managementEndpoint preserves generated transport behavior without printing peer-authored
// error text for one project service operation (see managementCall).
func managementEndpoint(
	state *project.State,
	client *http.Client,
	endpoint func(*genprojectclient.Client) goa.Endpoint,
) goa.Endpoint {
	return managementCall(state, client, func(doer goahttp.Doer) goa.Endpoint {
		return endpoint(genprojectclient.NewClient("http", state.Address(), doer, goahttp.RequestEncoder, goahttp.ResponseDecoder, false))
	})
}

// modelSettingsEndpoint is the management call of the highbay service's
// hand_over_model_settings, with the same credential, retry and wording as
// the project service's management calls.
func modelSettingsEndpoint(state *project.State) goa.Endpoint {
	return managementCall(state, projectHTTPClient(), func(doer goahttp.Doer) goa.Endpoint {
		return genhighbayclient.NewClient("http", state.Address(), doer, goahttp.RequestEncoder, goahttp.ResponseDecoder, false, nil, nil).HandOverModelSettings()
	})
}

// managementCall preserves generated transport behavior without printing peer-authored
// error text. endpoint builds the generated operation on a fresh Doer for each invocation.
// Only declared error names select fixed wording; other replies name status. The CLI
// and highbay stdio's guide attachment share these errors, so a retry is worded "try
// again", which is running highbay again for one and calling the tool again for the other.
// Response status belongs to this invocation's Doer, including a changed-key retry.
// A call whose request was sent but whose answer did not arrive, or a success
// answer that could not be read, fails with an *unansweredCall: the server may
// have applied it.
func managementCall(
	state *project.State,
	client *http.Client,
	endpoint func(goahttp.Doer) goa.Endpoint,
) goa.Endpoint {
	return func(ctx context.Context, payload any) (result any, err error) {
		doer := &managementDoer{state: state, client: client}
		defer func() {
			if err != nil && doer.sent && (doer.lastStatus == 0 || doer.lastStatus/100 == 2) {
				err = &unansweredCall{err: err}
			}
		}()
		result, err = endpoint(doer)(ctx, payload)
		if err == nil {
			return result, nil
		}
		if doer.localErr != nil {
			return nil, doer.localErr
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, managementConnectionError(ctx, err)
		}
		if doer.lastStatus == 0 {
			return nil, err
		}
		if doer.missingRoute {
			return nil, errRouteMissing
		}
		var responseErr *goahttp.ClientError
		if errors.As(err, &responseErr) && responseErr.Name == "invalid_response" {
			if responseErr.Method == "hand_over_model_settings" && doer.lastStatus == http.StatusBadRequest {
				return nil, fmt.Errorf("the project server refused the model settings from this shell (HTTP %d); "+
					"each ANTHROPIC_ and OPENAI_ request setting must be at most %d characters", doer.lastStatus, modelsettings.MaxValueLength)
			}
			return nil, goahttp.ErrInvalidResponse(responseErr.Service, responseErr.Method, doer.lastStatus, "")
		}
		var unavailable *genproject.TeamUnavailable
		if errors.As(err, &unavailable) {
			return nil, fmt.Errorf("%s (HTTP %d)", teamUnavailableStep(state, unavailable.Cause), doer.lastStatus)
		}
		var upgradeBlocked *genproject.UpgradeStopRefusal
		if errors.As(err, &upgradeBlocked) {
			return nil, upgradeBlocked
		}
		var replacementRefused *genproject.BuildReplacementRefusal
		if errors.As(err, &replacementRefused) {
			return nil, replacementRefused
		}
		var serviceErr *goa.ServiceError
		if errors.As(err, &serviceErr) {
			switch serviceErr.Name {
			case "forbidden":
				return nil, fmt.Errorf("project management operation is not permitted (HTTP %d); try again", doer.lastStatus)
			case "unprocessable":
				return nil, fmt.Errorf("project management request could not be applied (HTTP %d)", doer.lastStatus)
			case "architect_active":
				return nil, errors.New("The Architect is already running in Highbay. Continue with it in Project channel.")
			case "conflict":
				return nil, fmt.Errorf("the project server did not install the update (HTTP %d): another update is in progress, "+
					"this installation cannot update itself, or a newer version is already installed; "+
					"stop the server with highbay stop, then run highbay update again", doer.lastStatus)
			case "release_unavailable":
				return nil, fmt.Errorf("the project server could not download or verify that Highbay release (HTTP %d); "+
					"check the network connection and try again", doer.lastStatus)
			}
		}
		return nil, fmt.Errorf("project server response could not be used (HTTP %d); try again", doer.lastStatus)
	}
}

// teamUnavailableStep is the fixed text for one team failure cause of attach_guide,
// the only management operation that returns one. highbay stdio calls it when a
// guide's first Highbay tool call attaches the agent, so the text names what could
// not be used, its repair, and the retry: calling the Highbay tool again.
func teamUnavailableStep(state *project.State, cause string) string {
	const retry = "then call the Highbay tool again"
	switch cause {
	case "stopping":
		return "the project server is stopping; call the Highbay tool again to start it"
	case "chorus":
		return "Highbay could not connect to Chorus. Run highbay up, " + retry
	case "hc":
		return "herdr-core (hc), which runs each agent's terminal, did not complete a terminal command; run hc server status to see the error (highbay up installs and starts it), " + retry
	case "project_state":
		return fmt.Sprintf("a file in this project's private state %s could not be used: its record (project.json), its agents folder or the guide's credential in that folder. If that file lost its permissions or owner, make it this account's and usable only by it (chmod 600 on that file, or chmod 700 on the agents folder); if it is missing or damaged, restore it from a backup; %s", state.Dir, retry)
	case "role_folder":
		return fmt.Sprintf("a team role's working folder could not be read; make sure this account can open the project folder %s and its build working folders, %s", state.Record.Directory, retry)
	}
	return "project team could not be prepared; call the Highbay tool again"
}

// projectHTTPClient keeps management requests off proxies and refuses redirects,
// including any proxy defaults inherited from the process environment.
func projectHTTPClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DisableKeepAlives = true
	transport.ForceAttemptHTTP2 = false
	transport.Protocols = new(http.Protocols)
	transport.Protocols.SetHTTP1(true)
	return &http.Client{
		Transport:     transport,
		Timeout:       time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// teamHTTPClient gives bounded team operations enough time for herdr-core and Chorus calls.
func teamHTTPClient() *http.Client {
	client := projectHTTPClient()
	client.Timeout = 50 * time.Second
	return client
}

// updateHTTPClient has no time limit of its own: apply_update answers only
// after the server downloaded, verified and installed a release and ran the
// new build's setup, and replace_build after it copied the installed build
// into its private folder. The caller's context bounds both.
func updateHTTPClient() *http.Client {
	client := projectHTTPClient()
	client.Timeout = 0
	return client
}

// managementDoer reads current authority per request and allows only one retry after
// an explicit refusal and a changed credential. It never retries an unchanged credential.
type managementDoer struct {
	state  *project.State
	client *http.Client
	// lastStatus is private to one generated endpoint invocation, never shared across calls.
	lastStatus int
	// localErr retains a private-file failure without a peer-authored error wrapper.
	localErr error
	// sent reports that a request went to the transport, so the server may
	// have received it.
	sent bool
	// missingRoute reports net/http's own not-found answer to an
	// authenticated request: the server has no route for it.
	missingRoute bool
}

// unansweredCall is a management call that may have reached the project
// server without its answer reaching this process: the connection failed or
// timed out after the request was sent, or a success answer could not be
// read. The server may have applied the call, or may still apply it.
type unansweredCall struct {
	err error
}

// Do reads authority before opening a fresh connection for this invocation.
func (d *managementDoer) Do(r *http.Request) (*http.Response, error) {
	running, err := waitForRunning(r.Context(), d.state)
	if err != nil {
		d.localErr = err
		return nil, err
	}
	r.Header.Set("Authorization", "Bearer "+running.ManagementCredential)
	d.lastStatus = 0
	d.sent = true
	response, err := d.client.Do(r)
	if response != nil {
		d.lastStatus = response.StatusCode
	}
	if err != nil {
		return nil, managementConnectionError(r.Context(), err)
	}
	if response.StatusCode != http.StatusUnauthorized {
		return d.answered(r.Context(), response)
	}
	current, readErr := d.state.ReadRunning()
	if readErr != nil || current.ManagementCredential == running.ManagementCredential {
		if readErr != nil {
			d.localErr = fmt.Errorf("project management access was refused; try again: %w", readErr)
		}
		return nil, errors.Join(errors.New("project management access was refused; try again"), d.localErr, managementConnectionError(r.Context(), response.Body.Close()))
	}
	if err := response.Body.Close(); err != nil {
		return nil, managementConnectionError(r.Context(), err)
	}
	retry := r.Clone(r.Context())
	if r.Body != nil && r.Body != http.NoBody {
		if r.GetBody == nil {
			return nil, errors.New("cannot retry management request body")
		}
		retry.Body, err = r.GetBody()
		if err != nil {
			return nil, err
		}
	}
	retry.Header.Set("Authorization", "Bearer "+current.ManagementCredential)
	d.lastStatus = 0
	response, err = d.client.Do(retry)
	if response != nil {
		d.lastStatus = response.StatusCode
	}
	if err != nil {
		return nil, managementConnectionError(r.Context(), err)
	}
	return d.answered(r.Context(), response)
}

// answered records whether an authenticated request got net/http's own
// not-found answer. The project server authenticates every /project/ request
// before routing it, so that answer means its build has no such route. The
// body stays readable for the generated decoder.
func (d *managementDoer) answered(ctx context.Context, response *http.Response) (*http.Response, error) {
	const notFound = "404 page not found\n"
	if response.StatusCode != http.StatusNotFound {
		return response, nil
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, int64(len(notFound))+1))
	if err != nil {
		return nil, managementConnectionError(ctx, errors.Join(err, response.Body.Close()))
	}
	d.missingRoute = string(body) == notFound
	response.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(body), response.Body), response.Body}
	return response, nil
}

// Error returns the call's error text.
func (e *unansweredCall) Error() string {
	return e.err.Error()
}

// Unwrap returns the call's error.
func (e *unansweredCall) Unwrap() error {
	return e.err
}

// managementConnectionError keeps malformed HTTP and transport diagnostics out of
// CLI output while retaining cancellation/deadline identity without the raw peer error.
func managementConnectionError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return fmt.Errorf("project server request did not finish: %w", ctx.Err())
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("project server request did not finish: %w", context.DeadlineExceeded)
	}
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("project server request did not finish: %w", context.Canceled)
	}
	return errors.New("project server connection failed; try again")
}

// waitForRunning waits without network traffic while startup has not published access.
// Corrupt records fail immediately; absence ends at the caller's existing deadline.
func waitForRunning(ctx context.Context, state *project.State) (project.Running, error) {
	for {
		running, err := state.ReadRunning()
		if err == nil {
			return running, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return project.Running{}, err
		}
		select {
		case <-ctx.Done():
			return project.Running{}, fmt.Errorf("project server has not published management access; try again: %w", ctx.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// errRouteMissing reports that the authenticated project server has no route
// for a management request: its build does not offer that operation.
var errRouteMissing = errors.New("the running project server does not offer this request (HTTP 404)")
