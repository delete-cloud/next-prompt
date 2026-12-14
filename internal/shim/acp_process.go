package shim

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"sync"
	"time"

	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
)

func pumpACPLines(input io.Reader, forward func([]byte) error) error {
	reader := bufio.NewReader(input)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			if writeErr := forward(line); writeErr != nil {
				return writeErr
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

const (
	proxyDisconnectGrace = 150 * time.Millisecond
	proxyDisconnectKill  = 350 * time.Millisecond
)

var proxyExitStdoutDrain = 300 * time.Millisecond

func proxyChildExitCode(label string, err error, finish func()) int {
	if err == nil {
		return 0
	}
	var exited *exec.ExitError
	if !errors.As(err, &exited) {
		fmt.Fprintln(os.Stderr, label+":", err)
		return 1
	}
	if code, ok := platform.SignalExitStatus(exited, finish); ok {
		return code
	}
	return exited.ExitCode()
}

func proxyACP(a store.App, source string, argv []string, host store.Record) int {
	proxy := newACPProxyWithHost(a, source, os.Stdout, host)
	asyncErr := make(chan error, 1)
	proxy.onOutputErr = func(err error) {
		select {
		case asyncErr <- err:
		default:
		}
	}
	// Agent EOF leaves the host connected, so drain may still deliver; a failed host write closes output.
	return runStdioProxyWithAbort("np-acp", argv, proxy.fromHost, proxy.forwardAgent, func() {}, proxy.drain, asyncErr)
}

func runStdioProxy(label string, argv []string, input func([]byte), output func([]byte) error, eof, finish func()) int {
	return runStdioProxyWithAbort(label, argv, input, output, eof, finish, nil)
}

func runStdioProxyWithAbort(label string, argv []string, input func([]byte), output func([]byte) error, eof, finish func(), asyncErr <-chan error) int {
	defer finish()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), "NEXT_PROMPT_SHIM=1")
	cmd.Stderr = os.Stderr
	toAgent, err := cmd.StdinPipe()
	if err != nil {
		fmt.Fprintln(os.Stderr, label+":", err)
		return 1
	}
	defer toAgent.Close()
	fromAgent, agentStdout, err := os.Pipe()
	if err != nil {
		fmt.Fprintln(os.Stderr, label+":", err)
		return 1
	}
	defer fromAgent.Close()
	cmd.Stdout = agentStdout

	signals := make(chan os.Signal, 8)
	platform.NotifyProxySignals(signals)
	defer signal.Stop(signals)
	if err := cmd.Start(); err != nil {
		_ = agentStdout.Close()
		fmt.Fprintln(os.Stderr, label+":", err)
		return platform.ACPExecStatus(err)
	}
	_ = agentStdout.Close()
	defer platform.StartPipeSignalGuard()()
	stopSignals := sync.OnceFunc(func() {
		signal.Stop(signals)
		close(signals)
	})
	defer stopSignals()
	go func() {
		for sig := range signals {
			platform.ForwardProxySignal(cmd.Process, sig)
		}
	}()

	go func() {
		defer toAgent.Close()
		_ = pumpACPLines(os.Stdin, func(line []byte) error {
			input(line)
			_, err := toAgent.Write(line)
			return err
		})
	}()
	pumpDone := make(chan error, 1)
	go func() {
		pumpDone <- pumpACPLines(fromAgent, output)
	}()
	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()
	var outputErr error
	var waitErr error
	pumpExited := false
	childExited := false
	select {
	case outputErr = <-pumpDone:
		pumpExited = true
	case outputErr = <-asyncErr:
	case waitErr = <-waitCh:
		childExited = true
	}
	if childExited {
		stopSignals()
		select {
		case outputErr = <-pumpDone:
			pumpExited = true
		default:
			drain := time.NewTimer(proxyExitStdoutDrain)
			select {
			case outputErr = <-pumpDone:
				pumpExited = true
			case outputErr = <-asyncErr:
			case <-drain.C:
			}
			drain.Stop()
		}
		if !pumpExited {
			_ = fromAgent.Close()
			<-pumpDone
		}
		_ = toAgent.Close()
		eof()
		if outputErr != nil {
			if code, ok := platform.BrokenPipeExitCode(outputErr); ok {
				return code
			}
		}
		return proxyChildExitCode(label, waitErr, finish)
	}
	eof()
	if outputErr == nil {
		select {
		case waitErr = <-waitCh:
			stopSignals()
			return proxyChildExitCode(label, waitErr, finish)
		case outputErr = <-asyncErr:
			// Async delivery failed after clean stdout EOF while the child remained alive;
			// fall through to the disconnect teardown reusing waitCh.
		}
	}
	_ = fromAgent.Close()
	_ = toAgent.Close()
	select {
	case waitErr = <-waitCh:
	case <-time.After(proxyDisconnectGrace):
		_ = platform.TerminateChildGraceful(cmd.Process)
		select {
		case waitErr = <-waitCh:
		case <-time.After(proxyDisconnectKill):
			_ = platform.TerminateChildForce(cmd.Process)
			waitErr = <-waitCh
		}
	}
	if !pumpExited {
		<-pumpDone
	}
	stopSignals()
	if waitErr == nil {
		if code, ok := platform.BrokenPipeExitCode(outputErr); ok {
			return code
		}
		return 0
	}
	if code, ok := platform.BrokenPipeExitCode(outputErr); ok {
		return code
	}
	return 1
}
