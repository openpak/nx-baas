package main

import (
	"context"
	"log"
	"net/http"
	"sync"
	"time"
)

// Drain all listeners concurrently. Leave time for cleanup before the container
// runtime's ten-second kill deadline, even when a client keeps a stream open.
func drain(timeout time.Duration, servers ...*http.Server) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var wg sync.WaitGroup
	for _, srv := range servers {
		if srv == nil {
			continue
		}
		wg.Go(func() {
			if err := srv.Shutdown(ctx); err != nil {
				log.Printf("HTTP drain on %s: %v, closing connections", srv.Addr, err)
				_ = srv.Close()
			}
		})
	}
	wg.Wait()
}

// closeStore bounds the wait for checked-out connections after listener drain.
func closeStore(closeDB func()) {
	done := make(chan struct{})
	go func() { closeDB(); close(done) }()
	select {
	case <-done:
	case <-time.After(1500 * time.Millisecond):
		log.Print("database cleanup deadline reached with connections still in use")
	}
}
