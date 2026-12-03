// This file owns the native infrastructure shared by one generated evaluator run.
package suite

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/goadesign/highbay/internal/depinstall"
	"github.com/goadesign/highbay/internal/pulsedev"
)

type (
	// InfrastructureNeeds records which native servers the generated system uses.
	InfrastructureNeeds struct {
		Pulse    bool // start Redis for declared streams and pools
		Temporal bool // start Temporal for declared Goa-AI agents
	}

	// ClusterInfrastructure owns a run directory and the native servers shared
	// by its scenarios. Generated evaluators close it after the last scenario.
	ClusterInfrastructure struct {
		dir       string           // private working directory for the run
		pulse     *pulsedev.Server // shared Redis, when the design uses Pulse
		temporal  *temporalDev     // shared Temporal, when the design has agents
		closeOnce sync.Once        // protects teardown, including failure cleanup
		closeErr  error            // available after closeOnce completes
	}

	// ScenarioInfrastructure names the resources reserved for one scenario.
	// The namespace prefixes Pulse names and is registered with Temporal when
	// that server is present. Unneeded server addresses are empty.
	ScenarioInfrastructure struct {
		Namespace       string // unique scenario name, including for concurrent runs
		PulseAddress    string // address of the run's authenticated Redis
		PulsePassword   string // credential for the run's authenticated Redis
		TemporalAddress string // address of the run's Temporal frontend
	}
)

// StartClusterInfrastructure starts only the servers selected by generation.
// toolsDir locates Highbay's installed tools. If it is empty or the pinned
// Temporal install is absent, Temporal is located on PATH. On failure it reaps
// any started servers.
func StartClusterInfrastructure(
	ctx context.Context, toolsDir string, needs InfrastructureNeeds,
) (_ *ClusterInfrastructure, retErr error) {
	dir, err := os.MkdirTemp("", "highbay-eval-cluster-")
	if err != nil {
		return nil, fmt.Errorf("create evaluation run directory: %w", err)
	}
	infra := &ClusterInfrastructure{dir: dir}
	defer func() {
		if retErr != nil {
			retErr = errors.Join(retErr, infra.Close())
		}
	}()
	if needs.Pulse {
		binary, err := depinstall.ResolveBuildTools(ctx, toolsDir, depinstall.Redis, depinstall.Options{})
		if err != nil {
			return nil, fmt.Errorf("resolve Pulse Redis: %w", err)
		}
		infra.pulse, err = pulsedev.Start(ctx, binary, dir)
		if err != nil {
			return nil, err
		}
	}
	if needs.Temporal {
		binary, err := resolveTemporal(ctx, toolsDir)
		if err != nil {
			return nil, fmt.Errorf("resolve evaluation Temporal: %w", err)
		}
		infra.temporal, err = startTemporalDev(ctx, binary, dir)
		if err != nil {
			return nil, err
		}
	}
	return infra, nil
}

// Directory returns the private directory in which scenarios create their own
// process state. The run removes it after the last scenario closes.
func (infra *ClusterInfrastructure) Directory() string { return infra.dir }

// Scenario reserves a namespace and returns the run's native endpoints. It is
// safe to call concurrently while the run is active.
func (infra *ClusterInfrastructure) Scenario(ctx context.Context) (ScenarioInfrastructure, error) {
	if err := ctx.Err(); err != nil {
		return ScenarioInfrastructure{}, err
	}
	result := ScenarioInfrastructure{Namespace: "sc-" + strings.ToLower(rand.Text())}
	if infra.pulse != nil {
		opts := infra.pulse.ClientOptions()
		result.PulseAddress, result.PulsePassword = opts.Addr, opts.Password
	}
	if infra.temporal != nil {
		if err := infra.temporal.register(ctx, result.Namespace); err != nil {
			return ScenarioInfrastructure{}, err
		}
		result.TemporalAddress = infra.temporal.address
	}
	return result, nil
}

// Close stops the run's native servers and removes its private directory. All
// scenario processes must have stopped before this is called.
func (infra *ClusterInfrastructure) Close() error {
	infra.closeOnce.Do(func() {
		if infra.temporal != nil {
			infra.closeErr = infra.temporal.close()
		}
		if infra.pulse != nil {
			infra.closeErr = errors.Join(infra.closeErr, infra.pulse.Close())
		}
		if err := os.RemoveAll(infra.dir); err != nil {
			infra.closeErr = errors.Join(infra.closeErr, fmt.Errorf("remove evaluation run directory: %w", err))
		}
	})
	return infra.closeErr
}

// resolveTemporal uses the pinned install, or searches PATH if it is absent.
// An incomplete or invalid pinned install is reported to its owner.
func resolveTemporal(ctx context.Context, toolsDir string) (string, error) {
	var missing error
	if toolsDir != "" {
		binary, err := depinstall.ResolveBuildTools(ctx, toolsDir, depinstall.Temporal, depinstall.Options{})
		if !errors.Is(err, depinstall.ErrBuildToolNotInstalled) {
			return binary, err
		}
		missing = err
	}
	binary, err := exec.LookPath("temporal")
	if errors.Is(err, exec.ErrNotFound) && missing != nil {
		return "", missing
	}
	if err != nil {
		return "", err
	}
	return filepath.Abs(binary)
}
