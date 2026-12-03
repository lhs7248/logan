package main

import (
	"context"
	"log"
	"logan/servergo/internal/workbench"
	"logan/servergo/internal/workbenchruntime"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	if err := run(); err != nil {
		log.Print("workbench stopped: ", err)
		os.Exit(1)
	}
}
func run() error {
	addr := os.Getenv("WORKBENCH_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8091"
	}
	s, err := workbenchruntime.Open(addr)
	if err != nil {
		return err
	}
	defer s.Close()
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.HealthHTTP)
	mux.HandleFunc("/readyz", s.HealthHTTP)
	mux.Handle(workbench.Base+"/", s)
	registerUI(mux)
	httpServer := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 45 * time.Second, WriteTimeout: 45 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 64 << 10}
	stopped := make(chan os.Signal, 1)
	signal.Notify(stopped, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(stopped)
	go func() {
		<-stopped
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(ctx)
	}()
	log.Printf("workbench listening on %s", addr)
	if err = httpServer.ListenAndServe(); err != http.ErrServerClosed {
		return err
	}
	return nil
}
