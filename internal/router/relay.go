package router

import (
	"bufio"
	"encoding/binary"
	"io"
	"net"
	"sync"
	"time"
)

// A backend message is a type byte, then a length counting itself (protocol-message-formats, PG 18).
const (
	messageTypeBytes    = 1
	messageLengthBytes  = 4
	messageHeaderBytes  = messageTypeBytes + messageLengthBytes
	backendKeyData      = 'K'
	readyForQuery       = 'Z'
	maxBackendKeyLength = processIDBytes + maxCancelKeyLength
)

// upstreamCloseTimeout bounds the wait for the database to close once its client has.
const upstreamCloseTimeout = 5 * time.Second

// session is one client joined to its database.
type session struct {
	client       net.Conn
	upstream     net.Conn
	target       Upstream
	keepsBinding bool
}

// relay copies both ways until either side ends. From the database it reads message by message
// until the first ReadyForQuery, to swap the cancel key, then copies bytes as they come. Each
// goroutine recovers its own panic.
func (s *Server) relay(session session) {
	var closeBoth sync.Once
	stop := func() {
		closeBoth.Do(func() {
			_ = session.client.Close()
			_ = session.upstream.Close()
		})
	}
	var done sync.WaitGroup
	done.Go(func() {
		defer s.recoverConn(session.client)
		if _, err := io.Copy(session.upstream, session.client); err != nil {
			stop()
			return
		}
		// The side that closes first keeps the port in TIME_WAIT (RFC 9293 section 3.6), so the
		// database is left to close, as it does on a client's Terminate.
		closeBy := time.Now().Add(upstreamCloseTimeout)
		if session.upstream.SetReadDeadline(closeBy) != nil || session.client.SetWriteDeadline(closeBy) != nil {
			stop()
		}
	})
	done.Go(func() {
		defer s.recoverConn(session.client)
		defer stop()
		release := func() {}
		defer func() { release() }()
		fromUpstream := bufio.NewReader(session.upstream)
		if err := s.relayStartup(session, fromUpstream, &release); err != nil {
			s.log.Debug("session ended before it was ready", "err", err)
			return
		}
		_, _ = io.Copy(session.client, fromUpstream)
	})
	done.Wait()
}

// relayStartup sends what it holds whenever it would wait for the database.
func (s *Server) relayStartup(session session, upstream *bufio.Reader, release *func()) error {
	client := bufio.NewWriter(session.client)
	defer func() { _ = client.Flush() }()
	keyRelayed := false
	for {
		if upstream.Buffered() < messageHeaderBytes {
			if err := client.Flush(); err != nil {
				return err
			}
		}
		header := make([]byte, messageHeaderBytes)
		if _, err := io.ReadFull(upstream, header); err != nil {
			return err
		}
		length := binary.BigEndian.Uint32(header[messageTypeBytes:])
		if length < messageLengthBytes {
			return errProtocol
		}
		bodyLength := int64(length - messageLengthBytes)
		var err error
		switch {
		case header[0] == backendKeyData && keyRelayed:
			return errProtocol
		case header[0] == backendKeyData:
			keyRelayed = true
			err = s.relayBackendKey(client, upstream, session.target, bodyLength, release)
		case header[0] == authenticationRequest && !session.keepsBinding:
			err = relayAuthenticationRequest(client, upstream, header, bodyLength)
		default:
			err = copyMessage(client, upstream, header, bodyLength)
		}
		if err != nil {
			return err
		}
		if header[0] == readyForQuery {
			return client.Flush()
		}
	}
}

func copyMessage(client io.Writer, upstream io.Reader, start []byte, rest int64) error {
	if _, err := client.Write(start); err != nil {
		return err
	}
	_, err := io.CopyN(client, upstream, rest)
	return err
}

func (s *Server) relayBackendKey(client io.Writer, upstream io.Reader, target Upstream, bodyLength int64, release *func()) error {
	if bodyLength > maxBackendKeyLength {
		return errProtocol
	}
	upstreamKey := make([]byte, bodyLength)
	if _, err := io.ReadFull(upstream, upstreamKey); err != nil {
		return err
	}
	if !isCancelKey(upstreamKey) {
		return errProtocol
	}
	key, forget := s.cancelKeys.issue(target, upstreamKey)
	*release = forget
	message := binary.BigEndian.AppendUint32([]byte{backendKeyData}, uint32(messageLengthBytes+len(key)))
	_, err := client.Write(append(message, key...))
	return err
}
