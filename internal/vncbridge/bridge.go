// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package vncbridge carries RFB bytes over browser WebSockets.
package vncbridge

import (
	"io"
	"net/http"

	"github.com/coder/websocket"
)

func Serve(writer http.ResponseWriter, request *http.Request, remote io.ReadWriteCloser) {
	defer func() { _ = remote.Close() }()
	web, err := websocket.Accept(writer, request, &websocket.AcceptOptions{Subprotocols: []string{"binary"}})
	if err != nil {
		return
	}
	stream := websocket.NetConn(request.Context(), web, websocket.MessageBinary)
	web.SetReadLimit(1 << 20)
	defer func() { _ = stream.Close() }()
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(remote, stream)
		close(done)
		_ = remote.Close()
	}()
	_, _ = io.Copy(stream, remote)
	_ = web.CloseNow()
	<-done
}
