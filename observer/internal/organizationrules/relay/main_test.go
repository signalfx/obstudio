package main

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"
)

func TestWaitForTCP(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := waitForTCP(ctx, listener.Addr().String()); err != nil {
		t.Fatal(err)
	}
	unready, stop := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer stop()
	if err := waitForTCP(unready, "127.0.0.1:0"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unavailable app should reach its deadline, got %v", err)
	}
}
