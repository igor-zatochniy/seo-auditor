package desktop

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

const engineStartTimeout = 40 * time.Second

// engineIdleTimeout більший за паузу між сторінками одного аудиту. var лише для тестів.
var engineIdleTimeout = 3 * time.Minute

// engineFlags повторюють Dockerfile.browser і render-browser.sh: браузер не має власного доступу
// до мережі, усі файли сторінки завантажує сам аудитор.
var engineFlags = []string{
	"--headless=new", "--remote-debugging-port=0", "--log-level=3", "--disable-features=LogJsConsoleMessages", "--use-gl=angle", "--use-angle=swiftshader",
	"--proxy-server=http://127.0.0.1:9", "--proxy-bypass-list=<-loopback>", "--host-resolver-rules=MAP * ~NOTFOUND",
	"--force-webrtc-ip-handling-policy=disable_non_proxied_udp", "--disable-quic", "--disable-background-networking",
	"--disable-extensions", "--disable-sync", "--no-first-run", "--no-default-browser-check",
}

// Engine відкриває сторінки з JavaScript у встановленому Chrome або Edge. Браузер стартує без
// вікна лише тоді, коли він потрібен аудиту, і закривається після простою.
type Engine struct {
	program  string
	profile  string
	listener net.Listener

	mu      sync.Mutex
	command *exec.Cmd
	exited  chan struct{}
	address string
	clients int
	idle    *time.Timer
	closed  bool
}

func StartEngine(program, profile string) (*Engine, error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	e := &Engine{program: program, profile: profile, listener: listener}
	go e.accept()
	return e, nil
}

// URL — адреса для RENDER_BROWSER_URL. За нею браузер з'являється після першого звернення.
func (e *Engine) URL() string { return "http://" + e.listener.Addr().String() }

func (e *Engine) Close() {
	_ = e.listener.Close()
	e.mu.Lock()
	defer e.mu.Unlock()
	e.closed = true
	e.stop()
}

func (e *Engine) accept() {
	for {
		client, err := e.listener.Accept()
		if err != nil {
			return
		}
		go e.connect(client)
	}
}

func (e *Engine) connect(client net.Conn) {
	defer client.Close()
	address, err := e.acquire()
	if err != nil {
		slog.Error("Не вдалося запустити браузер для JavaScript", "browser", e.program, "error", err)
		return
	}
	defer e.release()
	browser, err := net.DialTimeout("tcp4", address, 5*time.Second)
	if err != nil {
		slog.Warn("Браузер для JavaScript не відповідає", "error", err)
		return
	}
	defer browser.Close()
	done := make(chan struct{}, 2)
	for _, pair := range [2][2]net.Conn{{browser, client}, {client, browser}} {
		go func() { _, _ = io.Copy(pair[0], pair[1]); done <- struct{}{} }()
	}
	<-done
}

func (e *Engine) acquire() (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return "", net.ErrClosed
	}
	if e.idle != nil {
		e.idle.Stop()
	}
	if !e.running() {
		if err := e.launch(); err != nil {
			e.stop()
			return "", err
		}
	}
	e.clients++
	return e.address, nil
}

func (e *Engine) release() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.clients--; e.clients == 0 {
		e.idle = time.AfterFunc(engineIdleTimeout, func() {
			e.mu.Lock()
			defer e.mu.Unlock()
			if e.clients == 0 {
				e.stop()
			}
		})
	}
}

func (e *Engine) running() bool {
	if e.command == nil {
		return false
	}
	select {
	case <-e.exited:
		return false
	default:
		return true
	}
}

func (e *Engine) launch() error {
	portFile := filepath.Join(e.profile, "DevToolsActivePort")
	if err := os.MkdirAll(e.profile, 0o700); err != nil {
		return err
	}
	if err := os.Remove(portFile); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	command := exec.Command(e.program, append(append([]string{}, engineFlags...), "--user-data-dir="+e.profile, "about:blank")...)
	hideConsole(command)
	if err := command.Start(); err != nil {
		return err
	}
	exited := make(chan struct{})
	e.command, e.exited = command, exited
	go func() { _ = command.Wait(); close(exited) }()
	if err := endWithProgram(command.Process); err != nil {
		slog.Warn("Браузер може лишитися працювати після аварійного закриття програми", "error", err)
	}
	// Обраний порт Chromium записує у файл профілю, щойно починає приймати з'єднання.
	deadline := time.After(engineStartTimeout)
	for {
		if raw, err := os.ReadFile(portFile); err == nil {
			line, _, complete := bytes.Cut(raw, []byte("\n"))
			if port, err := strconv.Atoi(string(bytes.TrimSpace(line))); complete && err == nil && port > 0 {
				e.address = localAddress(port)
				return nil
			}
		}
		select {
		case <-exited:
			return errors.New("браузер одразу закрився")
		case <-deadline:
			return errors.New("браузер не відповів вчасно")
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// stop викликається під e.mu.
func (e *Engine) stop() {
	if e.running() {
		_ = e.command.Process.Kill()
		<-e.exited
	}
	e.command = nil
}
