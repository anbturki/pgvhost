package router

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"io"
	"sync"
)

// Postgres takes a cancel key of 1 to 256 bytes after the process id (REL_18_0
// src/backend/tcop/backend_startup.c:875-898).
const (
	processIDBytes     = 4
	maxCancelKeyLength = 256
	signBit            = 0x80
)

type cancelTarget struct {
	upstream    Upstream
	upstreamKey []byte
}

// cancelKeys hands each session a key of the router's own in place of the database's. A
// cancel names nothing but its key, often in the clear and with no server name, so issuing the
// key is the only way to know which database it is for.
type cancelKeys struct {
	mu      sync.Mutex
	targets map[string]cancelTarget
}

func newCancelKeys() *cancelKeys {
	return &cancelKeys{targets: map[string]cancelTarget{}}
}

// issue gives a random key as long as the database's. The process id in it stays positive, as
// some clients print it.
func (k *cancelKeys) issue(upstream Upstream, upstreamKey []byte) (key []byte, release func()) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for {
		key = make([]byte, len(upstreamKey))
		_, _ = rand.Read(key)
		key[0] &^= signBit
		if _, taken := k.targets[string(key)]; !taken {
			break
		}
	}
	k.targets[string(key)] = cancelTarget{upstream: upstream, upstreamKey: upstreamKey}
	return key, func() {
		k.mu.Lock()
		defer k.mu.Unlock()
		delete(k.targets, string(key))
	}
}

func (k *cancelKeys) targetOf(key []byte) (cancelTarget, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	target, found := k.targets[string(key)]
	return target, found
}

func isCancelKey(key []byte) bool {
	secretLength := len(key) - processIDBytes
	return secretLength >= 1 && secretLength <= maxCancelKeyLength
}

func cancelRequestOf(key []byte) []byte {
	packet := binary.BigEndian.AppendUint32(nil, uint32(lengthBytes+codeBytes+len(key)))
	packet = binary.BigEndian.AppendUint32(packet, uint32(CancelRequest))
	return append(packet, key...)
}

// forwardCancel answers nothing, as Postgres does. It returns once the database has closed the
// connection, so a client that waits for that knows the cancel was handled.
func (s *Server) forwardCancel(ctx context.Context, key []byte) {
	target, found := s.cancelKeys.targetOf(key)
	if !found {
		s.observer.Cancelled(CancelUnknown)
		s.log.Debug("cancel request for no session of this router")
		return
	}
	if err := s.sendCancel(ctx, target); err != nil {
		s.observer.Cancelled(CancelFailed)
		s.log.Warn("cancel request not delivered", "err", err)
		return
	}
	s.observer.Cancelled(CancelForwarded)
}

func (s *Server) sendCancel(ctx context.Context, target cancelTarget) error {
	upstream, err := s.dialer.dial(ctx, target.upstream)
	if err != nil {
		return err
	}
	defer func() { _ = upstream.Close() }()
	stopClosing := context.AfterFunc(ctx, func() { _ = upstream.Close() })
	defer stopClosing()
	if _, err := upstream.Write(cancelRequestOf(target.upstreamKey)); err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, upstream)
	return nil
}
