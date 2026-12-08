package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"time"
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

func (a app) proxyACP(source string, argv []string, host record) int {
	proxy := newACPProxyWithHost(a, source, os.Stdout, host)
	// Agent EOF leaves the host connected, so drain may still deliver; a failed host write closes output.
	return runStdioProxy("np-acp", argv, proxy.fromHost, proxy.forwardAgent, func() {}, proxy.drain)
}

func runStdioProxy(label string, argv []string, input func([]byte), output func([]byte) error, eof, finish func()) int {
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
	fromAgent, err := cmd.StdoutPipe()
	if err != nil {
		fmt.Fprintln(os.Stderr, label+":", err)
		return 1
	}
	defer fromAgent.Close()

	signals := make(chan os.Signal, 8)
	notifyProxySignals(signals)
	defer signal.Stop(signals)
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, label+":", err)
		return acpExecStatus(err)
	}
	defer startPipeSignalGuard()()
	go func() {
		for sig := range signals {
			forwardProxySignal(cmd.Process, sig)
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
	outputErr := pumpACPLines(fromAgent, output)
	eof()
	if outputErr != nil {
		_ = fromAgent.Close()
		_ = toAgent.Close()
		waitCh := make(chan error, 1)
		go func() { waitCh <- cmd.Wait() }()
		var waitErr error
		select {
		case waitErr = <-waitCh:
		case <-time.After(proxyDisconnectGrace):
			_ = terminateChildGraceful(cmd.Process)
			select {
			case waitErr = <-waitCh:
			case <-time.After(proxyDisconnectKill):
				_ = terminateChildForce(cmd.Process)
				waitErr = <-waitCh
			}
		}
		signal.Stop(signals)
		close(signals)
		if waitErr == nil {
			return 0
		}
		if code, ok := brokenPipeExitCode(outputErr); ok {
			return code
		}
		return 1
	}
	err = cmd.Wait()
	signal.Stop(signals)
	close(signals)
	if err == nil {
		return 0
	}
	var exited *exec.ExitError
	if !errors.As(err, &exited) {
		fmt.Fprintln(os.Stderr, label+":", err)
		return 1
	}
	if code, ok := signalExitStatus(exited, finish); ok {
		return code
	}
	return exited.ExitCode()
}
