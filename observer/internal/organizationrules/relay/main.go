// The relay runs in its own container with no external network. The
// application shares its loopback interface, and only the relay sees the
// Unix socket directory that connects it to the verifier.
package main

import (
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"time"
)

func main() {
	if len(os.Args) != 4 {
		log.Fatal("expected the socket directory, application address, and OTLP address")
	}
	sockets, application, otlp := os.Args[1], os.Args[2], os.Args[3]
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
	for {
		connection, err := net.DialTimeout("tcp", application, 250*time.Millisecond)
		if err == nil {
			connection.Close()
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	requests, err := net.Listen("unix", filepath.Join(sockets, "app.sock"))
	if err != nil {
		log.Fatal(err)
	}
	defer requests.Close()
	forward(requests, "tcp", application, overflow)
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
