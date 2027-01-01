// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package httpserver_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/lxzan/gws"
	"github.com/petenewcomb/streampool"
	"github.com/petenewcomb/streampool/examples/httpserver"
)

const plainText = "text/plain"

// startServer serves srv on a local port. stop ends it and returns what Serve
// returned, except for a cancellation.
func startServer(t *testing.T, srv *httpserver.Server) (addr string, stop func() error) {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ctx, ln, serverTLS(t)) }()
	return ln.Addr().String(), func() error {
		cancel()
		select {
		case err := <-served:
			if errors.Is(err, context.Canceled) {
				return nil
			}
			return err
		case <-time.After(10 * time.Second):
			return errors.New("Serve did not return")
		}
	}
}

// TestWSDisconnectWhileOrderedMessageRuns ends a connection while an ordered
// message of it is still in the app, which then submits its reply.
func TestWSDisconnectWhileOrderedMessageRuns(t *testing.T) {
	running := make(chan struct{})
	release := make(chan struct{})
	app := func(_ context.Context, op gws.Opcode, payload []byte) ([]byte, gws.Opcode, bool) {
		if string(payload) == "o-slow" {
			close(running)
			<-release
		}
		return append([]byte(nil), payload...), op, true
	}
	addr, stop := startServer(t, httpserver.New(nil, app, nil,
		httpserver.WithOrderedWS(func(_ gws.Opcode, p []byte) bool { return len(p) > 0 && p[0] == 'o' })))

	client := dialWS(t, addr, make(chan string, 1))
	if err := client.WriteString("o-slow"); err != nil {
		t.Fatal(err)
	}
	<-running
	_ = client.NetConn().Close()
	time.Sleep(100 * time.Millisecond) // let the server's read loop end
	close(release)
	time.Sleep(100 * time.Millisecond)

	// The server still serves other connections.
	got := make(chan string, 1)
	other := dialWS(t, addr, got)
	if err := other.WriteString("o-fast"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-got:
	case <-time.After(3 * time.Second):
		t.Fatal("no reply on a new connection")
	}
	if err := stop(); err != nil {
		t.Fatalf("Serve: %v", err)
	}
}

// TestShutdownLetsRequestFinish stops the server while a request that fans out
// in a scope of its own is running. The request completes.
func TestShutdownLetsRequestFinish(t *testing.T) {
	running := make(chan struct{})
	release := make(chan struct{})
	app := func(ctx context.Context, _ *http.Request) (int, string, []byte) {
		sum := 0
		close(running)
		<-release
		err := streampool.Run(ctx, func(ctx context.Context) error {
			add := streampool.NewSkimmer(streampool.HandlerFunc[int](func(_ context.Context, v int, _ error) error {
				sum += v
				return nil
			}))
			work := streampool.NewLauncher(streampool.HandlerFunc[int](func(ctx context.Context, v int, _ error) error {
				add := add
				return add.Submit(ctx, v)
			}))
			for i := range 10 {
				if err := work.Submit(ctx, i); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return http.StatusInternalServerError, plainText, []byte(err.Error())
		}
		if sum != 45 {
			return http.StatusInternalServerError, plainText, []byte("wrong sum")
		}
		return http.StatusOK, plainText, []byte("ok")
	}
	addr, stop := startServer(t, httpserver.New(app, nil, nil))

	type reply struct {
		status int
		body   string
		err    error
	}
	done := make(chan reply, 1)
	go func() {
		c := &http.Client{Transport: &http.Transport{TLSClientConfig: clientTLS("http/1.1")}}
		resp, err := c.Get("https://" + addr + "/") //nolint:noctx // test
		if err != nil {
			done <- reply{err: err}
			return
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		done <- reply{status: resp.StatusCode, body: string(b)}
	}()
	<-running
	stopped := make(chan error, 1)
	go func() { stopped <- stop() }()
	time.Sleep(100 * time.Millisecond) // let the shutdown start
	close(release)
	if r := <-done; r.err != nil || r.status != http.StatusOK {
		t.Errorf("request during shutdown: %+v", r)
	}
	if err := <-stopped; err != nil {
		t.Fatalf("Serve: %v", err)
	}
}

// TestNoHTTPHandler asks a server without an HTTP handler for a page.
func TestNoHTTPHandler(t *testing.T) {
	addr, stop := startServer(t, httpserver.New(nil, nil, nil))
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: clientTLS("http/1.1")}}
	resp, err := c.Get("https://" + addr + "/") //nolint:noctx // test
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("status %d, want 404", resp.StatusCode)
	}
	if err := stop(); err != nil {
		t.Fatalf("Serve: %v", err)
	}
}

// TestWSReplyIsThePayload answers each message with its own buffer.
func TestWSReplyIsThePayload(t *testing.T) {
	const n = 2000
	app := func(_ context.Context, op gws.Opcode, payload []byte) ([]byte, gws.Opcode, bool) {
		return payload, op, true
	}
	for _, ordered := range []bool{false, true} {
		t.Run(fmt.Sprintf("ordered=%v", ordered), func(t *testing.T) {
			addr, stop := startServer(t, httpserver.New(nil, app, nil,
				httpserver.WithOrderedWS(func(gws.Opcode, []byte) bool { return ordered })))
			got := make(chan string, n)
			client := dialWS(t, addr, got)
			for i := range n {
				if err := client.WriteString(fmt.Sprintf("message %06d", i)); err != nil {
					t.Fatal(err)
				}
			}
			seen := make(map[string]bool, n)
			for i := range n {
				select {
				case s := <-got:
					if ordered && s != fmt.Sprintf("message %06d", i) {
						t.Fatalf("reply %d is %q", i, s)
					}
					if seen[s] {
						t.Fatalf("%q twice", s)
					}
					seen[s] = true
				case <-time.After(10 * time.Second):
					t.Fatalf("%d of %d replies", i, n)
				}
			}
			if err := stop(); err != nil {
				t.Fatalf("Serve: %v", err)
			}
		})
	}
}

// TestWSOrderedEmptyReply sends a nil reply, and then none, in order.
func TestWSOrderedEmptyReply(t *testing.T) {
	app := func(_ context.Context, op gws.Opcode, payload []byte) ([]byte, gws.Opcode, bool) {
		switch string(payload) {
		case "nil":
			return nil, op, true
		case "none":
			return nil, op, false
		}
		return []byte("end"), op, true
	}
	addr, stop := startServer(t, httpserver.New(nil, app, nil,
		httpserver.WithOrderedWS(func(gws.Opcode, []byte) bool { return true })))
	got := make(chan string, 3)
	client := dialWS(t, addr, got)
	for _, m := range []string{"nil", "none", "last"} {
		if err := client.WriteString(m); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []string{"", "end"} {
		select {
		case s := <-got:
			if s != want {
				t.Fatalf("got %q, want %q", s, want)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("no reply, want %q", want)
		}
	}
	if err := stop(); err != nil {
		t.Fatalf("Serve: %v", err)
	}
}

func dialWS(t *testing.T, addr string, got chan string) *gws.Conn {
	t.Helper()
	client, resp, err := gws.NewClient(&wsClient{got: got}, &gws.ClientOption{
		Addr:      "wss://" + addr + "/ws",
		TlsConfig: clientTLS(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	go client.ReadLoop()
	return client
}
