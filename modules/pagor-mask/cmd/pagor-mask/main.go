package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/k0ngk0ng/cpa-guard/modules/pagor-mask/internal/gateway"
	"github.com/k0ngk0ng/cpa-guard/modules/pagor-mask/internal/guard"
)

func run() error {
	path := flag.String("config", "config.json", "configuration file")
	install := flag.String("install-model", "", "install verified AstrLink Guard files in this directory")
	revision := flag.Bool("model-revision", false, "print the compatible AstrLink Guard revision")
	flag.Parse()
	if *revision {
		fmt.Println(guard.Revision)
		return nil
	}
	if *install != "" {
		if err := guard.Install(context.Background(), *install); err != nil {
			return err
		}
		fmt.Printf("AstrLink Guard ready in %s\n", *install)
		return nil
	}
	g, addr, err := gateway.Load(*path)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	defer ln.Close()
	server := &http.Server{Handler: g, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 60 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	done := make(chan error, 1)
	go func() { done <- server.Serve(ln) }()
	fmt.Printf("http://%s\n", ln.Addr())
	select {
	case err = <-done:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		drain, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return server.Shutdown(drain)
	}
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
