// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build linux

// Command aptrelay runs inside the amd64 guest and forwards archive requests
// over the guest's dedicated console channel.
package main

import (
	"bufio"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"sync"
	"time"
)

func main() {
	channel, err := os.OpenFile("/dev/assistant-archive", os.O_RDWR, 0)
	if err != nil {
		log.Fatal(err)
	}
	reader := bufio.NewReader(channel)
	listener, err := net.Listen("tcp4", "127.0.0.1:18443")
	if err != nil {
		log.Fatal(err)
	}
	var exchange sync.Mutex
	server := &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		MaxHeaderBytes:    16 << 10,
		Handler: http.HandlerFunc(func(output http.ResponseWriter, request *http.Request) {
			if request.Method != http.MethodGet && request.Method != http.MethodHead {
				http.Error(output, "Debian archive requests only", http.StatusForbidden)
				return
			}
			exchange.Lock()
			defer exchange.Unlock()
			clean := request.Clone(request.Context())
			clean.Header.Del("Connection")
			clean.Header.Del("Proxy-Connection")
			clean.Close = false
			if err := clean.Write(channel); err != nil {
				http.Error(output, "archive channel closed", http.StatusBadGateway)
				return
			}
			response, err := http.ReadResponse(reader, clean)
			if err != nil {
				http.Error(output, "archive channel closed", http.StatusBadGateway)
				return
			}
			defer func() { _ = response.Body.Close() }()
			for key, values := range response.Header {
				for _, value := range values {
					output.Header().Add(key, value)
				}
			}
			output.WriteHeader(response.StatusCode)
			if _, err := io.Copy(output, response.Body); err != nil {
				_, _ = io.Copy(io.Discard, response.Body)
			}
		}),
	}
	if err := os.WriteFile("/run/assistant-sandbox/apt-ready", nil, 0o600); err != nil {
		log.Fatal(err)
	}
	log.Fatal(server.Serve(listener))
}
