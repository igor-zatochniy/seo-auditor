package desktop

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestHomeKeepsSecretsBetweenLaunches(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "SEO Auditor")
	first, err := OpenHome(dir)
	if err != nil {
		t.Fatal(err)
	}
	secrets := []string{first.Settings.AccessToken, first.Settings.FingerprintKey, first.Settings.DatabasePassword}
	for i, secret := range secrets {
		if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(secret) || secret == secrets[(i+1)%len(secrets)] {
			t.Fatalf("секрет %d не випадковий", i)
		}
	}
	port, err := first.ChooseWebPort()
	if err != nil {
		t.Fatal(err)
	}
	second, err := OpenHome(dir)
	if err != nil {
		t.Fatal(err)
	}
	if second.Settings != first.Settings || second.Settings.WebPort != port {
		t.Fatalf("налаштування змінилися: %d і %d", second.Settings.WebPort, port)
	}
}

func TestHomeDoesNotReplaceDamagedSettings(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(name, []byte(`{"access_token":"abc`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenHome(dir); err == nil {
		t.Fatal("пошкоджені налаштування прийнято")
	}
	if raw, _ := os.ReadFile(name); string(raw) != `{"access_token":"abc` {
		t.Fatalf("файл перезаписано: %q", raw)
	}
}

func TestHomeChoosesAnotherPortWhenItsPortIsBusy(t *testing.T) {
	home, err := OpenHome(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	port, err := home.ChooseWebPort()
	if err != nil {
		t.Fatal(err)
	}
	if again, err := home.ChooseWebPort(); err != nil || again != port {
		t.Fatalf("вільний порт змінено: %d → %d, %v", port, again, err)
	}
	busy, err := net.Listen("tcp4", localAddress(port))
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	if another, err := home.ChooseWebPort(); err != nil || another == port {
		t.Fatalf("вибрано зайнятий порт %d, %v", another, err)
	}
}

func TestPortableProgramKeepsDataNextToItself(t *testing.T) {
	t.Setenv("SEO_AUDITOR_HOME", "")
	folder := t.TempDir()
	program := filepath.Join(folder, "seo-auditor.exe")
	installed, err := DataDir(program)
	if err != nil {
		t.Skip("у цьому середовищі немає теки користувача:", err)
	}
	if strings.HasPrefix(installed, folder) || filepath.Base(installed) != "SEO Auditor" {
		t.Fatalf("дані встановленої програми: %s", installed)
	}
	if err = os.Mkdir(filepath.Join(folder, "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	if portable, err := DataDir(program); err != nil || portable != filepath.Join(folder, "data") {
		t.Fatalf("дані портативної програми: %s, %v", portable, err)
	}
}

func TestOnlyOneProgramUsesDataFolder(t *testing.T) {
	name := filepath.Join(t.TempDir(), "program.lock")
	unlock, err := lockFile(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = lockFile(name); err != errRunning {
		t.Fatalf("другий запуск отримав доступ: %v", err)
	}
	unlock()
	unlock, err = lockFile(name)
	if err != nil {
		t.Fatalf("тека не звільнилася: %v", err)
	}
	unlock()
}

func TestLogIsRotatedOnce(t *testing.T) {
	name := filepath.Join(t.TempDir(), "logs", "auditor.log")
	for range 3 {
		log, err := openLog(name)
		if err != nil {
			t.Fatal(err)
		}
		if err = errors.Join(log.Close(), os.Truncate(name, maxLogBytes+1)); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(filepath.Dir(name))
	if err != nil || len(entries) != 2 || entries[1].Name() != "auditor.old.log" {
		t.Fatalf("журнали: %v, %v", entries, err)
	}
}
