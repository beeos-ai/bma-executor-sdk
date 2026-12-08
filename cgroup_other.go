//go:build !windows && !linux

package bmaexecutor

import (
	"os"
	"syscall"
)

// setCgroup is Linux only (RunAs.Cgroup).
func setCgroup(*syscall.SysProcAttr, *os.File) {}
