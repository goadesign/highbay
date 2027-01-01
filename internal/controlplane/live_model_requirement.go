// This file reads model requirements from the program selected for a live trial.
package controlplane

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/verify"
)

// liveModelUse says what the launching program expects Highbay to supply.
type liveModelUse uint8

const (
	// liveModelOperator leaves the stored evaluator in charge of its model.
	liveModelOperator liveModelUse = iota
	// liveModelRequired requires the project server's configured connection.
	liveModelRequired
	// liveModelUnused supplies no model connection or provider settings.
	liveModelUnused
	// maxSuiteLiveDeclarationBytes bounds the generated fields and whitespace.
	maxSuiteLiveDeclarationBytes = 512
)

// liveModelUseForPlan reads the exact accepted suite selected by this plan.
// Existing written suites without a declaration still need the configured
// model. A declaration counts only when it and the adjacent command match
// the same commit's generation record and the command matches its digest.
func liveModelUseForPlan(ctx context.Context, plan verify.Plan) (_ liveModelUse, retErr error) {
	if plan.Tests != verify.TestsWritten {
		return liveModelOperator, nil
	}
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	source := gitread.NewModuleSource(ctx, plan.SuiteRepo, plan.SuiteModule, plan.SuiteCommit)
	defer func() {
		if err := errors.Join(retErr, source.Close()); err != nil {
			retErr = genhighbay.MakeLiveTargetUnavailable(fmt.Errorf(
				"Highbay could not verify whether the accepted test program needs a model gateway: %w. Ask the Tester to report the tests again, then retry.", err))
		}
	}()
	command := path.Join(plan.SuiteCommand, "main.go")
	name := path.Join(plan.SuiteCommand, designeval.SuiteLiveLaunchName)
	file, err := source.OpenFile(name)
	if errors.Is(err, fs.ErrNotExist) {
		return liveModelRequired, nil
	}
	if err != nil {
		return liveModelRequired, err
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxSuiteLiveDeclarationBytes+1))
	if err != nil {
		return liveModelRequired, err
	}
	if len(raw) > maxSuiteLiveDeclarationBytes {
		// Closing the source stops Git without draining the oversized blob.
		return liveModelRequired, errors.New("the declaration exceeds its size limit")
	}
	if err := file.Close(); err != nil {
		return liveModelRequired, err
	}
	declaration, err := decodeSuiteLiveDeclaration(raw)
	if err != nil {
		return liveModelRequired, err
	}
	outputs, err := genpublish.ReadOutputs(source)
	if err != nil {
		return liveModelRequired, err
	}
	owned, err := outputs.Owns(name)
	if err != nil {
		return liveModelRequired, err
	}
	digest, err := outputs.Digest(command)
	if err != nil {
		return liveModelRequired, err
	}
	if !owned || digest != declaration.CommandSHA256 {
		return liveModelRequired, errors.New("the declaration and command are not a matching generator output")
	}
	if declaration.ModelGateway == designeval.SuiteModelGatewayNone {
		return liveModelUnused, nil
	}
	return liveModelRequired, nil
}

// decodeSuiteLiveDeclaration accepts the exact form emitted by the generator.
// Comparing with that form rejects extra or duplicate fields and trailing data.
func decodeSuiteLiveDeclaration(raw []byte) (designeval.SuiteLiveLaunch, error) {
	var result designeval.SuiteLiveLaunch
	if err := json.Unmarshal(raw, &result); err != nil {
		return result, errors.New("the declaration could not be decoded")
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return result, err
	}
	if !bytes.Equal(raw, append(encoded, '\n')) {
		return result, errors.New("the declaration does not match the generator's format")
	}
	digest, err := hex.DecodeString(result.CommandSHA256)
	if err != nil || len(digest) != sha256.Size {
		return result, errors.New("the declaration must include the command's SHA-256 digest")
	}
	switch result.ModelGateway {
	case designeval.SuiteModelGatewayNone, designeval.SuiteModelGatewayRequired:
		return result, nil
	default:
		return result, errors.New("the declaration must state whether the model gateway is required")
	}
}
