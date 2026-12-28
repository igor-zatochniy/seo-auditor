package desktop

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// testDatabase потребує PostgreSQL з програми: SEO_AUDITOR_PGSQL вказує на його теку bin.
func testDatabase(t *testing.T, dir string) *Database {
	t.Helper()
	bin := os.Getenv("SEO_AUDITOR_PGSQL")
	if bin == "" {
		t.Skip("SEO_AUDITOR_PGSQL не задано")
	}
	if os.Geteuid() == 0 {
		t.Skip("PostgreSQL не запускається від root")
	}
	home, err := OpenHome(dir)
	if err != nil {
		t.Fatal(err)
	}
	return NewDatabase(home, bin)
}

func TestDatabaseSurvivesRestartAndCrash(t *testing.T) {
	// Пробіли й кирилиця є у шляхах більшості українських користувачів Windows.
	dir := filepath.Join(t.TempDir(), "Ігор Їжак", "SEO Auditor")
	database := testDatabase(t, dir)
	ctx := t.Context()
	if !database.IsNew() {
		t.Fatal("база вже існує")
	}
	if err := database.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer database.Stop(context.Background())
	connection, err := database.connect(ctx, databaseName, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var lowered, encoding string
	var found bool
	if err = connection.QueryRow(ctx, `SELECT lower('ПЕРЕВІРКА ЇЖАКІВ'), 'Ґанок' ILIKE 'ґАНОК', current_setting('server_encoding')`).Scan(&lowered, &found, &encoding); err != nil {
		t.Fatal(err)
	}
	if lowered != "перевірка їжаків" || !found || encoding != "UTF8" {
		t.Fatalf("кирилиця: %q, %v, %s", lowered, found, encoding)
	}
	if _, err = connection.Exec(ctx, "CREATE TABLE audits AS SELECT 'звіт' AS name"); err != nil {
		t.Fatal(err)
	}
	_ = connection.Close(ctx)

	// Програму закрили аварійно, а база лишилася: новий запуск має підхопити ту саму.
	again := testDatabase(t, dir)
	if err = again.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if again.port.Load() != database.port.Load() {
		t.Fatal("поруч із робочою базою запущено другу")
	}
	if err = again.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if err = again.Stop(ctx); err != nil {
		t.Fatalf("повторна зупинка: %v", err)
	}

	third := testDatabase(t, dir)
	if err = third.Start(ctx); err != nil {
		t.Fatal(err)
	}
	connection, err = third.connect(ctx, databaseName, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var name string
	if err = connection.QueryRow(ctx, "SELECT name FROM audits").Scan(&name); err != nil || name != "звіт" {
		t.Fatalf("дані зникли після перезапуску: %q, %v", name, err)
	}
	_ = connection.Close(ctx)
	if err = third.Stop(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestInterruptedFirstLaunchStartsOver(t *testing.T) {
	database := testDatabase(t, t.TempDir())
	if err := os.MkdirAll(database.Data+".new", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(database.Data+".new", "PG_VERSION"), []byte("16\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := database.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := database.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(database.Data + ".*"); len(left) != 0 {
		t.Fatalf("лишилися чернетки або пароль: %v", left)
	}
}

// Програму встановлено в теку користувача з кирилицею в імені: так було, коли initdb
// відповідав «invalid byte sequence for encoding "UTF8"» і програма не відкривалася.
func TestDatabaseStartsFromCyrillicFolder(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("мова шляхів важлива лише для Windows")
	}
	dir := filepath.Join(t.TempDir(), "Пользователь 2")
	database := testDatabase(t, filepath.Join(dir, "SEO Auditor"))
	program := filepath.Join(dir, "Programs", "SEO Auditor", "pgsql")
	if err := os.CopyFS(program, os.DirFS(filepath.Dir(database.Bin))); err != nil {
		t.Fatal(err)
	}
	database.Bin = filepath.Join(program, "bin")
	if err := database.Start(t.Context()); err != nil {
		log, _ := os.ReadFile(database.Log)
		t.Fatalf("%v\n%s", err, log)
	}
	if err := database.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestPlainShareAvoidsNationalLetters(t *testing.T) {
	plain, national := t.TempDir(), filepath.Join(t.TempDir(), "Ігор", "share")
	for _, dir := range []string{filepath.Join(plain, "share", "timezone"), filepath.Join(national, "timezone")} {
		if err := errors.Join(os.MkdirAll(dir, 0o700), os.WriteFile(filepath.Join(dir, "Kyiv"), []byte("зона"), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	for _, source := range []string{filepath.Join(plain, "share"), filepath.Join(plain, "немає")} {
		if share, _, err := plainShare(source, []string{plain}); share != "" || err != nil {
			t.Errorf("%s: копія не потрібна, а отримано %q, %v", source, share, err)
		}
	}
	if isPlain(systemPath(national)) {
		t.Skip("Windows дала теці коротке ім'я, копія не потрібна")
	}
	missing := filepath.Join(plain, "missing")
	share, remove, err := plainShare(national, []string{"", national, missing, plain})
	if err != nil || !isPlain(share) || filepath.Dir(filepath.Dir(share)) != plain {
		t.Fatalf("копія службових файлів: %q, %v", share, err)
	}
	if raw, err := os.ReadFile(filepath.Join(share, "timezone", "Kyiv")); err != nil || string(raw) != "зона" {
		t.Fatalf("у копії: %q, %v", raw, err)
	}
	remove()
	if left, _ := filepath.Glob(filepath.Join(plain, "SEO Auditor*")); len(left) != 0 {
		t.Fatalf("лишилася копія: %v", left)
	}
	if _, _, err = plainShare(national, []string{missing}); err == nil {
		t.Fatal("немає теки для копії, а помилки не видно")
	}
}
