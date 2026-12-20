//go:build !windows

package graw

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// configureCommandTree 让非交互命令在独立进程组中运行，并在超时取消时杀掉整组进程。
// 默认的 CommandContext 只杀直接子进程（如 /bin/sh），其派生的 sleep 等子进程仍持有
// stdout/stderr 管道，导致 cmd.Wait 一直阻塞到孙进程退出，超时形同虚设。
// WaitDelay 作为兜底：即使有孙进程逃逸出进程组，也会在延迟后关闭管道并返回。
func configureCommandTree(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 2 * time.Second
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
			if errors.Is(err, syscall.ESRCH) {
				return os.ErrProcessDone
			}
			return err
		}
		return nil
	}
}
