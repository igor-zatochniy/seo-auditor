package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"syscall"
	"time"
)

const (
	egressProbeTimeout  = 2 * time.Second
	egressProbeInterval = time.Second
	egressGuardTimeout  = 90 * time.Second
)

// egress-guard відхиляє весь loopback, крім порту web-інтерфейсу. Тому з'єднання
// з власним тимчасовим портом вдається лише без firewall. Перевірка не виходить
// за межі контейнера й не залежить від поведінки зовнішньої мережі.
func probeEgressGuard(ctx context.Context) error {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("open egress probe listener: %w", err)
	}
	defer listener.Close()
	dialer := net.Dialer{Timeout: egressProbeTimeout}
	conn, err := dialer.DialContext(ctx, "tcp4", listener.Addr().String())
	if err == nil {
		_ = conn.Close()
		return errors.New("egress firewall is not active: loopback connection was accepted")
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return nil
	}
	return fmt.Errorf("egress firewall state is unknown: %w", err)
}

// Після перезапуску Docker daemon порядок depends_on не застосовується, тому
// parser сам чекає правил спільного network namespace до першого з'єднання.
func waitForEgressGuard(ctx context.Context, probe func(context.Context) error, timeout, interval time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for waiting := false; ; waiting = true {
		err := probe(ctx)
		if err == nil {
			return nil
		}
		if !waiting {
			slog.Info("Очікується мережевий захист egress-guard", "timeout", timeout.String())
		}
		if waitErr := waitForRetry(ctx, interval); waitErr != nil {
			return err
		}
	}
}
