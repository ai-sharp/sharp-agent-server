package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func (s *httpServer) httpStart() error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	server := &http.Server{
		Addr: s.listen, Handler: s.routes(),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10,
		BaseContext: func(_ net.Listener) context.Context { return ctx },
	}

	httpDone := make(chan error, 1)
	workerDone := make(chan error, 1)
	go func() { workerDone <- s.worker.Run(ctx) }()
	go func() { httpDone <- server.ListenAndServe() }()

	s.base.Log.Info("http server started", "address", s.listen)
	var cause error
	workerStopped := false
	select {
	case <-ctx.Done():
	case cause = <-httpDone:
	case cause = <-workerDone:
		workerStopped = true
	}

	cancel()
	shutdown, cleanup := context.WithTimeout(context.Background(), 15*time.Second)
	defer cleanup()
	if err := server.Shutdown(shutdown); err != nil {
		_ = server.Close()
	}
	if !workerStopped {
		select {
		case err := <-workerDone:
			if cause == nil {
				cause = err
			}
		case <-shutdown.Done():
			return errors.New("worker shutdown deadline exceeded")
		}
	}
	if errors.Is(cause, http.ErrServerClosed) {
		return nil
	}
	return cause
}
