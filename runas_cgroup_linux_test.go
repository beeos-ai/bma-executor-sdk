//go:build linux

package bmaexecutor

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// TestRunAsCgroupStartsWorkloadsInTheCgroup: a RunAs with a Cgroup makes
// every workload spawn path (setCredential: bash, processes, MCP servers,
// brains; the terminal attributes) start the child in that cgroup
// (CLONE_INTO_CGROUP), so a workload that exhausts its memory is limited and
// OOM-killed there instead of starving the executor.
func TestRunAsCgroupStartsWorkloadsInTheCgroup(t *testing.T) {
	dir, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dir.Close() })
	runAs := &RunAs{UID: 65534, GID: 65534, Cgroup: dir}

	cmd := exec.Command("true")
	setCredential(cmd, runAs)
	if a := cmd.SysProcAttr; a == nil || !a.UseCgroupFD || a.CgroupFD != int(dir.Fd()) || a.Credential == nil {
		t.Fatalf("setCredential attributes = %+v, want the workload credential and CgroupFD %d", a, dir.Fd())
	}

	attrs := &syscall.SysProcAttr{Setsid: true, Setctty: true}
	applyRunAs(attrs, runAs)
	if !attrs.UseCgroupFD || attrs.CgroupFD != int(dir.Fd()) || attrs.Credential == nil || !attrs.Setsid {
		t.Fatalf("terminal attributes = %+v, want the workload credential and CgroupFD %d", attrs, dir.Fd())
	}

	plain := exec.Command("true")
	setCredential(plain, &RunAs{UID: 65534, GID: 65534})
	if plain.SysProcAttr.UseCgroupFD {
		t.Fatal("a RunAs without Cgroup must keep the executor's cgroup")
	}
}

// TestRunAsCgroupMovesTheWorkloadForReal starts a process into a fresh child
// cgroup of this process's own cgroup and reads it back from /proc. It needs
// root and a writable cgroup v2 hierarchy (an E2B guest, a privileged runner).
func TestRunAsCgroupMovesTheWorkloadForReal(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("creating a cgroup needs root")
	}
	self, err := os.ReadFile("/proc/self/cgroup")
	if err != nil || !strings.HasPrefix(string(self), "0::") {
		t.Skip("no cgroup v2")
	}
	path := filepath.Join("/sys/fs/cgroup", strings.TrimSpace(strings.TrimPrefix(string(self), "0::")), "bma-sdk-test")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Skipf("cgroup hierarchy not writable: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(path) })
	dir, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dir.Close() })
	cmd := exec.Command("cat", "/proc/self/cgroup")
	setCredential(cmd, &RunAs{UID: uint32(os.Getuid()), GID: uint32(os.Getgid()), Cgroup: dir})
	out, err := cmd.Output()
	if err != nil {
		t.Skipf("spawn into the cgroup: %v (a parent cgroup with processes cannot take children here)", err)
	}
	if !strings.HasSuffix(strings.TrimSpace(string(out)), "/bma-sdk-test") {
		t.Fatalf("workload cgroup = %q, want .../bma-sdk-test", out)
	}
}
