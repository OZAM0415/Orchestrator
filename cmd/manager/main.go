package main

import (
	"flag"
	"log"
	"net"
	"net/http"
	"time"

	"github.com/OZAM0415/Orchestrator/internal/healthz"
)

func main() {
	listenAddress := flag.String("listen", "127.0.0.1:8080", "Manager HTTP listen address")
	flag.Parse()

	listener, err := net.Listen("tcp", *listenAddress)
	if err != nil {
		log.Fatal(err)
	}

	server := &http.Server{
		Handler:           newHandler(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	log.Printf("Manager listening on %s", listener.Addr())
	if err := server.Serve(listener); err != nil {
		log.Fatal(err)
	}
}

func newHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthz.Handler)
	return mux
}
