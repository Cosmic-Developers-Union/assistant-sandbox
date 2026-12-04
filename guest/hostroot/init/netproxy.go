// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build linux && amd64

package main

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func startEgressProxy(socketDirFD int) error {
	reader, writer, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("create egress readiness pipe: %w", err)
	}
	defer func() { _ = reader.Close() }()
	attributes := &syscall.ProcAttr{
		Env:   []string{"GOMAXPROCS=1"},
		Files: []uintptr{0, 1, 2, writer.Fd(), uintptr(socketDirFD)},
		Sys:   &syscall.SysProcAttr{Setpgid: true},
	}
	// This resolves to the executing, trusted init in the caller's procfs.
	_, err = syscall.ForkExec("/proc/self/exe", []string{"assistant-init", "netproxy"}, attributes) //nolint:gosec // re-exec the sealed helper with fixed arguments
	_ = writer.Close()
	if err != nil {
		return fmt.Errorf("start guest egress proxy: %w", err)
	}
	if err := reader.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	result, err := io.ReadAll(io.LimitReader(reader, 4096))
	if err != nil {
		return fmt.Errorf("wait for guest egress proxy: %w", err)
	}
	if string(result) != "READY" {
		return fmt.Errorf("guest egress proxy failed to listen: %q", result)
	}
	return nil
}

func runNetProxy() int {
	const readyFD, socketDirFD = 3, 4
	ready := os.NewFile(readyFD, "egress-ready")
	unix.CloseOnExec(socketDirFD)
	// Prevent the guest from borrowing the broker's explicitly passed host
	// directory descriptor through procfs.
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		_, _ = fmt.Fprint(ready, err)
		_ = ready.Close()
		return 125
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:18080")
	if err != nil {
		_, _ = fmt.Fprint(ready, err)
		_ = ready.Close()
		return 125
	}
	defer func() { _ = listener.Close() }()
	_, err = io.WriteString(ready, "READY")
	_ = ready.Close()
	if err != nil {
		return 125
	}
	for {
		connection, err := listener.Accept()
		if err != nil {
			return 125
		}
		go serveNetProxy(connection, fdPath(socketDirFD)+"/egress.sock")
	}
}

func serveNetProxy(client net.Conn, unixPath string) {
	defer func() { _ = client.Close() }()
	reader := bufio.NewReader(client)
	method, target, protocol, headers, err := readProxyRequest(reader)
	if err != nil {
		writeProxyError(client, "400 Bad Request")
		return
	}
	requestPath := target
	var contentLength int64
	var hasLength bool
	if method != "CONNECT" {
		parsed, err := url.Parse(target)
		if err != nil || parsed.Hostname() == "" || parsed.User != nil || parsed.Scheme != "http" {
			writeProxyError(client, "400 Bad Request")
			return
		}
		port := parsed.Port()
		if port == "" {
			port = "80"
		}
		target = net.JoinHostPort(parsed.Hostname(), port)
		requestPath = parsed.RequestURI()
		for _, header := range headers {
			name, value, ok := strings.Cut(header, ":")
			if !ok {
				writeProxyError(client, "400 Bad Request")
				return
			}
			switch strings.ToLower(strings.TrimSpace(name)) {
			case "transfer-encoding":
				writeProxyError(client, "501 Not Implemented")
				return
			case "content-length":
				length, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
				if hasLength || err != nil || length < 0 {
					writeProxyError(client, "400 Bad Request")
					return
				}
				hasLength, contentLength = true, length
			case "expect":
				writeProxyError(client, "417 Expectation Failed")
				return
			}
		}
	}
	upstream, err := net.Dial("unix", unixPath) //nolint:gosec // unixPath is a fixed helper argument, not guest-controlled
	if err != nil {
		writeProxyError(client, "502 Bad Gateway")
		return
	}
	defer func() { _ = upstream.Close() }()
	if err := writeEgressTarget(upstream, target); err != nil {
		writeProxyError(client, "502 Bad Gateway")
		return
	}
	upstreamReader := bufio.NewReader(upstream)
	status, err := upstreamReader.ReadString('\n')
	if err != nil || strings.TrimSpace(status) != "OK" {
		writeProxyError(client, "502 Bad Gateway")
		return
	}
	if method == "CONNECT" {
		if _, err := io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			return
		}
		relayProxy(client, reader, upstream, upstreamReader)
		return
	}
	if _, err := fmt.Fprintf(upstream, "%s %s %s\r\n", method, requestPath, protocol); err != nil {
		return
	}
	for _, header := range headers {
		name, _, _ := strings.Cut(header, ":")
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "connection", "proxy-connection", "proxy-authorization":
			continue
		}
		if _, err := io.WriteString(upstream, header+"\r\n"); err != nil {
			return
		}
	}
	if _, err := io.WriteString(upstream, "Connection: close\r\n\r\n"); err != nil {
		return
	}
	if contentLength > 0 {
		if _, err := io.CopyN(upstream, reader, contentLength); err != nil {
			return
		}
	}
	_, _ = io.Copy(client, upstreamReader)
}

func readProxyRequest(reader *bufio.Reader) (string, string, string, []string, error) {
	request, err := readProxyLine(reader)
	if err != nil {
		return "", "", "", nil, err
	}
	fields := strings.Fields(request)
	if len(fields) != 3 {
		return "", "", "", nil, errors.New("invalid HTTP request line")
	}
	var headers []string
	total := len(request)
	for {
		line, err := readProxyLine(reader)
		if err != nil {
			return "", "", "", nil, err
		}
		total += len(line)
		if total > 64<<10 {
			return "", "", "", nil, errors.New("proxy request too large")
		}
		if line == "" {
			break
		}
		headers = append(headers, line)
	}
	return fields[0], fields[1], fields[2], headers, nil
}

func readProxyLine(reader *bufio.Reader) (string, error) {
	var line strings.Builder
	for {
		part, err := reader.ReadSlice('\n')
		line.Write(part)
		if line.Len() > 64<<10 {
			return "", errors.New("proxy line too large")
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			return "", err
		}
		return strings.TrimRight(line.String(), "\r\n"), nil
	}
}

func writeEgressTarget(connection net.Conn, target string) error {
	if len(target) == 0 || len(target) > 4096 {
		return errors.New("invalid egress target")
	}
	var length [2]byte
	binary.BigEndian.PutUint16(length[:], uint16(len(target))) //nolint:gosec // length is checked to be at most 4096
	if _, err := connection.Write(length[:]); err != nil {
		return err
	}
	_, err := io.WriteString(connection, target)
	return err
}

func relayProxy(client net.Conn, clientReader io.Reader, upstream net.Conn, upstreamReader io.Reader) {
	finished := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(upstream, clientReader)
		finished <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(client, upstreamReader)
		finished <- struct{}{}
	}()
	<-finished
	_ = client.Close()
	_ = upstream.Close()
	<-finished
}

func writeProxyError(client net.Conn, status string) {
	_, _ = fmt.Fprintf(client, "HTTP/1.1 %s\r\nContent-Length: 0\r\nConnection: close\r\n\r\n", status)
}
