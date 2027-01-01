// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

// Package httpserver is an example of the net/http-unified edge: one standard
// http.Server serves HTTP/1.1, HTTP/2 (automatic ALPN), WebSocket (gws), and
// gRPC — on a single TLS listener, all able to fan work out to streampool,
// with one front-end and standard request contexts.
package httpserver

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/lxzan/gws"
	"github.com/petenewcomb/streampool"
	"github.com/petenewcomb/streampool/streamhttp"
	"google.golang.org/grpc"
)

const readHeaderTimeout = 10 * time.Second

// maxWait is how long a request waits before it is turned down with a 503.
const maxWait = time.Second

// closeInternalError is the WebSocket close code 1011 (RFC 6455, 7.4.1).
const closeInternalError = 1011

// HTTPApp handles a plain (non-WS, non-gRPC) request. It runs on net/http's
// per-request goroutine — for both H/1 and H/2 — with the top-level ctx of the
// request's own scope.
type HTTPApp func(ctx context.Context, r *http.Request) (status int, contentType string, body []byte)

// WSApp processes one WebSocket message and optionally returns a reply. payload
// is valid until the reply is written, or until WSApp returns if there is none,
// so the reply can be payload or a part of it.
type WSApp func(ctx context.Context, op gws.Opcode, payload []byte) (reply []byte, replyOp gws.Opcode, send bool)

// Option configures a Server.
type Option func(*Server)

// WithOrderedWS enables ordered replies for the SUBSET of WebSocket messages for
// which ordered reports true (inspected on arrival, which is serial per conn).
// Those messages' replies are delivered in arrival order via a per-connection
// [streampool.Resequencer]; every other message's reply is written as soon as it
// finishes. Ordered and unordered replies thus coexist on one socket — and only
// the ordered subset consumes sequence numbers, so the resequencer always sees a
// gap-free run.
func WithOrderedWS(ordered func(op gws.Opcode, payload []byte) bool) Option {
	return func(s *Server) { s.orderedFn = ordered }
}

// Server is the unified front-end. gRPC dispatch is by content-type on the H/2
// path; WebSocket is the WSPath route; everything else is the HTTPApp.
type Server struct {
	httpApp   HTTPApp
	wsApp     WSApp
	wsPath    string
	orderedFn func(op gws.Opcode, payload []byte) bool

	plain http.Handler // of httpApp
	grpc  http.Handler // of grpcSrv

	up      *gws.Upgrader
	process streampool.Launcher[wsInbound]
	serveWS streampool.Launcher[*gws.Conn]

	// serveCtx is the ctx of the task that runs the HTTP server. The upgrade
	// handler submits connection tasks with it.
	serveCtx context.Context //nolint:containedctx // valid while the HTTP server runs
}

// wsStateKey names the connection's state in the gws session.
const wsStateKey = "httpserver.ws.state"

type wsReply struct {
	op      gws.Opcode
	payload []byte
	send    bool // or there is no reply, only its place in the order
	msg     *gws.Message
}

// write sends r, if there is a reply, and then closes the message, whose buffer
// can be the reply's.
func (r wsReply) write(conn *gws.Conn) {
	if !r.send {
		_ = r.msg.Close()
		return
	}
	conn.WriteAsync(r.op, r.payload, func(error) { _ = r.msg.Close() })
}

// wsConnState is a connection's state, made by its task.
type wsConnState struct {
	ctx     context.Context                //nolint:containedctx // the top-level ctx of the connection's scope
	process streampool.Launcher[wsInbound] // bound to the connection's wave
	ordered bool                           // reseq is in use
	seq     uint64                         // next sequence number; assigned in OnMessage (serial per conn)
	reseq   streampool.Resequencer[wsReply]
}

type wsInbound struct {
	conn *gws.Conn
	msg  *gws.Message
	cs   *wsConnState // non-nil in ordered mode
	seq  uint64
}

// New builds a unified Server. Each of httpApp, wsApp and grpcSrv may be nil to
// disable that protocol. Without httpApp, a plain request gets a 404.
func New(httpApp HTTPApp, wsApp WSApp, grpcSrv *grpc.Server, opts ...Option) *Server {
	s := &Server{httpApp: httpApp, wsApp: wsApp, wsPath: "/ws"}
	for _, opt := range opts {
		opt(s)
	}
	s.process = streampool.NewLauncher[wsInbound](
		streampool.HandlerFunc[wsInbound](func(ctx context.Context, in wsInbound, _ error) error {
			payload, op, send := s.wsApp(ctx, in.msg.Opcode, in.msg.Bytes())
			r := wsReply{op: op, payload: payload, send: send, msg: in.msg}
			if in.cs != nil {
				// Ordered: every sequence must reach the resequencer (a gap
				// stalls it), so submit even when there is no reply.
				return in.cs.reseq.Submit(ctx, in.seq, r)
			}
			r.write(in.conn) // unordered: write as finished
			return nil
		}),
	)
	s.plain = http.NotFoundHandler()
	if httpApp != nil {
		s.plain = streamhttp.Handler(http.HandlerFunc(s.servePlain), maxWait)
	}
	if grpcSrv != nil {
		s.grpc = streamhttp.Handler(grpcSrv, maxWait)
	}
	s.serveWS = streampool.NewLauncher[*gws.Conn](streampool.HandlerFunc[*gws.Conn](s.runWS))
	s.up = gws.NewUpgrader(&wsEvents{s: s}, &gws.ServerOption{})
	return s
}

// Handler returns the single http.Handler that multiplexes all protocols.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// gRPC rides the same H/2 listener, distinguished by content-type.
		if s.grpc != nil && r.ProtoMajor == 2 &&
			strings.HasPrefix(r.Header.Get("Content-Type"), "application/grpc") {
			s.grpc.ServeHTTP(w, r)
			return
		}
		// WebSocket upgrade — rides the H/1 path, hijacks the (already-TLS) conn.
		if s.wsApp != nil && r.URL.Path == s.wsPath {
			conn, err := s.up.Upgrade(w, r)
			if err != nil {
				return
			}
			// Started with the serve task's ctx, not r.Context(): net/http
			// cancels that when this handler returns, and the connection
			// lasts longer. The serve task waits for this handler (Shutdown).
			//nolint:contextcheck // the serve task's ctx, on purpose (above)
			if err := s.serveWS.Submit(s.serveCtx, conn); err != nil {
				_ = conn.NetConn().Close()
			}
			return
		}
		s.plain.ServeHTTP(w, r)
	})
}

// servePlain answers a plain HTTP request, H/1 or H/2 transparently.
func (s *Server) servePlain(w http.ResponseWriter, r *http.Request) {
	status, ct, body := s.httpApp(r.Context(), r)
	if ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// runWS is the task of one WebSocket connection. The connection has a scope of
// its own, whose top level is the read loop: OnMessage launches a task for each
// message, and the scope's drain waits for them after the loop ends. The
// connection closes when ctx ends, which ends the loop.
func (s *Server) runWS(ctx context.Context, conn *gws.Conn, _ error) error {
	stop := context.AfterFunc(ctx, func() { _ = conn.NetConn().Close() })
	defer stop()
	return streampool.Run(ctx, func(ctx context.Context) error {
		// Messages and ordered replies share a wave, so the wave stays open
		// to a reply while its message is in flight.
		w := streampool.NewWave(ctx)
		cs := &wsConnState{ctx: ctx, process: s.process.In(w)}
		if s.orderedFn != nil {
			cs.ordered = true
			cs.reseq = streampool.NewFnResequencer[wsReply](0,
				func(_ context.Context, _ streampool.Position, r wsReply, _ error) error {
					r.write(conn) // delivered in sequence order
					return nil
				}).In(w)
		}
		conn.Session().Store(wsStateKey, cs)
		conn.ReadLoop()
		return nil
	})
}

// Serve runs the unified server on ln with TLS until ctx ends, inside a
// streampool scope. tlsCfg's Certificates must be set; net/http serves
// HTTP/1.1 and HTTP/2 by ALPN automatically. When ctx ends, Serve shuts
// the HTTP server down (waiting for its handlers), closes every WebSocket
// connection, and returns once all their work is done.
//
// The HTTP server runs as a task of the scope, and Serve's goroutine is the
// scope's only pump.
func (s *Server) Serve(ctx context.Context, ln net.Listener, tlsCfg *tls.Config) error {
	defer func() { _ = ln.Close() }() // the task may never start
	return streampool.Run(ctx, func(ctx context.Context) error {
		serve := streampool.NewLauncher[net.Listener](streampool.HandlerFunc[net.Listener](
			func(ctx context.Context, ln net.Listener, _ error) error {
				return s.serveHTTP(ctx, ln, tlsCfg)
			}))
		return serve.Submit(ctx, ln)
	})
}

// serveHTTP is the task that runs the HTTP server until ctx ends.
func (s *Server) serveHTTP(ctx context.Context, ln net.Listener, tlsCfg *tls.Config) error {
	s.serveCtx = ctx
	srv := &http.Server{
		Handler:           s.Handler(),
		TLSConfig:         tlsCfg,
		ReadHeaderTimeout: readHeaderTimeout, // Slowloris guard
		// A request's submits are those of this task. It is not cancelled
		// with ctx, since Shutdown lets a running request finish.
		BaseContext: func(net.Listener) context.Context { return context.WithoutCancel(ctx) },
	}
	// Shutdown runs after ctx has ended and must wait for every handler, so
	// it takes a ctx with no deadline.
	shutDown := make(chan error, 1)
	//nolint:contextcheck // Shutdown's ctx is unbounded on purpose (above)
	stop := context.AfterFunc(ctx, func() { shutDown <- srv.Shutdown(context.Background()) })
	err := srv.ServeTLS(ln, "", "")
	// The HTTP handlers use this task's ctx, so they end before it does.
	var shutErr error
	if stop() {
		shutErr = srv.Shutdown(context.Background()) //nolint:contextcheck // unbounded on purpose (above)
	} else {
		shutErr = <-shutDown
	}
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	return errors.Join(err, shutErr)
}

// wsEvents implements only OnMessage; the embedded BuiltinEventHandler supplies
// the rest.
type wsEvents struct {
	gws.BuiltinEventHandler
	s *Server
}

// OnMessage transfers gws's pooled message to streampool without copying; the
// worker Closes it after processing. In ordered mode it tags the message with a
// per-connection sequence number here, where delivery is serial.
func (e *wsEvents) OnMessage(conn *gws.Conn, msg *gws.Message) {
	v, ok := conn.Session().Load(wsStateKey)
	if !ok {
		_ = msg.Close()
		return
	}
	cs := v.(*wsConnState)
	in := wsInbound{conn: conn, msg: msg}
	// Classify on arrival (serial per conn): only ordered messages take a
	// sequence number, so the resequencer sees a gap-free run.
	if cs.ordered && e.s.orderedFn(msg.Opcode, msg.Bytes()) {
		in.cs = cs
		in.seq = cs.seq
		cs.seq++
	}
	if err := cs.process.Submit(cs.ctx, in); err != nil {
		// The message is lost, and with it a place in the order.
		_ = msg.Close()
		_ = conn.WriteClose(closeInternalError, nil)
	}
}
