// Package ruletest provides HTTPS fixtures for remote rule source tests.
package ruletest

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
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
	installTransport(t, address, server.Certificate())
	t.Cleanup(server.Close)
	return server
}

const (
	listenerEnv = "OBSTUDIO_TEST_RULES_FIXTURE_LISTENER"
	certEnv     = "OBSTUDIO_TEST_RULES_FIXTURE_CERT"
)

// ServerEnv passes the HTTPS fixture to a child test process.
func ServerEnv(server *httptest.Server) []string {
	return []string{
		listenerEnv + "=" + server.Listener.Addr().String(),
		certEnv + "=" + base64.StdEncoding.EncodeToString(server.Certificate().Raw),
	}
}

// InstallFromEnvironment installs the fixture transport in a child test process.
func InstallFromEnvironment(t testing.TB) {
	t.Helper()
	der, err := base64.StdEncoding.DecodeString(os.Getenv(certEnv))
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	installTransport(t, os.Getenv(listenerEnv), cert)
}

func installTransport(t testing.TB, address string, cert *x509.Certificate) {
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
