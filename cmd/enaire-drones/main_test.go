package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// L01: Explicitly set blank/whitespace ENAIRE_DRONES_BASE_URL must fail closed with exit 2.
func TestRunMainBlankBaseURLFailsClosed(t *testing.T) {
	var out, errBuf bytes.Buffer
	lookup := func(key string) (string, bool) {
		if key == "ENAIRE_DRONES_BASE_URL" {
			return "   ", true
		}
		return "", false
	}
	code := runMain(context.Background(), []string{"version"}, lookup, strings.NewReader(""), &out, &errBuf)
	if code != 2 {
		t.Fatalf("L01: expected exit 2 for blank ENAIRE_DRONES_BASE_URL, got %d (stderr=%s)", code, errBuf.String())
	}
	if !strings.Contains(errBuf.String(), "ENAIRE_DRONES_BASE_URL") {
		t.Fatalf("L01: expected ENAIRE_DRONES_BASE_URL error message, got %s", errBuf.String())
	}
}

// M07 & M08: Real subprocess pipe tests on Unix verifying:
// - M07: closed stdout pipe exits with code 1 (EPIPE), NOT signal 13 (SIGPIPE)
// - M08: SIGTERM terminates a CLI write blocked on a full pipe promptly instead of hanging.
func TestRealBinaryPipeSIGPIPEAndSIGTERM(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix pipe/signal test")
	}

	bin := filepath.Join(t.TempDir(), "enaire-drones-test")
	build := exec.Command("go", "build", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("failed to build binary: %v\n%s", err, string(out))
	}

	t.Run("M07 closed stdout pipe returns exit 1 instead of SIGPIPE", func(t *testing.T) {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		_ = r.Close() // Close reader before starting child so stdout writes hit EPIPE!
		defer w.Close()

		var errBuf bytes.Buffer
		cmd := exec.Command(bin, "version")
		cmd.Stdout = w
		cmd.Stderr = &errBuf
		err = cmd.Run()
		if err == nil {
			t.Fatalf("expected non-zero exit on closed stdout pipe")
		}
		var exitErr *exec.ExitError
		if ok := errorAs(err, &exitErr); !ok {
			t.Fatalf("expected *exec.ExitError, got %T: %v", err, err)
		}
		if ws, ok := exitErr.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			t.Fatalf("M07: process died by signal %v instead of exiting 1", ws.Signal())
		}
		if exitErr.ExitCode() != 1 {
			t.Fatalf("M07: expected exit code 1, got %d (stderr=%s)", exitErr.ExitCode(), errBuf.String())
		}
		if !strings.Contains(errBuf.String(), `"error"`) {
			t.Fatalf("M07: expected structured JSON error on stderr, got %q", errBuf.String())
		}
	})

	t.Run("M08 SIGTERM terminates CLI blocked on full stdout pipe promptly", func(t *testing.T) {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		defer w.Close()

		// Fill the OS pipe buffer directly via syscall.Write in nonblocking mode so child stdout.Write blocks.
		fd := int(w.Fd())
		if err := syscall.SetNonblock(fd, true); err != nil {
			t.Fatal(err)
		}
		filler := bytes.Repeat([]byte("X"), 4096)
		for {
			_, werr := syscall.Write(fd, filler)
			if werr != nil {
				break
			}
		}
		if err := syscall.SetNonblock(fd, false); err != nil {
			t.Fatal(err)
		}

		cmd := exec.Command(bin, "help")
		cmd.Stdout = w
		var errBuf bytes.Buffer
		cmd.Stderr = &errBuf
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case err := <-done:
			if err == nil {
				t.Fatalf("M08: expected non-zero exit after SIGTERM, got 0")
			}
		case <-time.After(1 * time.Second):
			_ = cmd.Process.Kill()
			t.Fatalf("M08: child process ignored SIGTERM while blocked on full stdout pipe")
		}
	})
}

func errorAs(err error, target **exec.ExitError) bool {
	if ee, ok := err.(*exec.ExitError); ok {
		*target = ee
		return true
	}
	return false
}
