package desktop

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	databaseUser = "auditor"
	databaseName = "seo_auditor"
)

// Database — PostgreSQL, який іде разом із програмою. Він слухає лише 127.0.0.1 на випадковому
// порту, тож не заважає іншому PostgreSQL на цьому комп'ютері.
type Database struct {
	Bin      string // тека з initdb, pg_ctl і postgres
	Data     string
	Log      string
	Password string

	port atomic.Int64
}

func NewDatabase(home *Home, bin string) *Database {
	return &Database{Bin: bin, Data: home.path("database"), Log: home.path("logs", "database.log"), Password: home.Settings.DatabasePassword}
}

func (d *Database) URL() string { return d.address(databaseName) }

func (d *Database) address(name string) string {
	u := url.URL{Scheme: "postgres", User: url.UserPassword(databaseUser, d.Password), Host: localAddress(int(d.port.Load())), Path: "/" + name, RawQuery: "sslmode=disable"}
	return u.String()
}

func (d *Database) IsNew() bool {
	_, err := os.Stat(filepath.Join(d.Data, "PG_VERSION"))
	return errors.Is(err, fs.ErrNotExist)
}

func (d *Database) Start(ctx context.Context) error {
	if d.IsNew() {
		if err := d.create(ctx); err != nil {
			return fmt.Errorf("не вдалося створити базу даних: %w", err)
		}
	}
	// Після аварійного закриття програми база лишається працювати: досить знайти її порт.
	if d.isRunning(ctx) {
		d.port.Store(int64(d.lastPort()))
	}
	if d.port.Load() == 0 {
		if err := d.launch(ctx); err != nil {
			return fmt.Errorf("не вдалося запустити базу даних: %w", err)
		}
	}
	return d.prepare(ctx)
}

// create готує базу в чернетці: перерваний перший запуск не лишить половини бази.
func (d *Database) create(ctx context.Context) error {
	draft := d.Data + ".new"
	if err := errors.Join(os.RemoveAll(draft), os.MkdirAll(draft, 0o700)); err != nil {
		return err
	}
	secret := d.Data + ".password"
	if err := os.WriteFile(secret, []byte(d.Password), 0o600); err != nil {
		return err
	}
	defer os.Remove(secret)
	// Без ICU PostgreSQL на Windows не вміє порівнювати кирилицю без урахування регістру.
	if err := d.run(ctx, "initdb", "--pgdata="+systemPath(draft), "--username="+databaseUser, "--pwfile="+systemPath(secret), "--auth=scram-sha-256",
		"--encoding=UTF8", "--locale=C", "--locale-provider=icu", "--icu-locale=und", "--no-instructions"); err != nil {
		return err
	}
	// Антивірус може на мить тримати щойно створені файли.
	var err error
	for range 20 {
		if err = os.Rename(draft, d.Data); err == nil {
			return nil
		}
		time.Sleep(250 * time.Millisecond)
	}
	return err
}

func (d *Database) launch(ctx context.Context) error {
	port, err := freePort()
	if err != nil {
		return err
	}
	d.port.Store(int64(port))
	options := []string{"-p " + strconv.Itoa(port)}
	for _, option := range []string{"listen_addresses=127.0.0.1", "unix_socket_directories=", "max_connections=60", "shared_buffers=256MB",
		// Втрата останніх миттєвостей після вимкнення живлення не псує базу, а аудит працює помітно швидше.
		"synchronous_commit=off", "wal_level=minimal", "max_wal_senders=0", "log_min_messages=warning"} {
		options = append(options, "-c "+option)
	}
	return d.run(ctx, "pg_ctl", "start", "--wait", "--timeout=90", "--pgdata="+systemPath(d.Data), "--options="+strings.Join(options, " "))
}

func (d *Database) Stop(ctx context.Context) error {
	if _, err := os.Stat(filepath.Join(d.Data, "postmaster.pid")); err != nil {
		return nil // база ще не встигла запуститися
	}
	return d.run(ctx, "pg_ctl", "stop", "--wait", "--timeout=60", "--mode=fast", "--pgdata="+systemPath(d.Data))
}

func (d *Database) isRunning(ctx context.Context) bool {
	return d.run(ctx, "pg_ctl", "status", "--pgdata="+systemPath(d.Data)) == nil
}

// lastPort читає порт із postmaster.pid: четвертий рядок файлу.
func (d *Database) lastPort() int {
	raw, err := os.ReadFile(filepath.Join(d.Data, "postmaster.pid"))
	if err != nil {
		return 0
	}
	lines := strings.Split(string(raw), "\n")
	if len(lines) < 4 {
		return 0
	}
	port, _ := strconv.Atoi(strings.TrimSpace(lines[3]))
	return port
}

func (d *Database) prepare(ctx context.Context) error {
	connection, err := d.connect(ctx, "postgres", time.Minute)
	if err != nil {
		return fmt.Errorf("база даних не відповідає: %w", err)
	}
	defer connection.Close(context.WithoutCancel(ctx))
	var exists bool
	if err = connection.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM pg_database WHERE datname=$1)", databaseName).Scan(&exists); err != nil || exists {
		return err
	}
	_, err = connection.Exec(ctx, "CREATE DATABASE "+databaseName)
	return err
}

// connect чекає: після вимкнення живлення база спершу відновлює журнал і не приймає з'єднань.
func (d *Database) connect(ctx context.Context, name string, patience time.Duration) (*pgx.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	for {
		connection, err := pgx.Connect(ctx, d.address(name))
		if err == nil {
			return connection, nil
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// run пише вивід одразу у файл: через pipe pg_ctl не завершувався б, доки працює сама база.
func (d *Database) run(ctx context.Context, program string, args ...string) error {
	log, err := openLog(d.Log)
	if err != nil {
		return err
	}
	defer log.Close()
	if runtime.GOOS == "windows" {
		program += ".exe"
	}
	command := exec.CommandContext(ctx, systemPath(filepath.Join(d.Bin, program)), args...)
	command.Env = append(os.Environ(), "LC_ALL=C", "LC_MESSAGES=C")
	command.Stdout, command.Stderr = log, log
	hideConsole(command)
	if err = command.Run(); err != nil {
		return fmt.Errorf("%s: %w", program, err)
	}
	return nil
}
