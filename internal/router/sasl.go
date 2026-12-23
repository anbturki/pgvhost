package router

import (
	"bytes"
	"encoding/binary"
	"io"
	"slices"
)

// AuthenticationSASL is 'R' with code 10, each method name NUL-terminated, then one NUL
// (protocol-message-formats, PG 18).
const (
	authenticationRequest = 'R'
	authenticationSASL    = 10
	authCodeBytes         = 4
	maxSASLMethodsLength  = 1024
	channelBindingMethod  = "SCRAM-SHA-256-PLUS"
)

// relayAuthenticationRequest passes an authentication request on, without SCRAM-SHA-256-PLUS
// among the methods: the router ends the client's TLS, so the binding would be to the router's
// certificate and the database would refuse it.
func relayAuthenticationRequest(client io.Writer, upstream io.Reader, header []byte, bodyLength int64) error {
	if bodyLength < authCodeBytes {
		return errProtocol
	}
	var code [authCodeBytes]byte
	if _, err := io.ReadFull(upstream, code[:]); err != nil {
		return err
	}
	rest := bodyLength - authCodeBytes
	if binary.BigEndian.Uint32(code[:]) != authenticationSASL {
		return copyMessage(client, upstream, append(header, code[:]...), rest)
	}
	if rest > maxSASLMethodsLength {
		return errProtocol
	}
	list := make([]byte, rest)
	if _, err := io.ReadFull(upstream, list); err != nil {
		return err
	}
	methods, err := withoutChannelBinding(list)
	if err != nil {
		return err
	}
	message := binary.BigEndian.AppendUint32([]byte{authenticationRequest}, uint32(messageLengthBytes+authCodeBytes+len(methods)))
	message = append(message, code[:]...)
	_, err = client.Write(append(message, methods...))
	return err
}

func withoutChannelBinding(list []byte) ([]byte, error) {
	names, isTerminated := bytes.CutSuffix(list, []byte{0, 0})
	if !isTerminated {
		return nil, errProtocol
	}
	kept := slices.DeleteFunc(bytes.Split(names, []byte{0}), func(name []byte) bool {
		return string(name) == channelBindingMethod
	})
	if len(kept) == 0 {
		return nil, errProtocol
	}
	return append(bytes.Join(kept, []byte{0}), 0, 0), nil
}
