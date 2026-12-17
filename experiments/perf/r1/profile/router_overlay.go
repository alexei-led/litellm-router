// This file is overlaid into cmd/router only for the isolated diagnosis build.
package main

import (
	"log"
	"net"
	"net/http"
	"net/http/pprof"
	"time"
)

func init() {
	ln, err := net.Listen("tcp4", "127.0.0.1:6060")
	if err != nil {
		log.Fatalf("local profile listener: %v", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /debug/pprof/profile", pprof.Profile)
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 2 * time.Second}
	go func() {
		if err := srv.Serve(ln); err != nil {
			log.Printf("local profile listener stopped: %v", err)
		}
	}()
}
