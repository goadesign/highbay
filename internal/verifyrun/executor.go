// This file binds a verification or live executor to the process group and
// control pipe its parent created. The group lives as long as the executor.
package verifyrun

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/goadesign/highbay/internal/verify"
)

// executorContext checks the parent supplied a group led by this process and
// a read-only control pipe before installing any group signal. The context
// lets the owning parent request a graceful stop by signaling this process.
func executorContext() (context.Context, context.CancelFunc, error) {
	if syscall.Getpgrp() != os.Getpid() {
		return nil, nil, errors.New("the verification executor requires its own process group")
	}
	var stat unix.Stat_t
	if err := unix.Fstat(passedFD, &stat); err != nil {
		return nil, nil, fmt.Errorf("read the verification executor's control descriptor: %w", err)
	}
	flags, err := unix.FcntlInt(passedFD, unix.F_GETFL, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("read the verification executor's control descriptor flags: %w", err)
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFIFO || flags&unix.O_ACCMODE != unix.O_RDONLY {
		return nil, nil, errors.New("the verification executor requires the read end of a control pipe")
	}
	syscall.CloseOnExec(passedFD)
	control := os.NewFile(passedFD, "control")
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	go watchSupervisor(control)
	return ctx, stop, nil
}

// watchSupervisor reads the control pipe until its owner ends, then kills
// the executor and every process still in its group.
func watchSupervisor(control *os.File) {
	if _, err := io.Copy(io.Discard, control); err != nil {
		fmt.Fprintf(os.Stderr, "read control pipe: %v\n", err)
	}
	if err := syscall.Kill(0, syscall.SIGKILL); err != nil {
		fmt.Fprintf(os.Stderr, "kill verification process group: %v\n", err)
	}
}

// runExecutorDownload runs the download inside a verified executor group.
// Its only caller is preparation, before the executor starts a suite. A
// cancellation gives Git children the full grace to remove fetch locks even
// when Go exits immediately. The parent owns the forced stop and drain.
func runExecutorDownload(cmd *exec.Cmd) error {
	var signaled time.Time
	cmd.Cancel = func() error {
		if err := syscall.Kill(0, syscall.SIGTERM); err != nil {
			return err
		}
		signaled = time.Now()
		return nil
	}
	cmd.WaitDelay = verify.DownloadStopGrace
	err := cmd.Run()
	// Run has joined the goroutine that invokes Cancel. The executor itself
	// still belongs to the group, so an empty-group check cannot end grace.
	if !signaled.IsZero() {
		time.Sleep(time.Until(signaled.Add(verify.DownloadStopGrace)))
	}
	return err
}
