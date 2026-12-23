package router

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"io"
	"log/slog"
	"math/big"
	"net"
	"reflect"
	"sync/atomic"
	"testing"
	"time"
)

func packetOf(code RequestCode, pairs ...string) []byte {
	body := binary.BigEndian.AppendUint32(nil, uint32(code))
	for _, field := range pairs {
		body = append(append(body, field...), 0)
	}
	return lengthPrefixed(append(body, 0))
}

func requestOf(code RequestCode, body ...byte) []byte {
	return lengthPrefixed(append(binary.BigEndian.AppendUint32(nil, uint32(code)), body...))
}

func lengthPrefixed(body []byte) []byte {
	return append(binary.BigEndian.AppendUint32(nil, uint32(len(body)+lengthBytes)), body...)
}

func FuzzParseStartupMessage(f *testing.F) {
	f.Add(packetOf(ProtocolVersion30, "user", "app", "database", "postgres"))
	f.Add(packetOf(ProtocolVersion32, "user", "app", "options", `route=abc -c search_path=a\ b`))
	f.Add(packetOf(ProtocolVersion30, "user", "app", "user", "other"))
	f.Add(packetOf(SSLRequest))
	f.Add([]byte{0, 0, 0, 8})
	f.Add([]byte{0xFF, 0xFF, 0xFF, 0xFF, 0, 3, 0, 0})
	f.Fuzz(func(t *testing.T, packet []byte) {
		message, err := ParseStartupMessage(packet)
		if err != nil {
			return
		}
		seen := map[string]bool{}
		for _, parameter := range message.Parameters {
			holdsNUL := bytes.IndexByte([]byte(parameter.Name+parameter.Value), 0) >= 0
			if parameter.Name == "" || holdsNUL || seen[parameter.Name] {
				t.Fatalf("accepted parameter %#v", parameter)
			}
			seen[parameter.Name] = true
		}
		if encoded := message.Encode(); !bytes.Equal(encoded, packet) {
			t.Fatalf("accepted %x but encodes it back as %x", packet, encoded)
		}
		if _, found, err := RouteOptionOf(rewriteForUpstream(message, "")); found || err != nil {
			t.Fatalf("the route option reaches the database: %x", packet)
		}
	})
}

type trickle struct {
	data []byte
	size int
}

func (r *trickle) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := min(len(p), r.size, len(r.data))
	copy(p, r.data[:n])
	r.data = r.data[n:]
	return n, nil
}

// However the bytes arrive, exactly the packet is read: what follows belongs to the TLS
// handshake.
func FuzzReadInitialPacket(f *testing.F) {
	f.Add(packetOf(ProtocolVersion30, "user", "app", "database", "postgres"), uint8(1))
	f.Add(append(packetOf(SSLRequest), 0x16, 3, 1), uint8(3))
	f.Add(binary.BigEndian.AppendUint32(nil, MaxStartupPacketLength+5), uint8(2))
	f.Add([]byte{0, 0, 0, 8, 4, 210, 22, 47, 'x'}, uint8(7))
	f.Fuzz(func(t *testing.T, data []byte, size uint8) {
		whole, wholeErr := ReadInitialPacket(bytes.NewReader(data))
		pieces := &trickle{data: data, size: 1 + int(size)%16}
		inPieces, piecesErr := ReadInitialPacket(pieces)
		if (wholeErr == nil) != (piecesErr == nil) || !reflect.DeepEqual(whole, inPieces) {
			t.Fatalf("%x: whole = %v, %v; in pieces of %d = %v, %v", data, whole, wholeErr, pieces.size, inPieces, piecesErr)
		}
		if wholeErr != nil {
			return
		}
		read := lengthBytes + codeBytes + len(whole.Body)
		if declared := int(binary.BigEndian.Uint32(data)); declared != read || len(pieces.data) != len(data)-read {
			t.Fatalf("%x: read %d bytes, left %d; want the declared %d and the rest", data, read, len(pieces.data), declared)
		}
	})
}

type countingObserver struct {
	sessions atomic.Int32
}

func (o *countingObserver) SessionOpened(string)                  { o.sessions.Add(1) }
func (*countingObserver) Accepted()                               {}
func (*countingObserver) TurnedAway()                             {}
func (*countingObserver) SessionClosed(string)                    {}
func (*countingObserver) Refused(string)                          {}
func (*countingObserver) Cancelled(CancelResult)                  {}
func (*countingObserver) UpstreamConnected(string, time.Duration) {}

const fuzzHandshakeTimeout = 50 * time.Millisecond

// Whatever a client sends short of a whole TLS handshake, no session opens, nothing panics and
// the connection ends within the handshake timeout.
func FuzzServeConnInTheClear(f *testing.F) {
	startup := packetOf(ProtocolVersion30, "user", "app", "options", "route=any")
	for _, seed := range [][]byte{
		startup,
		requestOf(SSLRequest),
		append(requestOf(SSLRequest), startup...),
		append(requestOf(GSSENCRequest), requestOf(SSLRequest)...),
		append(requestOf(GSSENCRequest), requestOf(GSSENCRequest)...),
		requestOf(CancelRequest, 0, 0, 0, 1, 0xC0, 0xFF, 0xEE, 0x01),
		{tlsHandshakeRecord, 3, 1, 0, 0},
		binary.BigEndian.AppendUint32(nil, MaxStartupPacketLength+5),
		{},
	} {
		f.Add(seed)
	}
	observer := &countingObserver{}
	server := NewServer(State{
		TLS:              TLSConfig([]tls.Certificate{selfSigned(f)}),
		Routes:           NewTable([]Route{{Name: "any", Upstream: Upstream{Host: "database.invalid", Port: 5432}}}),
		HandshakeTimeout: fuzzHandshakeTimeout,
	}, slog.New(slog.DiscardHandler), observer)
	f.Fuzz(func(t *testing.T, sent []byte) {
		client, conn := net.Pipe()
		served := make(chan struct{})
		go func() {
			defer close(served)
			server.serveConn(context.Background(), conn)
		}()
		go func() { _, _ = client.Write(sent) }()
		_ = client.SetReadDeadline(time.Now().Add(time.Second))
		_, _ = io.Copy(io.Discard, client)
		_ = client.Close()
		select {
		case <-served:
		case <-time.After(time.Second):
			t.Fatalf("the router held %x past its handshake timeout", sent)
		}
		if observer.sessions.Load() != 0 {
			t.Fatalf("%x opened a session", sent)
		}
	})
}

func selfSigned(f *testing.F) tls.Certificate {
	f.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		f.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"any.test"}, NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		f.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}
