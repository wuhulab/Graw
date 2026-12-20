//go:build windows

package graw

import (
	"os/exec"
	"time"
)

// configureCommandTree 在 Windows 上沿用 CommandContext 的默认终止逻辑；
// WaitDelay 防止子进程残留导致管道一直不关闭、Wait 阻塞到超时之后。
func configureCommandTree(cmd *exec.Cmd) {
	cmd.WaitDelay = 2 * time.Second
}
