//go:build !windows

package desktop

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"syscall"
)

func hideConsole(*exec.Cmd) {}

func systemPath(path string) string { return path }

func readablePath(...string) error { return nil }

func plainFolders() []string { return []string{os.TempDir()} }

func endWithProgram(*os.Process) error { return nil }

func protect(dir string) error { return os.Chmod(dir, 0o700) }

func postponeSleep() {}

func showError(text string) { fmt.Fprintln(os.Stderr, text) }

func showRunning(string) bool { return false }

func askToClose(string) bool { return false }

func lockFile(name string) (func(), error) {
	file, err := os.OpenFile(name, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errRunning
		}
		return nil, err
	}
	return func() { _ = file.Close() }, nil
}

func findBrowser() string {
	if path := os.Getenv("SEO_AUDITOR_BROWSER"); path != "" {
		return path
	}
	for _, name := range []string{"google-chrome", "chromium", "chromium-browser", "microsoft-edge"} {
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
	}
	return ""
}

// showWindow поза Windows відкриває звичайний браузер і працює до Ctrl+C.
func (p *program) showWindow() error {
	fmt.Println(programTitle+":", p.url)
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	_ = exec.Command(opener, p.url).Start()
	interrupted := make(chan os.Signal, 1)
	signal.Notify(interrupted, os.Interrupt, syscall.SIGTERM)
	select {
	case <-interrupted:
		return nil
	case err := <-p.failed:
		return err
	}
}
