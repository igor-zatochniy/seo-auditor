package desktop

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"strings"
	"time"
)

// reportFile — файл, який застосунок щойно підготував для збереження.
type reportFile struct {
	name string
	body io.ReadCloser
}

// download забирає файл звіту в застосунку. Токен іде лише на власну адресу програми, тому жодна
// сторінка не змусить надіслати його кудись іще.
func (p *program) download(address string) (*reportFile, error) {
	if !strings.HasPrefix(address, p.address+"/api/") {
		return nil, errors.New("це не файл програми")
	}
	request, err := http.NewRequest(http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+p.home.Settings.AccessToken)
	// Звіт великого сайту складається кілька хвилин, а сам файл передається одразу.
	client := &http.Client{Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true, ResponseHeaderTimeout: 5 * time.Minute}}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		defer response.Body.Close()
		var failure struct{ Error struct{ Message string } }
		_ = json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&failure)
		if failure.Error.Message == "" {
			failure.Error.Message = response.Status
		}
		return nil, errors.New(failure.Error.Message)
	}
	return &reportFile{name: fileName(response.Header.Get("Content-Disposition")), body: response.Body}, nil
}

// fileName лишає з імені, яке надіслав застосунок, лише дозволене у Windows.
func fileName(disposition string) string {
	_, options, _ := mime.ParseMediaType(disposition)
	name := strings.Map(func(r rune) rune {
		if r < ' ' || strings.ContainsRune(`<>:"/\|?*`, r) {
			return '-'
		}
		return r
	}, options["filename"])
	if name = strings.Trim(name, " ."); name == "" {
		return "seo-auditor"
	}
	return name
}

// save записує файл повністю або не лишає нічого.
func (f *reportFile) save(path string) error {
	defer f.body.Close()
	target, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("не вдалося створити файл: %w", err)
	}
	_, err = io.Copy(target, f.body)
	if err = errors.Join(err, target.Close()); err != nil {
		_ = os.Remove(path)
		return fmt.Errorf("не вдалося записати файл: %w", err)
	}
	return nil
}
