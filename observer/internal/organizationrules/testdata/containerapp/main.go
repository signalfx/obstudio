package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"time"
)

func main() {
	if len(os.Args) != 2 || os.Args[1] != "declared argument" {
		panic("lost application arguments")
	}
	for _, key := range []string{"RULES_READ_TOKEN", "CI_JOB_TOKEN", "OPENAI_API_KEY", "ANTHROPIC_API_KEY", "OBSTUDIO_CONFLUENCE_TOKEN", "ATLASSIAN_CLIENT_SECRET"} {
		if os.Getenv(key) != "" {
			panic("runner credential reached application")
		}
	}
	if _, err := os.Stat(".git"); err == nil {
		panic("repository metadata reached application")
	}
	if _, err := os.Stat("/var/run/docker.sock"); err == nil {
		panic("Docker socket reached application")
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		panic(err)
	}
	for _, device := range interfaces {
		if device.Flags&net.FlagUp != 0 && device.Flags&net.FlagLoopback == 0 {
			panic("a non-loopback interface is active in the application")
		}
	}
	data, err := os.ReadFile("asset.txt")
	if err != nil || string(data) != "declared resource" {
		panic("lost application resource")
	}
	done := make(chan struct{})
	payloads := make(chan []byte, 1)
	server := &http.Server{Addr: "127.0.0.1:" + os.Getenv("PORT")}
	mux := http.NewServeMux()
	server.Handler = mux
	mux.HandleFunc("/orders", func(w http.ResponseWriter, r *http.Request) {
		if os.Getenv("HANG_REQUEST") == "1" {
			time.Sleep(time.Minute)
		}
		payload, _ := json.Marshal(map[string]any{"resourceMetrics": []any{map[string]any{
			"resource":     map[string]any{"attributes": []any{map[string]any{"key": "service.name", "value": map[string]any{"stringValue": os.Getenv("OTEL_SERVICE_NAME")}}, map[string]any{"key": "team.name", "value": map[string]any{"stringValue": os.Getenv("TEAM_NAME")}}}},
			"scopeMetrics": []any{map[string]any{"metrics": []any{map[string]any{"name": "queue.depth", "unit": "1", "gauge": map[string]any{"dataPoints": []any{map[string]any{"timeUnixNano": fmt.Sprint(time.Now().UnixNano()), "asInt": "0"}}}}}}},
		}}})
		payloads <- payload
		w.WriteHeader(200)
	})
	mux.HandleFunc("/shutdown", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		go func() {
			time.Sleep(20 * time.Millisecond)
			defer close(done)
			response, err := http.Post(os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")+"/v1/metrics", "application/json", bytes.NewReader(<-payloads))
			if err != nil {
				panic(err)
			}
			response.Body.Close()
			if response.StatusCode != 200 {
				panic("export rejected")
			}
			server.Close()
		}()
	})
	if err := server.ListenAndServe(); err != http.ErrServerClosed {
		panic(err)
	}
	<-done
}
