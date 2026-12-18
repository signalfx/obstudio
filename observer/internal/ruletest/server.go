// Package ruletest provides HTTPS fixtures for remote rule source tests.
package ruletest

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

// NewServer presents the fixture as a remote HTTPS host to rules download code.
// Only the test transport maps the reserved address to the fixture's listener.
func NewServer(t testing.TB, handler http.Handler) *httptest.Server {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	address := server.Listener.Addr().String()
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		server.Close()
		t.Fatal(err)
	}
	server.URL = "https://" + net.JoinHostPort("192.0.2.1", port)
	InstallTransport(t, address, server.Certificate())
	t.Cleanup(server.Close)
	return server
}

// InstallTransport is also used by command tests that start a separate process.
func InstallTransport(t testing.TB, address string, cert *x509.Certificate) {
	t.Helper()
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		t.Fatal(err)
	}
	original := http.DefaultTransport
	transport := original.(*http.Transport).Clone()
	t.Cleanup(func() {
		transport.CloseIdleConnections()
		http.DefaultTransport = original
	})
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	transport.TLSClientConfig = &tls.Config{RootCAs: roots, ServerName: "example.com", MinVersion: tls.VersionTLS12}
	transport.Proxy = nil
	dial := transport.DialContext
	fixture := net.JoinHostPort("192.0.2.1", port)
	transport.DialContext = func(ctx context.Context, network, target string) (net.Conn, error) {
		if target == fixture {
			target = address
		}
		return dial(ctx, network, target)
	}
	http.DefaultTransport = transport
}
