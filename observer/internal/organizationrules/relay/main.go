// The relay runs in its own container with no external network. The
// application shares its loopback interface, and only the relay sees the
// Unix socket directory that connects it to the verifier.
package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

func main() {
	if len(os.Args) != 5 {
		log.Fatal("expected a socket directory, application address, OTLP address, and startup deadline")
	}
	sockets, application, otlp := os.Args[1], os.Args[2], os.Args[3]
	deadline, err := strconv.ParseInt(os.Args[4], 10, 64)
	if err != nil {
		log.Fatal("invalid startup deadline")
	}
	telemetry, err := net.Listen("tcp", otlp)
	if err != nil {
		log.Fatal(err)
	}
	defer telemetry.Close()
	fmt.Println("ready")
	overflow := filepath.Join(sockets, "overflow")
	go forward(telemetry, "unix", filepath.Join(sockets, "otlp.sock"), overflow)

	// Publish the request socket only after the application accepts TCP.
	// This readiness check sends no HTTP request to the application.
	ctx, cancel := context.WithDeadline(context.Background(), time.Unix(0, deadline))
	err = waitForTCP(ctx, application)
	cancel()
	if err != nil {
		log.Print("application did not start listening before the verification deadline")
		os.Exit(124)
	}
	requests, err := net.Listen("unix", filepath.Join(sockets, "app.sock"))
	if err != nil {
		log.Fatal(err)
	}
	defer requests.Close()
	forward(requests, "tcp", application, overflow)
}

func waitForTCP(ctx context.Context, address string) error {
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	dialer := net.Dialer{Timeout: 250 * time.Millisecond}
	for {
		connection, err := dialer.DialContext(ctx, "tcp", address)
		if err == nil {
			connection.Close()
			return ctx.Err()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func forward(listener net.Listener, network, address, overflow string) {
	streams := make(chan struct{}, 8)
	for {
		incoming, err := listener.Accept()
		if err != nil {
			return
		}
		select {
		case streams <- struct{}{}:
		default:
			if err := os.WriteFile(overflow, nil, 0600); err != nil {
				log.Fatal(err)
			}
			_ = incoming.Close()
			continue
		}
		go func(incoming net.Conn) {
			defer func() { <-streams }()
			defer incoming.Close()
			outgoing, err := net.DialTimeout(network, address, time.Second)
			if err != nil {
				return
			}
			defer outgoing.Close()
			done := make(chan struct{})
			go func() {
				defer close(done)
				transfer(outgoing, incoming)
			}()
			transfer(incoming, outgoing)
			<-done
		}(incoming)
	}
}

func transfer(destination, source net.Conn) {
	_, _ = io.Copy(destination, source)
	if connection, ok := destination.(interface{ CloseWrite() error }); ok {
		_ = connection.CloseWrite()
	}
}
