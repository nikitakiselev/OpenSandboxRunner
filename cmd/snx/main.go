package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sync/atomic"
	"syscall"
	"time"

	"snx/internal/snx"
)

const (
	configPath   = "/etc/snx/snx.json"
	statePath    = "/var/lib/snx/state.db"
	startupRetry = 2 * time.Second
	sweepEvery   = 10 * time.Second
	shutdownWait = 30 * time.Second
)

var version = "dev"

func main() {
	if filepath.Base(os.Args[0]) == "snx-file" {
		err := snx.FileMain(os.Args[1:], os.Stdin, os.Stdout)
		if err != nil {
			log.Print(err)
		}
		os.Exit(snx.FileExitCode(err))
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, os.Args[1:]); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if slices.Equal(args, []string{"version"}) {
		_, err := fmt.Fprintln(os.Stdout, version)
		return err
	}
	if !slices.Equal(args, []string{"daemon"}) {
		return errors.New("usage: snx <daemon|version>")
	}
	cfg, err := snx.LoadConfig(configPath)
	if err != nil {
		return err
	}
	db, err := snx.Open(statePath)
	if err != nil {
		return err
	}
	defer db.Close()
	listener, err := net.Listen("tcp4", cfg.Listen)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	service := snx.NewWithContext(ctx, db, snx.NewIncusHost(cfg), cfg, time.Now)
	var ready atomic.Bool
	// Attempt recovery before serving. If Incus is unavailable, the listener
	// can report the outage while a single maintenance worker retries.
	ready.Store(recoverService(ctx, service))
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		maintain(ctx, service, &ready)
	}()

	handler := service.Handler()
	server := &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !ready.Load() {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				w.Write([]byte("{\"code\":\"incus_unavailable\",\"message\":\"startup recovery incomplete\",\"details\":{}}\n"))
				return
			}
			handler.ServeHTTP(w, r)
		}),
	}
	serverDone := make(chan error, 1)
	go func() { serverDone <- server.Serve(listener) }()
	select {
	case err = <-serverDone:
	case <-ctx.Done():
	}
	cancel()
	stop, done := context.WithTimeout(context.Background(), shutdownWait)
	defer done()
	shutdownErr := server.Shutdown(stop)
	if shutdownErr != nil {
		shutdownErr = errors.Join(shutdownErr, server.Close())
	}
	select {
	case <-workerDone:
	case <-stop.Done():
		shutdownErr = errors.Join(shutdownErr, stop.Err())
	}
	return errors.Join(err, shutdownErr)
}

func recoverService(ctx context.Context, s *snx.Service) bool {
	attempt, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	err := s.Recover(attempt)
	if err != nil && ctx.Err() == nil {
		log.Printf("startup recovery: %v", err)
	}
	return !errors.Is(err, snx.ErrRecoveryBlocked) && attempt.Err() == nil
}

func maintain(ctx context.Context, s *snx.Service, ready *atomic.Bool) {
	for !ready.Load() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(startupRetry):
			ready.Store(recoverService(ctx, s))
		}
	}
	tick := time.NewTicker(sweepEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if err := s.Sweep(ctx); err != nil && ctx.Err() == nil {
				log.Printf("sweep: %v", err)
			}
		}
	}
}
