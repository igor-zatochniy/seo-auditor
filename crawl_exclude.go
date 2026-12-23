package main

import (
	"fmt"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxExcludePatterns      = 20
	maxExcludePatternLength = 200
	// Ознака виключеної адреси в audit_crawl_inventory.deferred.
	inventoryExcluded = int32(8)
)

// normalizeExcludePatterns готує фрагменти адрес, які не треба сканувати.
func normalizeExcludePatterns(raw []string) ([]string, error) {
	patterns := []string{}
	seen := map[string]bool{}
	for _, value := range raw {
		value = strings.ToLower(strings.TrimSpace(value))
		if value == "" || seen[value] {
			continue
		}
		if !utf8.ValidString(value) || utf8.RuneCountInString(value) > maxExcludePatternLength || strings.ContainsFunc(value, unicode.IsControl) {
			return nil, fmt.Errorf("виключення: до %d символів без керівних знаків", maxExcludePatternLength)
		}
		if value == "/" || strings.Contains(value, "://") {
			return nil, fmt.Errorf("виключення %q охоплює весь сайт; вкажіть частину адреси, наприклад /ru/ або ?", value)
		}
		seen[value] = true
		patterns = append(patterns, value)
	}
	if len(patterns) > maxExcludePatterns {
		return nil, fmt.Errorf("виключення: не більше %d фрагментів", maxExcludePatterns)
	}
	return patterns, nil
}

// excludedURL шукає фрагмент у шляху й параметрах, тож домен не збігається випадково.
func excludedURL(raw string, patterns []string) bool {
	if len(patterns) == 0 {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	encoded := strings.ToLower(u.RequestURI())
	decoded := encoded
	if path, err := url.PathUnescape(encoded); err == nil {
		decoded = strings.ToLower(path)
	}
	for _, pattern := range patterns {
		if strings.Contains(encoded, pattern) || strings.Contains(decoded, pattern) {
			return true
		}
	}
	return false
}
