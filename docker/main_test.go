package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") != "1" {
		return
	}
	switch os.Getenv("HELPER_MODE") {
	case "graceful":
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGTERM)
		_, _ = fmt.Fprintln(os.Stdout, "ready")

		select {
		case <-sigCh:
		case <-time.After(5 * time.Second):
			_, _ = fmt.Fprintln(os.Stderr, "timed out waiting for SIGTERM")
			os.Exit(2)
		}

		pid := os.Getpid()
		pgid, err := syscall.Getpgid(0)
		if err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "getpgid failed: %v\n", err)
			os.Exit(3)
		}
		if pgid != pid {
			_, _ = fmt.Fprintf(os.Stderr, "expected pgid %d == pid %d\n", pgid, pid)
			os.Exit(4)
		}

		time.Sleep(50 * time.Millisecond)
		if marker := os.Getenv("HELPER_MARKER"); marker != "" {
			if err := os.WriteFile(marker, []byte(fmt.Sprintf("%d:%d", pid, pgid)), 0600); err != nil {
				_, _ = fmt.Fprintf(os.Stderr, "write marker failed: %v\n", err)
				os.Exit(5)
			}
		}
		os.Exit(0)
	case "exit0":
		os.Exit(0)
	case "exit1":
		os.Exit(1)
	default:
		_, _ = fmt.Fprintf(os.Stderr, "unknown HELPER_MODE=%q\n", os.Getenv("HELPER_MODE"))
		os.Exit(2)
	}
}

func helperCmd(mode string, extraEnv ...string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], "-test.run=TestHelperProcess")
	env := append(os.Environ(), "GO_WANT_HELPER_PROCESS=1", "HELPER_MODE="+mode)
	env = append(env, extraEnv...)
	cmd.Env = env
	return cmd
}

func TestRunSupervisedGracefulSIGTERM(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "cleaned")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer r.Close()
	defer w.Close()

	cmd := helperCmd("graceful", "HELPER_MARKER="+marker)
	cmd.Stdout = w
	cmd.Stderr = os.Stderr

	sigCh := make(chan os.Signal, 2)
	type result struct {
		sig os.Signal
		err error
	}
	resCh := make(chan result, 1)
	go func() {
		sig, err := runSupervised(cmd, sigCh)
		resCh <- result{sig: sig, err: err}
	}()

	readyCh := make(chan string, 1)
	go func() {
		line, err := bufio.NewReader(r).ReadString('\n')
		if err != nil {
			readyCh <- "ERR:" + err.Error()
			return
		}
		readyCh <- strings.TrimSpace(line)
	}()

	select {
	case line := <-readyCh:
		if line != "ready" {
			t.Fatalf("expected ready signal from helper, got %q", line)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for helper to become ready")
	}

	sentAt := time.Now()
	sigCh <- syscall.SIGTERM

	var res result
	select {
	case res = <-resCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for runSupervised to return")
	}
	elapsed := time.Since(sentAt)

	if res.sig != syscall.SIGTERM {
		t.Fatalf("gotSig = %v, want %v", res.sig, syscall.SIGTERM)
	}
	if res.err != nil {
		t.Fatalf("err = %v, want nil", res.err)
	}
	if elapsed < 40*time.Millisecond {
		t.Fatalf("runSupervised returned too early (%v), expected it to wait for cleanup", elapsed)
	}
	data, err := os.ReadFile(marker)
	if err != nil {
		t.Fatalf("expected cleanup marker file at %s: %v", marker, err)
	}
	if string(data) == "" {
		t.Fatal("cleanup marker file is empty")
	}
}

func TestRunSupervisedUnexpectedExit(t *testing.T) {
	t.Run("exit0", func(t *testing.T) {
		cmd := helperCmd("exit0")
		gotSig, err := runSupervised(cmd, make(chan os.Signal, 1))
		if gotSig != nil {
			t.Fatalf("gotSig = %v, want nil", gotSig)
		}
		if err != nil {
			t.Fatalf("err = %v, want nil", err)
		}
	})

	t.Run("exit1", func(t *testing.T) {
		cmd := helperCmd("exit1")
		gotSig, err := runSupervised(cmd, make(chan os.Signal, 1))
		if gotSig != nil {
			t.Fatalf("gotSig = %v, want nil", gotSig)
		}
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
			t.Fatalf("err = %v, want *exec.ExitError with code 1", err)
		}
	})
}

func TestRunSupervisedPreQueuedSignal(t *testing.T) {
	cmd := helperCmd("exit1")
	sigCh := make(chan os.Signal, 1)
	sigCh <- syscall.SIGTERM

	gotSig, err := runSupervised(cmd, sigCh)
	if gotSig != syscall.SIGTERM {
		t.Fatalf("gotSig = %v, want %v", gotSig, syscall.SIGTERM)
	}
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if cmd.Process != nil {
		t.Fatalf("expected child process not to be started, got pid %d", cmd.Process.Pid)
	}
}
