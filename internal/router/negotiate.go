package router

import (
	"bytes"
	"crypto/tls"
	"errors"
	"io"
	"net"
)

// ALPNProtocol is what a direct TLS client must negotiate (REL_18_0
// src/backend/tcop/backend_startup.c:448-453).
const ALPNProtocol = "postgresql"

// tlsHandshakeRecord is the first byte of a TLS handshake record (RFC 8446 section 5.1). No
// startup packet begins with it, as its length would be out of bounds.
const tlsHandshakeRecord = 0x16

const (
	encryptionAccepted = 'S'
	encryptionDeclined = 'N'
)

var (
	errNotEncrypted = errors.New("client did not encrypt")
	errProtocol     = errors.New("protocol violation")
)

// negotiated is a client past its encryption request, with the first packet it sent after.
type negotiated struct {
	conn        net.Conn
	serverName  string
	certificate []byte
	packet      InitialPacket
}

// clientConn gives back the byte read to tell direct TLS apart, and remembers the certificate
// the handshake presented.
type clientConn struct {
	net.Conn
	pending     []byte
	certificate []byte
}

func (c *clientConn) Read(p []byte) (int, error) {
	if len(c.pending) == 0 {
		return c.Conn.Read(p)
	}
	n := copy(p, c.pending)
	c.pending = c.pending[n:]
	return n, nil
}

// TLSConfig presents the first of the certificates a client supports, else the first of all,
// so a refusal can still be read.
func TLSConfig(certificates []tls.Certificate) *tls.Config {
	return &tls.Config{
		MinVersion:             tls.VersionTLS12,
		NextProtos:             []string{ALPNProtocol},
		SessionTicketsDisabled: true,
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			chosen := &certificates[0]
			for i := range certificates {
				if hello.SupportsCertificate(&certificates[i]) == nil {
					chosen = &certificates[i]
					break
				}
			}
			if client, isClient := hello.Conn.(*clientConn); isClient {
				client.certificate = chosen.Certificate[0]
			}
			return chosen, nil
		},
	}
}

// negotiate declines GSSAPI encryption, answers an SSLRequest or takes direct TLS, and reads
// the packet after. In the clear only a cancel request is taken, as Postgres does.
func negotiate(raw net.Conn, config *tls.Config) (negotiated, error) {
	conn := &clientConn{Conn: raw}
	var first [1]byte
	if _, err := io.ReadFull(conn, first[:]); err != nil {
		return negotiated{conn: conn}, err
	}
	conn.pending = first[:]
	if first[0] == tlsHandshakeRecord {
		return encrypt(conn, config, true)
	}
	gssDeclined := false
	for {
		packet, err := ReadInitialPacket(conn)
		if err != nil {
			return negotiated{conn: conn}, err
		}
		switch {
		case packet.Code == GSSENCRequest && !gssDeclined && len(packet.Body) == 0:
			gssDeclined = true
			if _, err := conn.Write([]byte{encryptionDeclined}); err != nil {
				return negotiated{conn: conn}, err
			}
		case packet.Code == SSLRequest && len(packet.Body) == 0:
			// Bytes sent before the handshake were never encrypted (CVE-2021-23214). Nothing
			// here buffers them, so they reach the handshake and fail it.
			if _, err := conn.Write([]byte{encryptionAccepted}); err != nil {
				return negotiated{conn: conn}, err
			}
			return encrypt(conn, config, false)
		case packet.Code == CancelRequest:
			return negotiated{conn: conn, packet: packet}, nil
		case isProtocolVersion(packet.Code):
			return negotiated{conn: conn}, errNotEncrypted
		default:
			return negotiated{conn: conn}, errProtocol
		}
	}
}

func encrypt(conn *clientConn, config *tls.Config, isDirect bool) (negotiated, error) {
	encrypted := tls.Server(conn, config)
	if err := encrypted.Handshake(); err != nil {
		return negotiated{conn: conn}, err
	}
	state := encrypted.ConnectionState()
	client := negotiated{conn: encrypted, serverName: state.ServerName, certificate: conn.certificate}
	if isDirect && state.NegotiatedProtocol != ALPNProtocol {
		return client, errProtocol
	}
	packet, err := ReadInitialPacket(encrypted)
	client.packet = packet
	return client, err
}

// sharesCertificate is whether the database presented the very certificate the client saw. Then
// the client's channel binding, a hash of that certificate (RFC 5929 section 4), holds at the
// database too.
func (n negotiated) sharesCertificate(upstream net.Conn) bool {
	encrypted, isEncrypted := upstream.(*tls.Conn)
	if !isEncrypted {
		return false
	}
	presented := encrypted.ConnectionState().PeerCertificates
	return len(presented) > 0 && bytes.Equal(presented[0].Raw, n.certificate)
}
