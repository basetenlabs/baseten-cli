package cmd

import (
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// stallFirstListener holds its first connection open without serving it, so
// the client's TLS handshake on it times out, and closes it with itself.
type stallFirstListener struct {
	net.Listener
	stalled chan net.Conn
}

func (l *stallFirstListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		select {
		case l.stalled <- conn:
		default:
			return conn, nil
		}
	}
}

func (l *stallFirstListener) Close() error {
	select {
	case conn := <-l.stalled:
		conn.Close()
	default:
	}
	return l.Listener.Close()
}

func TestConnectRetryTransport(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		body, _ := io.ReadAll(r.Body)
		if string(body) == "fail" {
			w.WriteHeader(http.StatusInternalServerError)
		}
		_, _ = w.Write(body)
	}))
	server.Listener = &stallFirstListener{Listener: server.Listener, stalled: make(chan net.Conn, 1)}
	server.StartTLS()
	defer server.Close()
	client := &http.Client{Transport: connectRetryTransport{base: &http.Transport{
		TLSHandshakeTimeout: 100 * time.Millisecond,
		TLSClientConfig:     &tls.Config{InsecureSkipVerify: true},
	}}}

	// The first connection's handshake times out, so the request, never sent,
	// is sent again with its body.
	resp, err := client.Post(server.URL, "text/plain", strings.NewReader("hello"))
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, "hello", string(body))
	require.Equal(t, int32(1), requests.Load())

	// A request that reached the server is never sent again, whatever its
	// response.
	resp, err = client.Post(server.URL, "text/plain", strings.NewReader("fail"))
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusInternalServerError, resp.StatusCode)
	require.Equal(t, int32(2), requests.Load())
}
