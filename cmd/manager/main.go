package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/OZAM0415/Orchestrator/internal/healthz"
	"github.com/OZAM0415/Orchestrator/internal/httpserver"
)

const shutdownTimeout = 10 * time.Second

func main() {
	listenAddress := flag.String("listen", "127.0.0.1:8080", "Manager HTTP listen address")
	flag.Parse()

	if err := run(*listenAddress); err != nil {
		log.Fatal(err)
	}
}

func run(listenAddress string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	listener, err := net.Listen("tcp", listenAddress)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", listenAddress, err)
	}

	server := &http.Server{
		Handler:           newHandler(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	log.Printf("Manager listening on %s", listener.Addr())
	return httpserver.Serve(ctx, "Manager", server, listener, shutdownTimeout)
}

func newHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthz.Handler)
	return mux
}
