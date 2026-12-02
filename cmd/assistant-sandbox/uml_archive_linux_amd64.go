package main

import (
	"bufio"
	"context"
	"io"
	"math"
	"net/http"
	"os"
	"path"
	"strings"
)

func startUMLArchive(ctx context.Context) (*os.File, func(), error) {
	host, guest, err := umlSocketpair("assistant-archive")
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		defer func() { _ = host.Close() }()
		serveUMLArchive(ctx, host)
	}()
	return guest, func() {
		cancel()
		_ = host.Close()
		_ = guest.Close()
	}, nil
}

func serveUMLArchive(ctx context.Context, socket *os.File) {
	limit := &io.LimitedReader{R: socket}
	reader := bufio.NewReader(limit)
	for {
		limit.N = 16 << 10
		request, err := http.ReadRequest(reader)
		if err != nil {
			return
		}
		if !debianArchiveAllowed(request) || len(request.TransferEncoding) != 0 {
			return
		}
		limit.N = math.MaxInt64
		upstream := request.WithContext(ctx)
		upstream.RequestURI = ""
		upstream.URL.Scheme = "https"
		upstream.URL.Host = "deb.debian.org"
		upstream.Host = "deb.debian.org"
		upstream.Header.Del("Authorization")
		upstream.Header.Del("Cookie")
		upstream.Header.Del("Connection")
		response, err := http.DefaultTransport.RoundTrip(upstream)
		if err != nil {
			const message = "Debian archive unavailable\n"
			response = &http.Response{
				StatusCode: http.StatusBadGateway, ProtoMajor: 1, ProtoMinor: 1,
				Body: io.NopCloser(strings.NewReader(message)), ContentLength: int64(len(message)),
			}
		}
		response.Close = false
		err = response.Write(socket)
		_ = response.Body.Close()
		if err != nil {
			return
		}
	}
}

func debianArchiveAllowed(request *http.Request) bool {
	access := request.URL.Path
	return (request.Method == http.MethodGet || request.Method == http.MethodHead) &&
		(strings.HasPrefix(access, "/debian/") || strings.HasPrefix(access, "/debian-security/")) &&
		path.Clean(access) == access && request.URL.RawQuery == "" && request.ContentLength == 0
}
