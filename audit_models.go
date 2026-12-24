package main

import (
	"context"
	"errors"
	"strings"
)

type Result struct {
	Target AuditTarget
	Data   SEOData
	Error  error
}

type ResultSummary struct {
	Received            int
	Saved               int
	Successful          int
	Failed              int
	PersistenceFailures int
}

func failedScanResult(data SEOData, code string, err error) Result {
	data.ScanStatus = scanStatusFailed
	data.ErrorCode = code
	data.ErrorMessage = sanitizeError(err)
	return Result{Data: data, Error: errors.New(data.ErrorMessage)}
}

type targetURLRecord struct {
	ID            int64
	URL           string
	DiscoverLinks bool
}

type AuditTarget struct {
	TargetID      int64
	RequestURL    string
	SafeURL       string
	Fingerprint   []byte
	DiscoverLinks bool
}

type targetURLSnapshot struct {
	HighWatermark int64
	Total         int64
	Successful    int64
	Failed        int64
}

type urlStreamSummary struct {
	Queued  int
	Skipped int
	Error   error
}

type targetURLBatchClaimer func(ctx context.Context, limit int) ([]targetURLRecord, error)

// shortContentType прибирає зайві параметри та обмежує довжину заголовка.
func shortContentType(value string) string {
	value, _, _ = strings.Cut(value, ";")
	value, _, _ = limitStorageString(strings.ToLower(strings.TrimSpace(value)), 100)
	return value
}
