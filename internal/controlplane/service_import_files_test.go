// These tests cover the owner's list of the files a baseline check's service
// source findings name, and opening one of them from the tested commit.
package controlplane

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhighbayclient "github.com/goadesign/highbay/gen/http/highbay/client"
	"github.com/goadesign/highbay/internal/importguard"
)

// TestServiceImportFilesReadTheCheckedCommit lists a check's files by rule
// family and opens each from the tested commit, not from the working tree.
func TestServiceImportFilesReadTheCheckedCommit(t *testing.T) {
	const rates = "example.com/shop/services/billing/rates"
	const money = "example.com/shop/services/billing/money"
	refunds := "package shipping\n\nimport (\n\t\"fmt\"\n//line generated.go:500\n\t\"" + rates + "\"\n" +
		"\t\"" + money + "\"\n)\n\nvar _ = fmt.Sprint\n"
	repo := realTempDir(t)
	module := filepath.Join(repo, "backend")
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	writeTree(t, repo, map[string]string{
		"backend/go.mod":                       "module example.com/shop\n",
		"backend/services/shipping/refunds.go": refunds,
		"backend/services/shipping/quote.go":   "package shipping\n\nimport \"" + rates + "\"\n",
		"backend/services/shipping/large.go": "package shipping\n\nimport \"" + rates + "\"\n" +
			strings.Repeat("// padding\n", gitReadMaxOutput/10),
		"backend/services/stray/helper.go": "package stray\n",
		"backend/services/stray/latin.go":  "package stray\n// caf\xe9\n",
	})
	adoptionTestGit(t, repo, "add", "backend")
	adoptionTestGit(t, repo, "commit", "-m", "Checked module")
	commit := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	// Later work in the checkout never changes what the check read.
	writeTree(t, module, map[string]string{"services/shipping/refunds.go": "package shipping\n"})

	importsFrom := func(file, imported string) importguard.SourceFinding {
		return importguard.SourceFinding{SourceIssue: importguard.SourceIssue{
			Rule: importguard.RuleOtherService, Service: "shipping", File: file, Imported: imported,
		}, Message: "imports another service's package " + imported}
	}
	imports := func(file string) importguard.SourceFinding { return importsFrom(file, rates) }
	stray := func(file string) importguard.SourceFinding {
		return importguard.SourceFinding{SourceIssue: importguard.SourceIssue{
			Rule: importguard.RuleUnknownService, File: file, Content: "digest",
		}, Message: "package belongs to a service absent from the system design"}
	}
	cp := newControlPlane(t, Options{})
	cp.checkWorkDir = t.TempDir()
	opID := saveServiceImportCheck(t, cp, module, commit, []importguard.SourceFinding{
		imports("services/shipping/refunds.go"), stray("services/stray/helper.go"),
		imports("services/shipping/quote.go"), importsFrom("services/shipping/refunds.go", money),
		imports("services/shipping/large.go"), stray("services/stray/latin.go"),
		imports("services/shipping/gone.go"),
	})
	principal := Principal{ID: cp.team.Owner, Kind: CallerUser}
	owner := WithPrincipal(t.Context(), principal)
	server := httptest.NewServer(NewHTTPHandler(cp, func(*http.Request) (Principal, error) {
		return principal, nil
	}))
	defer server.Close()
	transport := genhighbayclient.NewClient("http", strings.TrimPrefix(server.URL, "http://"),
		server.Client(), goahttp.RequestEncoder, goahttp.ResponseDecoder, false, nil, nil)
	client := &genhighbay.Client{
		ListServiceImportFilesEndpoint: transport.ListServiceImportFiles(),
		GetServiceImportFileEndpoint:   transport.GetServiceImportFile(),
	}

	// Each family lists its files once, in the order the check found them.
	page, err := client.ListServiceImportFiles(owner, &genhighbay.ListServiceImportFilesPayload{OpID: opID, Commit: commit})
	require.NoError(t, err)
	assert.Equal(t, opID, page.OpID)
	assert.Nil(t, page.NextCursor)
	require.Len(t, page.Groups, 2)
	assert.Equal(t, &genhighbay.ServiceImportFileGroup{
		Category: "other_service", Policy: "Imports of another service’s packages or generated types", Total: 4,
		Files: []string{
			"services/shipping/refunds.go", "services/shipping/quote.go", "services/shipping/large.go",
			"services/shipping/gone.go",
		},
	}, page.Groups[0])
	assert.Equal(t, &genhighbay.ServiceImportFileGroup{
		Category: "outside_service", Policy: "Go files outside a declared service", Total: 2,
		Files: []string{"services/stray/helper.go", "services/stray/latin.go"},
	}, page.Groups[1])

	// A file opens with its findings and the committed text, each refused
	// import marked on its physical line despite the //line directive.
	file, err := client.GetServiceImportFile(owner, &genhighbay.GetServiceImportFilePayload{
		OpID: opID, Commit: commit, Path: "services/shipping/refunds.go",
	})
	require.NoError(t, err)
	assert.Equal(t, commit, file.Commit)
	require.Len(t, file.Findings, 2)
	refused, ok := file.Findings[0].Refusal.AsImport()
	require.True(t, ok)
	assert.Equal(t, rates, refused.Imported)
	assert.Equal(t, genhighbay.ServiceImportCategory("other_service"), file.Findings[0].Category)
	source, ok := file.Content.AsSource()
	require.True(t, ok)
	assert.Equal(t, refunds, source.Text)
	assert.Equal(t, []int{6, 7}, source.RefusedLines)

	// A rule that refuses the whole file marks no line.
	file, err = client.GetServiceImportFile(owner, &genhighbay.GetServiceImportFilePayload{
		OpID: opID, Commit: commit, Path: "services/stray/helper.go",
	})
	require.NoError(t, err)
	_, ok = file.Findings[0].Refusal.AsWholeFile()
	assert.True(t, ok)
	source, ok = file.Content.AsSource()
	require.True(t, ok)
	assert.Equal(t, "package stray\n", source.Text)
	assert.Empty(t, source.RefusedLines)

	// Text that cannot be shown inline still returns the findings.
	for path, omission := range map[string]genhighbay.SourceTextOmission{
		"services/shipping/large.go": "too_large",
		"services/stray/latin.go":    "non_text",
	} {
		file, err = client.GetServiceImportFile(owner, &genhighbay.GetServiceImportFilePayload{
			OpID: opID, Commit: commit, Path: path,
		})
		require.NoError(t, err, path)
		assert.Len(t, file.Findings, 1, path)
		reason, ok := file.Content.AsOmitted()
		assert.True(t, ok, path)
		assert.Equal(t, omission, reason, path)
	}

	// Every declared refusal of opening a file.
	for _, tt := range []struct {
		path, refusal string
	}{
		{"services/shipping/unrecorded.go", "not_found"},
		{"../services/shipping/refunds.go", "unprocessable"},
		{"services/shipping/gone.go", "unavailable"},
	} {
		file, err := cp.GetServiceImportFile(owner, &genhighbay.GetServiceImportFilePayload{
			OpID: opID, Commit: commit, Path: tt.path,
		})
		assert.Nil(t, file, tt.path)
		assert.Equal(t, tt.refusal, goaErrorName(err), tt.path)
	}
	worker := WithPrincipal(t.Context(), Principal{ID: cp.team.Owner, Kind: CallerTestRepair})
	_, err = cp.GetServiceImportFile(worker, &genhighbay.GetServiceImportFilePayload{
		OpID: opID, Commit: commit, Path: "services/shipping/refunds.go",
	})
	assert.Equal(t, "forbidden", goaErrorName(err))

	// Every declared refusal of listing files, including a cursor that
	// belongs to another check or runs past the end.
	for name, cursor := range map[string]string{
		"malformed":     "not a cursor",
		"another check": encodeCursor(newOperationID(), 1),
		"past the end":  encodeCursor(opID, 6),
	} {
		_, err = cp.ListServiceImportFiles(owner, &genhighbay.ListServiceImportFilesPayload{
			OpID: opID, Commit: commit, Cursor: &cursor,
		})
		assert.Equal(t, "unprocessable", goaErrorName(err), name)
	}
	require.NoError(t, os.Remove(filepath.Join(cp.checkWorkDir, opID, serviceImportsFile)))
	_, err = cp.ListServiceImportFiles(owner, &genhighbay.ListServiceImportFilesPayload{OpID: opID, Commit: commit})
	assert.Equal(t, "unavailable", goaErrorName(err))

	// A newer check replaces the selection: the earlier one is a conflict,
	// and a long list continues on a second page of the newer check.
	many := make([]importguard.SourceFinding, serviceImportFilePageSize+1)
	for i := range many {
		many[i] = imports(fmt.Sprintf("services/shipping/file%03d.go", i))
	}
	replaced := opID
	opID = saveServiceImportCheck(t, cp, module, commit, many)
	_, err = cp.ListServiceImportFiles(owner, &genhighbay.ListServiceImportFilesPayload{OpID: replaced, Commit: commit})
	assert.Equal(t, "conflict", goaErrorName(err))
	_, err = cp.GetServiceImportFile(owner, &genhighbay.GetServiceImportFilePayload{
		OpID: replaced, Commit: commit, Path: "services/shipping/refunds.go",
	})
	assert.Equal(t, "conflict", goaErrorName(err))
	page, err = client.ListServiceImportFiles(owner, &genhighbay.ListServiceImportFilesPayload{OpID: opID, Commit: commit})
	require.NoError(t, err)
	require.Len(t, page.Groups, 1)
	assert.Len(t, page.Groups[0].Files, serviceImportFilePageSize)
	assert.Equal(t, serviceImportFilePageSize+1, page.Groups[0].Total)
	require.NotNil(t, page.NextCursor)
	page, err = client.ListServiceImportFiles(owner, &genhighbay.ListServiceImportFilesPayload{
		OpID: opID, Commit: commit, Cursor: page.NextCursor,
	})
	require.NoError(t, err)
	assert.Nil(t, page.NextCursor)
	require.Len(t, page.Groups, 1)
	assert.Equal(t, []string{fmt.Sprintf("services/shipping/file%03d.go", serviceImportFilePageSize)}, page.Groups[0].Files)

	// A workspace without a check that found anything has nothing to list.
	fresh := newControlPlane(t, Options{})
	freshOwner := WithPrincipal(t.Context(), Principal{ID: fresh.team.Owner, Kind: CallerUser})
	_, err = fresh.ListServiceImportFiles(freshOwner, &genhighbay.ListServiceImportFilesPayload{OpID: opID, Commit: commit})
	assert.Equal(t, "not_found", goaErrorName(err))
	_, err = fresh.GetServiceImportFile(freshOwner, &genhighbay.GetServiceImportFilePayload{
		OpID: opID, Commit: commit, Path: "services/shipping/refunds.go",
	})
	assert.Equal(t, "not_found", goaErrorName(err))
}

// saveServiceImportCheck records findings as a new passing baseline check of
// module at commit, the way a completed check leaves them, and returns its ID.
func saveServiceImportCheck(
	t *testing.T, cp *ControlPlane, module string, commit genhighbay.RepositoryCommit,
	findings []importguard.SourceFinding,
) string {
	t.Helper()
	opID := newOperationID()
	dir := filepath.Join(cp.checkWorkDir, opID)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	raw, err := json.Marshal(serviceImportScan{Outcome: importsChecked, Findings: findings})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, serviceImportsFile), raw, 0o600))
	summary, err := serviceImportSummary(findings)
	require.NoError(t, err)
	require.NoError(t, cp.cards.saveAdoption(savedAdoption{
		Baseline: &genhighbay.BaselineCheck{
			OpID: opID, Commit: commit, ModulePath: "example.com/shop", State: "passed",
		},
		BaselineTarget: adoptionTarget{Directory: module, Commit: commit, Module: "example.com/shop"},
		ImportScan:     importsChecked,
		ServiceImports: summary,
	}))
	return opID
}
