package desktop

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestReportIsSavedWithItsOwnName(t *testing.T) {
	home, err := OpenHome(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/audits/1/export/html", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+home.Settings.AccessToken {
			t.Error("застосунок не впізнає програму")
		}
		w.Header().Set("Content-Disposition", `attachment; filename="seo-audit-1.html"`)
		_, _ = w.Write([]byte("звіт"))
	})
	mux.HandleFunc("GET /api/audits/2/export/html", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":{"code":"running","message":"Аудит ще триває"}}`))
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	p := &program{home: home, address: server.URL}

	file, err := p.download(server.URL + "/api/audits/1/export/html")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), file.name)
	if err = file.save(path); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(path); filepath.Base(path) != "seo-audit-1.html" || string(raw) != "звіт" {
		t.Fatalf("збережено %s: %q", path, raw)
	}
	if _, err = p.download(server.URL + "/api/audits/2/export/html"); err == nil || err.Error() != "Аудит ще триває" {
		t.Fatalf("причина відмови: %v", err)
	}
}

func TestTokenNeverLeavesTheProgram(t *testing.T) {
	home, err := OpenHome(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stranger := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("запит пішов на чужу адресу") }))
	defer stranger.Close()
	p := &program{home: home, address: "http://127.0.0.1:1"}
	for _, address := range []string{stranger.URL + "/api/audits/1/export/html", "http://127.0.0.1:1@" + stranger.Listener.Addr().String() + "/api/", "http://127.0.0.1:1/", "file:///C:/Windows/win.ini"} {
		if _, err = p.download(address); err == nil {
			t.Errorf("прийнято адресу %s", address)
		}
	}
}

func TestFileNameIsSafeForWindows(t *testing.T) {
	for disposition, want := range map[string]string{
		`attachment; filename="seo-issues-1.csv"`:        "seo-issues-1.csv",
		`attachment; filename="..\\..\\evil:name?.html"`: `-..-evil-name-.html`,
		`attachment`: "seo-auditor",
		``:           "seo-auditor",
	} {
		if got := fileName(disposition); got != want {
			t.Errorf("%s: %q, очікувалося %q", disposition, got, want)
		}
	}
}
