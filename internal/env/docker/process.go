package docker

import (
	"errors"
	"os"
	"os/exec"

	"shelton/internal/env"
)

type processHandle struct {
	cmd    *exec.Cmd
	stdout *capture
	stderr *capture
	done   chan struct{}
}

func (p *processHandle) wait() {
	_ = p.cmd.Wait()
	close(p.done)
}

func (p *processHandle) PID() int {
	if p.cmd.Process == nil {
		return 0
	}
	return p.cmd.Process.Pid
}

func (p *processHandle) Done() <-chan struct{} { return p.done }

func (p *processHandle) ExitCode() int {
	select {
	case <-p.done:
	default:
		return -1
	}
	if p.cmd.ProcessState == nil {
		return -1
	}
	return p.cmd.ProcessState.ExitCode()
}

func (p *processHandle) Kill() error {
	select {
	case <-p.done:
		return nil
	default:
	}
	pid := p.PID()
	if pid == 0 {
		return nil
	}
	if err := killProcessGroup(pid); err != nil {
		return err
	}
	if err := p.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	return nil
}

func (p *processHandle) Output() env.ProcessOutput {
	stdout, stdoutTruncated := p.stdout.Snapshot()
	stderr, stderrTruncated := p.stderr.Snapshot()
	return env.ProcessOutput{
		Stdout:    stdout,
		Stderr:    stderr,
		Truncated: stdoutTruncated || stderrTruncated,
	}
}
