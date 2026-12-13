package agent

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

// setGroup запускает команду в новой группе процессов консоли.
func setGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}

// killGroup убивает дерево процессов pid через taskkill /T; os.ErrProcessDone — процесса уже нет.
func killGroup(pid int) error {
	// taskkill выходит с 128, когда процесса с таким pid нет.
	err := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(pid)).Run()
	if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() == 128 {
		return os.ErrProcessDone
	}
	return err
}

// signalName пуст: процесс Windows завершается кодом выхода, а не сигналом.
func signalName(*os.ProcessState) string { return "" }
