//go:build linux

package bmaexecutor

import (
	"os"
	"syscall"
)

// setCgroup starts the child in cgroup (CLONE_INTO_CGROUP); nil keeps the
// executor's cgroup.
func setCgroup(attrs *syscall.SysProcAttr, cgroup *os.File) {
	if cgroup == nil {
		return
	}
	attrs.UseCgroupFD = true
	attrs.CgroupFD = int(cgroup.Fd())
}
