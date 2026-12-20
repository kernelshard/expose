package provider

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// TestRequestTunnel_DrainsStderrAfterLongLine verifies that cloudflared is not
// blocked on a full stderr pipe when a log line exceeds the scanner buffer.
func TestRequestTunnel_DrainsStderrAfterLongLine(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake cloudflared is a shell script")
	}

	dir := t.TempDir()
	// cloudflared logs to stderr; the URL line is followed by a 1MB line. The
	// scanner gives up at its 64KB limit, so the rest must still be drained
	// to keep the child from blocking on a full pipe.
	script := "#!/bin/sh\n" +
		"echo https://fake-tunnel.trycloudflare.com >&2\n" +
		"printf '%01000000d\\n' 0 >&2\n" +
		"exit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "cloudflared"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	url, cmd, err := requestTunnel(context.Background(), 3000, 5*time.Second)
	if err != nil {
		t.Fatalf("requestTunnel() error: %v", err)
	}
	if url != "https://fake-tunnel.trycloudflare.com" {
		t.Fatalf("requestTunnel() url = %q", url)
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		<-done
		t.Fatal("cloudflared did not exit: stderr pipe was not drained (process blocked on write)")
	}
}

// TestCloudflare_Connect tests the Connect method of Cloudflare provider
func TestCloudflare_Connect(t *testing.T) {
	cf := NewCloudFlare()

	// Mock RequestTunnel
	cf.RequestTunnel = func(ctx context.Context, port int, timeout time.Duration) (string, *exec.Cmd, error) {
		return "https://test-tunnel.trycloudflare.com", nil, nil
	}

	url, err := cf.Connect(context.Background(), 3000)
	if err != nil {
		t.Fatalf("Connect() failed: %v", err)
	}

	if url != "https://test-tunnel.trycloudflare.com" {
		t.Errorf("got %s, want test URL", url)
	}

	if cf.PublicURL() != url {
		t.Errorf("PublicURL() = %s, want %s", cf.PublicURL(), url)
	}
}

// TestCloudflare_ConnectError tests the Connect method when RequestTunnel returns an error
func TestCloudflare_ConnectError(t *testing.T) {
	cf := NewCloudFlare()

	cf.RequestTunnel = func(ctx context.Context, port int, timeout time.Duration) (string, *exec.Cmd, error) {
		return "", nil, errors.New("tunnel creation failed")
	}

	_, err := cf.Connect(context.Background(), 3000)
	if err == nil {
		t.Fatal("Expected error, got nil")
	}

	if cf.PublicURL() != "" {
		t.Errorf("PublicURL() should be empty, got %s", cf.PublicURL())
	}
}

// TestCloudflare_Name tests the Name method of Cloudflare provider
func TestCloudflare_Name(t *testing.T) {
	cf := NewCloudFlare()
	if got := cf.Name(); got != "Cloudflare" {
		t.Errorf("Name() = %s, want Cloudflare", got)
	}
}

// TestCloudflare_CloseBeforeConnect tests that Close can be called before Connect without error
func TestCloudflare_CloseBeforeConnect(t *testing.T) {
	cf := NewCloudFlare()
	if err := cf.Close(); err != nil {
		t.Errorf("Close() before Connect error: %v", err)
	}
}

// TestCloudflare_ConnectTimeout tests the Connect method with a context timeout
func TestCloudflare_ConnectTimeout(t *testing.T) {
	cf := NewCloudFlare()
	// Mock RequestTunnel to simulate delay
	cf.RequestTunnel = func(ctx context.Context, port int, timeout time.Duration) (string, *exec.Cmd, error) {
		<-ctx.Done()
		return "", nil, ctx.Err()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	_, err := cf.Connect(ctx, 3000)
	if err == nil {
		t.Fatal("Expected timeout error, got nil")
	}
}

// TestCloudflare_IsConnectedAndProcessKill tests IsConnected state and process cleanup on Close
func TestCloudflare_IsConnected_ProcessKill(t *testing.T) {
	cf := NewCloudFlare()

	if cf.IsConnected() {
		t.Errorf("expected IsConnected to be false before connect, got true")
	}

	// 2. Mock RequestTunnel returning a real dummy process
	cf.RequestTunnel = func(ctx context.Context, port int, timeout time.Duration) (string, *exec.Cmd, error) {
		cmd := exec.Command("sleep", "5") // Mock a long-running process
		if err := cmd.Start(); err != nil {
			return "", nil, err
		}
		return "https://test-tunnel.trycloudflare.com", cmd, nil
	}

	_, err := cf.Connect(context.Background(), 3000)
	if err != nil {
		t.Fatalf("Connect() failed: %v", err)
	}

	// 3. it's running, so should return true
	if !cf.IsConnected() {
		t.Errorf("expected IsConnected to be true after connect, got false")
	}

	// 4. Close should kill the process and reset state
	if err := cf.Close(); err != nil {
		t.Errorf("expected no error from Close, got %v", err)
	}

	if cf.IsConnected(){
		t.Errorf("expected IsConnected to be false after Close, got true")
	}

}

func TestCloudflare_Close_ReapsProcess(t *testing.T) {
	cf := NewCloudFlare()
	cmd := exec.Command("sleep", "10")
	if err := cmd.Start(); err != nil {
		t.Fatalf("failed to start sleep: %v", err)
	}

	cf.mu.Lock()
	cf.cmd = cmd
	cf.publicURL = "https://test-tunnel.trycloudflare.com"
	cf.mu.Unlock()

	// Prior to Close(), Wait has not been called, so ProcessState is nil
	if cmd.ProcessState != nil {
		t.Fatalf("expected ProcessState to be nil before Close")
	}

	if err := cf.Close(); err != nil {
		t.Fatalf("expected no error from Close, got %v", err)
	}

	// ProcessState is populated by Wait() when reaping the killed process
	if cmd.ProcessState == nil {
		t.Errorf("expected ProcessState to be non-nil after Close reaps the process")
	}
}
