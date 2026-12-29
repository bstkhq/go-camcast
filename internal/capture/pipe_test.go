//go:build unix

package capture

import (
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestAPipeIsNoRecording(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pipe")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() {
		ended <- Source{Device: "file:" + path, Width: 64, Height: 48, FPS: 30}.Run(t.Context(), func([]byte, time.Time) {})
	}()
	select {
	case err := <-ended:
		if err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Errorf("error %v, want that it is not a regular file", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("it waits for someone to write to the pipe")
	}
}
