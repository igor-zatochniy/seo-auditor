package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sync/atomic"
	"time"
)

const (
	programTitle = "SEO Auditor"
	stopTimeout  = 90 * time.Second
)

// errRunning — програма вже працює з цією текою даних.
var errRunning = errors.New("програма вже запущена")

// Auditor — сам застосунок. Він пише журнал у log, а коли готовий приймати запити, бере порт
// через listen і працює, доки не скасують контекст.
type Auditor func(ctx context.Context, log io.Writer, listen func() (net.Listener, error)) int

type program struct {
	home     *Home
	log      *os.File
	database *Database
	engine   *Engine
	door     *Doorway
	address  string // http://127.0.0.1:порт
	url      string // та сама адреса з токеном для першого відкриття
	// ready — застосунок уже працює: до цього базу ні про що питати.
	ready atomic.Bool
	// failed отримує помилку, якщо застосунок зупинився раніше, ніж закрили вікно.
	failed chan error
	// finish зупиняє застосунок і базу та чекає на них.
	finish func()
}

// Run відкриває вікно програми й повертається, коли користувач його закрив і все зупинено.
func Run(auditor Auditor) int {
	// Вікно Windows живе в одному потоці операційної системи.
	runtime.LockOSThread()
	home, unlock, err := claimHome()
	if errors.Is(err, errRunning) {
		return 0
	}
	if err != nil {
		showError(err.Error())
		return 1
	}
	defer unlock()
	p := &program{home: home, failed: make(chan error, 1)}
	if err = p.open(); err != nil {
		showError(p.explain(err))
		return 1
	}
	defer p.close()

	ctx, stop := context.WithCancel(context.Background())
	finished := make(chan struct{})
	p.finish = func() { stop(); <-finished }
	defer p.finish()
	go func() {
		defer close(finished)
		if err := p.work(ctx, auditor); err != nil && ctx.Err() == nil {
			slog.Error("Програма зупинилася через помилку", "error", err)
			p.failed <- err
		}
	}()
	failure := p.showWindow()
	p.finish()
	if failure != nil {
		showError(p.explain(failure))
		return 1
	}
	return 0
}

// Quit закриває програму, яка працює з тією самою текою даних: перед оновленням або видаленням.
func Quit() int {
	dir, err := dataDir()
	if err != nil {
		return 1
	}
	if _, err = os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return 0
	}
	asked := false
	for deadline := time.Now().Add(stopTimeout); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		unlock, err := lockFile(filepath.Join(dir, "program.lock"))
		if err == nil {
			defer unlock()
			return stopAbandonedDatabase(dir)
		}
		if !errors.Is(err, errRunning) {
			return 1
		}
		if !asked {
			asked = askToClose(dir)
		}
	}
	return 1
}

// stopAbandonedDatabase зупиняє базу, яка пережила аварійне закриття програми: інакше її файли зайняті.
func stopAbandonedDatabase(dir string) int {
	engineDir, err := databaseEngine()
	if err != nil {
		return 1
	}
	home, err := OpenHome(dir)
	if err != nil {
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), stopTimeout)
	defer cancel()
	database := NewDatabase(home, engineDir)
	if err = database.Stop(ctx); err != nil && database.isRunning(ctx) {
		return 1
	}
	return 0
}

func dataDir() (string, error) {
	executable, err := os.Executable()
	if err != nil {
		return "", err
	}
	return DataDir(executable)
}

// claimHome відкриває теку даних лише для однієї програми. Другий запуск показує вже відкрите
// вікно, а якщо попередня програма саме закривається — чекає на неї.
func claimHome() (*Home, func(), error) {
	dir, err := dataDir()
	if err != nil {
		return nil, nil, err
	}
	if err = os.MkdirAll(dir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("не вдалося створити теку даних: %w", err)
	}
	for deadline := time.Now().Add(stopTimeout); ; time.Sleep(200 * time.Millisecond) {
		unlock, err := lockFile(filepath.Join(dir, "program.lock"))
		if err == nil {
			home, err := OpenHome(dir)
			if err != nil {
				unlock()
				return nil, nil, err
			}
			return home, unlock, nil
		}
		if !errors.Is(err, errRunning) {
			return nil, nil, fmt.Errorf("не вдалося відкрити теку даних: %w", err)
		}
		if showRunning(dir) {
			return nil, nil, errRunning
		}
		if time.Now().After(deadline) {
			return nil, nil, errors.New("SEO Auditor уже запущено, але він не відповідає. Завершіть його в диспетчері завдань і спробуйте ще раз")
		}
	}
}

// open готує все, що потрібно до появи вікна; тривалі кроки виконує work.
func (p *program) open() (err error) {
	if p.log, err = p.home.LogFile(); err != nil {
		return err
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(p.log, nil)))
	_ = debug.SetCrashOutput(p.log, debug.CrashOptions{})
	// Звіти та інші відносні шляхи застосунку ведуть у теку даних, а не в теку програми.
	if err = os.Chdir(p.home.Dir); err != nil {
		return err
	}
	engineDir, err := databaseEngine()
	if err != nil {
		return err
	}
	p.database = NewDatabase(p.home, engineDir)
	port, err := p.home.ChooseWebPort()
	if err != nil {
		return err
	}
	if p.door, err = OpenDoorway(port); err != nil {
		return err
	}
	p.address = "http://" + localAddress(port)
	p.url = p.address + "/#access_token=" + p.home.Settings.AccessToken
	settings := map[string]string{
		"WEB_ADDR":               localAddress(port),
		"WEB_ACCESS_TOKEN":       p.home.Settings.AccessToken,
		"TARGET_FINGERPRINT_KEY": p.home.Settings.FingerprintKey,
	}
	if browser := findBrowser(); browser == "" {
		slog.Warn("Chrome або Edge не знайдено: перевірки JavaScript вимкнено")
	} else if p.engine, err = StartEngine(browser, p.home.path("browser")); err != nil {
		return err
	} else {
		settings["RENDER_BROWSER_URL"] = p.engine.URL()
	}
	return setEnvironment(settings)
}

// work запускає базу й застосунок, а після закриття вікна зупиняє їх у зворотному порядку.
func (p *program) work(ctx context.Context, auditor Auditor) error {
	defer func() {
		stopping, cancel := context.WithTimeout(context.Background(), stopTimeout)
		defer cancel()
		if err := p.database.Stop(stopping); err != nil {
			slog.Warn("База даних не зупинилася вчасно", "error", err)
		}
	}()
	if p.database.IsNew() {
		p.door.Say("Перший запуск: створюємо базу даних. Це триває до хвилини…")
	} else {
		p.door.Say("Відкриваємо базу даних…")
	}
	if err := p.database.Start(ctx); err != nil {
		return err
	}
	if err := setEnvironment(map[string]string{"DATABASE_URL": p.database.URL()}); err != nil {
		return err
	}
	p.door.Say("Відкриваємо ваші аудити…")
	go p.stayAwake(ctx)
	open := func() (net.Listener, error) { p.ready.Store(true); return p.door.HandOver() }
	if code := auditor(ctx, p.log, open); ctx.Err() == nil {
		return fmt.Errorf("застосунок завершився з кодом %d", code)
	}
	return nil
}

func (p *program) close() {
	if p.engine != nil {
		p.engine.Close()
	}
	_ = p.home.save()
	_ = p.log.Close()
}

// auditIsRunning питає застосунок. Доки він не працює, зупиняти ще нічого.
func (p *program) auditIsRunning() bool {
	client := &http.Client{Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}, Timeout: 2 * time.Second}
	for deadline := time.Now().Add(2 * time.Second); p.ready.Load() && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		response, err := client.Get(p.address + "/readyz")
		if err != nil {
			continue
		}
		var state struct {
			AuditRunning bool `json:"audit_running"`
		}
		err = json.NewDecoder(response.Body).Decode(&state)
		_ = response.Body.Close()
		if err == nil && response.StatusCode == http.StatusOK {
			return state.AuditRunning
		}
	}
	return false
}

// stayAwake не дає комп'ютеру заснути посеред аудиту.
func (p *program) stayAwake(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(30 * time.Second):
			if p.auditIsRunning() {
				postponeSleep()
			}
		}
	}
}

func (p *program) explain(err error) string {
	return fmt.Sprintf("SEO Auditor не запустився.\n\n%v\n\nПодробиці записано в теці:\n%s", err, p.home.path("logs"))
}

func setEnvironment(values map[string]string) error {
	for name, value := range values {
		if err := os.Setenv(name, value); err != nil {
			return err
		}
	}
	return nil
}

// databaseEngine шукає PostgreSQL, який лежить поруч із програмою.
func databaseEngine() (string, error) {
	dir := os.Getenv("SEO_AUDITOR_PGSQL")
	if dir == "" {
		executable, err := os.Executable()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(filepath.Dir(executable), "pgsql", "bin")
	}
	name := "pg_ctl"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
		return "", errors.New("поруч із програмою немає теки pgsql. Розпакуйте архів повністю або встановіть програму ще раз")
	}
	return dir, nil
}
