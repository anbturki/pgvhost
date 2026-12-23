package router

import (
	"context"
	"errors"
	"net"
	"time"
)

func (s *Server) serveConn(ctx context.Context, conn net.Conn) {
	stopClosing := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopClosing()
	defer func() { _ = conn.Close() }()
	state := s.state.Load()
	deadline := time.Now().Add(state.HandshakeTimeout)
	if conn.SetDeadline(deadline) != nil {
		return
	}
	handshakeCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()

	client, err := negotiate(conn, state.TLS)
	defer func() { _ = client.conn.Close() }()
	switch {
	case errors.Is(err, errNotEncrypted):
		s.refuse(client.conn, client.serverName, RefusalTLSRequired)
		return
	case errors.Is(err, errProtocol), errors.Is(err, ErrStartupLength):
		s.refuse(client.conn, client.serverName, RefusalProtocol)
		return
	case err != nil:
		s.log.Debug("client left before its startup message", "err", err)
		return
	case client.packet.Code == CancelRequest:
		if isCancelKey(client.packet.Body) {
			s.forwardCancel(handshakeCtx, client.packet.Body)
		}
		return
	}
	startup, err := parseStartupBody(client.packet)
	if err != nil {
		s.refuse(client.conn, client.serverName, RefusalProtocol)
		return
	}
	route, refusal := state.Routes.resolve(client.serverName, startup)
	if refusal != nil {
		s.refuse(client.conn, client.serverName, refusal)
		return
	}
	if refusal := s.beginSession(route, state.MaxSessions); refusal != nil {
		s.refuse(client.conn, client.serverName, refusal)
		return
	}
	defer s.endSession(route)
	s.observer.SessionOpened(route.Name)
	defer s.observer.SessionClosed(route.Name)
	s.forward(handshakeCtx, client, route, rewriteForUpstream(startup, route.Upstream.Database))
}

// forward joins the client to its database. Nothing after the startup message is under the
// handshake deadline: the database has its own authentication_timeout.
func (s *Server) forward(ctx context.Context, client negotiated, route Route, startup StartupMessage) {
	began := time.Now()
	upstream, err := s.dialer.dial(ctx, route.Upstream)
	if err != nil {
		s.log.Warn("database unreachable", "route", route.Name, "err", err)
		s.refuseUnreachable(client)
		return
	}
	defer func() { _ = upstream.Close() }()
	s.observer.UpstreamConnected(route.Name, time.Since(began))
	stopClosing := context.AfterFunc(ctx, func() { _ = upstream.Close() })
	if _, err := upstream.Write(startup.Encode()); err != nil {
		s.log.Warn("database closed before the startup message", "route", route.Name, "err", err)
		s.refuseUnreachable(client)
		return
	}
	if !stopClosing() || client.conn.SetDeadline(time.Time{}) != nil {
		return
	}
	log := s.log.With("route", route.Name, "client", client.conn.RemoteAddr().String(), "router", upstream.LocalAddr().String())
	log.Info("session opened")
	defer func() { log.Info("session closed", "seconds", time.Since(began).Seconds()) }()
	s.relay(session{client: client.conn, upstream: upstream, target: route.Upstream, keepsBinding: client.sharesCertificate(upstream)})
}

// refusalTime is for the refusal of a client whose handshake time the database used up.
const refusalTime = time.Second

func (s *Server) refuseUnreachable(client negotiated) {
	_ = client.conn.SetDeadline(time.Now().Add(refusalTime))
	s.refuse(client.conn, client.serverName, RefusalDatabaseUnreachable)
}
