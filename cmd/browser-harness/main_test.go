package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCLIDaemonAutoSpawnStartStatusStop(t *testing.T) {
	binPath := filepath.Join(t.TempDir(), "browser-harness")
	build := exec.Command("go", "build", "-o", binPath, ".")
	out, err := build.CombinedOutput()
	require.NoError(t, err, "go build failed: %s", string(out))

	// Use short temp dir so Unix socket path stays within macOS 104-byte limit.
	sockDir, err := os.MkdirTemp("", "bh-cli-*")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "d.sock")

	// Start daemon via CLI (exercises EnsureRunning -> auto-spawned `--socket <sock> daemon start --foreground`).
	startCmd := exec.Command(binPath, "--socket", sockPath, "daemon", "start")
	startOut, err := startCmd.CombinedOutput()
	require.NoError(t, err, "daemon start failed: %s", string(startOut))

	var status struct {
		PID        int    `json:"pid"`
		SocketPath string `json:"socketPath"`
	}
	require.NoError(t, json.Unmarshal(startOut, &status), "output=%s", string(startOut))
	assert.Positive(t, status.PID)
	assert.Equal(t, sockPath, status.SocketPath)

	// Query status.
	statusCmd := exec.Command(binPath, "--socket", sockPath, "daemon", "status")
	statusOut, err := statusCmd.CombinedOutput()
	require.NoError(t, err, "daemon status failed: %s", string(statusOut))

	// Stop daemon cleanly.
	stopCmd := exec.Command(binPath, "--socket", sockPath, "daemon", "stop")
	stopOut, err := stopCmd.CombinedOutput()
	require.NoError(t, err, "daemon stop failed: %s", string(stopOut))
	assert.Contains(t, string(stopOut), `"stopped": true`)
}
