// confluence-oauth runs the confidential part of Confluence Cloud sign-in.
// Place it behind HTTPS and register <public-url>/callback with Atlassian.
package main

import (
	"log"
	"net/http"
	"os"
	"time"

	"github.com/signalfx/obstudio/observer/internal/confluenceauth"
)

func main() {
	// For HTTPS termination, configure the proxy CIDR and overwrite X-Real-IP
	// at the proxy; requests from other addresses cannot choose their identity.
	broker, err := confluenceauth.New(confluenceauth.Config{TrustedProxyCIDR: os.Getenv("CONFLUENCE_OAUTH_TRUSTED_PROXY_CIDR"), ClientID: os.Getenv("ATLASSIAN_CLIENT_ID"), ClientSecret: os.Getenv("ATLASSIAN_CLIENT_SECRET"), CallbackURL: os.Getenv("ATLASSIAN_CALLBACK_URL")})
	if err != nil {
		log.Fatal(err)
	}
	address := os.Getenv("CONFLUENCE_OAUTH_LISTEN")
	if address == "" {
		address = "127.0.0.1:8095"
	}
	server := &http.Server{Addr: address, Handler: broker.Handler(), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 40 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10}
	log.Fatal(server.ListenAndServe())
}
