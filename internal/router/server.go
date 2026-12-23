// Package router puts one address in front of many Postgres databases: it ends a client's TLS,
// picks the database from the TLS server name or the route option, and streams the session.
package router

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"
)

// State is what a reload replaces, as one. A session keeps what it began with.
type State struct {
	TLS    *tls.Config
	Routes *Table
	// HandshakeTimeout bounds everything until the database has the client's startup message.
	HandshakeTimeout time.Duration
	// MaxSessions is how many sessions may be open at once, over all routes.
	MaxSessions int
}

// Server accepts Postgres clients and forwards each to its route's database.
type Server struct {
	state      atomic.Pointer[State]
	dialer     *upstreamDialer
	cancelKeys *cancelKeys
	log        *slog.Logger
	observer   Observer

	mu            sync.Mutex
	draining      bool
	sessions      int
	routeSessions map[string]int
	empty         chan struct{}
}

// spareConnections may be open beyond the sessions, so that a cancel request still gets in when
// every session is taken.
const spareConnections = 100

const (
	acceptRetryFirst = 5 * time.Millisecond
	acceptRetryLimit = time.Second
)

func NewServer(state State, log *slog.Logger, observer Observer) *Server {
	server := &Server{dialer: &upstreamDialer{}, cancelKeys: newCancelKeys(), log: log, observer: observer, routeSessions: map[string]int{}, empty: make(chan struct{})}
	server.Update(state)
	return server
}

// Update serves new connections with state; sessions already open are not touched.
func (s *Server) Update(state State) {
	s.state.Store(&state)
}

// Serve accepts clients until ctx ends, then closes the listener and every connection.
func (s *Server) Serve(ctx context.Context, listener net.Listener) error {
	stopClosing := context.AfterFunc(ctx, func() { _ = listener.Close() })
	defer stopClosing()
	var connections sync.WaitGroup
	defer connections.Wait()
	var open atomic.Int64
	isFull := false
	retry := acceptRetryFirst
	for {
		conn, err := listener.Accept()
		if ctx.Err() != nil {
			if conn != nil {
				_ = conn.Close()
			}
			return nil
		}
		if errors.Is(err, net.ErrClosed) {
			return err
		}
		if err != nil {
			s.log.Warn("accept failed", "err", err, "retry_in", retry.String())
			sleepContext(ctx, retry)
			retry = min(2*retry, acceptRetryLimit)
			continue
		}
		retry = acceptRetryFirst
		limit := s.state.Load().MaxSessions + spareConnections
		wasFull := isFull
		isFull = open.Load() >= int64(limit)
		if isFull {
			_ = conn.Close()
			s.observer.TurnedAway()
			if !wasFull {
				s.log.Warn("too many connections, closing new ones", "limit", limit)
			}
			continue
		}
		s.observer.Accepted()
		open.Add(1)
		connections.Go(func() {
			defer open.Add(-1)
			defer s.recoverConn(conn)
			s.serveConn(ctx, conn)
		})
	}
}

// Drain refuses new sessions, still takes cancel requests, and waits until every session has
// ended or ctx has. It answers how many are left.
func (s *Server) Drain(ctx context.Context) int {
	s.mu.Lock()
	if !s.draining {
		s.draining = true
		if s.sessions == 0 {
			close(s.empty)
		}
	}
	s.mu.Unlock()
	select {
	case <-s.empty:
	case <-ctx.Done():
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions
}

func (s *Server) Draining() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.draining
}

func (s *Server) beginSession(route Route, maxSessions int) *Refusal {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.draining {
		return RefusalStopping
	}
	if s.sessions >= maxSessions {
		return RefusalRouterFull
	}
	if route.MaxSessions > 0 && s.routeSessions[route.Name] >= route.MaxSessions {
		return RefusalRouteFull
	}
	s.sessions++
	s.routeSessions[route.Name]++
	return nil
}

func (s *Server) endSession(route Route) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions--
	s.routeSessions[route.Name]--
	if s.routeSessions[route.Name] == 0 {
		delete(s.routeSessions, route.Name)
	}
	if s.draining && s.sessions == 0 {
		close(s.empty)
	}
}

// recoverConn logs a panic's type and stack, never its value, which may hold a client's bytes.
func (s *Server) recoverConn(conn net.Conn) {
	recovered := recover()
	if recovered == nil {
		return
	}
	_ = conn.Close()
	s.log.Error("connection failed", "panic_type", fmt.Sprintf("%T", recovered), "stack", string(debug.Stack()))
}

func sleepContext(ctx context.Context, wait time.Duration) bool {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}
