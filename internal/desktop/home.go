// Package desktop запускає SEO Auditor як звичайну програму, без Docker: піднімає вбудовану
// базу даних, відкриває власне вікно й після закриття зупиняє все, що запустив.
package desktop

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const maxLogBytes = 10 << 20

// Settings створюються один раз. Ключ відбитків не можна міняти: за ним порівнюються аудити.
type Settings struct {
	AccessToken      string     `json:"access_token"`
	FingerprintKey   string     `json:"fingerprint_key"`
	DatabasePassword string     `json:"database_password"`
	WebPort          int        `json:"web_port"`
	Window           *Placement `json:"window,omitempty"`
	SaveFolder       string     `json:"save_folder,omitempty"`
}

// Placement — де користувач лишив вікно минулого разу.
type Placement struct {
	Left, Top, Right, Bottom int32
	Maximized                bool
}

// Home — тека з усім, що належить користувачу: база, налаштування, звіти й журнали.
type Home struct {
	Dir      string
	Settings Settings
}

// DataDir вибирає теку даних. Тека data поруч із програмою вмикає портативний режим.
func DataDir(executable string) (string, error) {
	if dir := os.Getenv("SEO_AUDITOR_HOME"); dir != "" {
		return filepath.Abs(dir)
	}
	portable := filepath.Join(filepath.Dir(executable), "data")
	if info, err := os.Stat(portable); err == nil && info.IsDir() {
		return portable, nil
	}
	base, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("не знайдено теку користувача: %w", err)
	}
	return filepath.Join(base, "SEO Auditor"), nil
}

func OpenHome(dir string) (*Home, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("не вдалося створити теку даних: %w", err)
	}
	h := &Home{Dir: dir}
	raw, err := os.ReadFile(h.path("settings.json"))
	switch {
	case err == nil:
		err = json.Unmarshal(raw, &h.Settings)
	case errors.Is(err, fs.ErrNotExist):
		// Флешка з FAT32 не вміє обмежувати доступ, але програма на ній має працювати.
		if err = protect(dir); err != nil {
			slog.Warn("Не вдалося обмежити доступ до теки даних", "error", err)
		}
		err = nil
	}
	if err != nil {
		// Новий ключ зробив би старі аудити чужими, тому пошкоджений файл не перезаписується.
		return nil, fmt.Errorf("не вдалося прочитати settings.json: %w", err)
	}
	for _, secret := range []*string{&h.Settings.AccessToken, &h.Settings.FingerprintKey, &h.Settings.DatabasePassword} {
		if *secret == "" {
			*secret = newSecret()
		}
	}
	return h, h.save()
}

func (h *Home) path(name ...string) string {
	return filepath.Join(append([]string{h.Dir}, name...)...)
}

func (h *Home) save() error {
	raw, err := json.MarshalIndent(h.Settings, "", "  ")
	if err != nil {
		return err
	}
	return replaceFile(h.path("settings.json"), raw)
}

// ChooseWebPort лишає той самий порт між запусками, щоб працювали закладки.
func (h *Home) ChooseWebPort() (int, error) {
	if port := h.Settings.WebPort; port > 0 && portIsFree(port) {
		return port, nil
	}
	port, err := freePort()
	if err != nil {
		return 0, err
	}
	h.Settings.WebPort = port
	return port, h.save()
}

// LogFile відкриває журнал. Попередній файл зберігається один, щоб журнал не ріс безмежно.
func (h *Home) LogFile() (*os.File, error) {
	return openLog(h.path("logs", "auditor.log"))
}

func openLog(name string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return nil, err
	}
	if info, err := os.Stat(name); err == nil && info.Size() > maxLogBytes {
		_ = os.Rename(name, strings.TrimSuffix(name, ".log")+".old.log")
	}
	return os.OpenFile(name, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
}

func newSecret() string {
	raw := make([]byte, 32)
	_, _ = rand.Read(raw) // crypto/rand не повертає помилок
	return hex.EncodeToString(raw)
}

// replaceFile пише поруч і перейменовує: вимкнення живлення не лишить половини файлу.
func replaceFile(name string, raw []byte) error {
	draft := name + ".new"
	if err := os.WriteFile(draft, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(draft, name)
}

func freePort() (int, error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return 0, fmt.Errorf("не знайдено вільного порту: %w", err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port, nil
}

func portIsFree(port int) bool {
	listener, err := net.Listen("tcp4", localAddress(port))
	if err != nil {
		return false
	}
	return listener.Close() == nil
}

func localAddress(port int) string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) }
