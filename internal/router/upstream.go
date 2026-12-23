package router

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strconv"
	"time"
)

const (
	dialRetryFirst = 50 * time.Millisecond
	dialRetryLimit = time.Second
)

var sslRequestPacket = binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, 8), uint32(SSLRequest))

var errEncryptionRefused = errors.New("the database refused to encrypt")

type upstreamDialer struct {
	dialer net.Dialer
}

// dial retries until ctx ends, as a database that restarts refuses connections for a moment. A
// certificate that does not verify, or a server that will not encrypt, fails at once.
func (d *upstreamDialer) dial(ctx context.Context, upstream Upstream) (net.Conn, error) {
	retry := dialRetryFirst
	for {
		conn, err := d.dialOnce(ctx, upstream)
		if err == nil {
			return conn, nil
		}
		if !isPassing(err) || !sleepContext(ctx, retry) {
			return nil, err
		}
		retry = min(2*retry, dialRetryLimit)
	}
}

func (d *upstreamDialer) dialOnce(ctx context.Context, upstream Upstream) (net.Conn, error) {
	conn, err := d.dialer.DialContext(ctx, "tcp", net.JoinHostPort(upstream.Host, strconv.Itoa(int(upstream.Port))))
	if err != nil {
		return nil, err
	}
	if !upstream.TLS {
		return conn, nil
	}
	encrypted, err := encryptUpstream(ctx, conn, upstream)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return encrypted, nil
}

func encryptUpstream(ctx context.Context, conn net.Conn, upstream Upstream) (net.Conn, error) {
	stopClosing := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopClosing()
	if _, err := conn.Write(sslRequestPacket); err != nil {
		return nil, err
	}
	var answer [1]byte
	if _, err := io.ReadFull(conn, answer[:]); err != nil {
		return nil, err
	}
	if answer[0] != encryptionAccepted {
		return nil, errEncryptionRefused
	}
	encrypted := tls.Client(conn, &tls.Config{ServerName: upstream.ServerName, RootCAs: upstream.RootCAs, MinVersion: tls.VersionTLS12})
	if err := encrypted.HandshakeContext(ctx); err != nil {
		return nil, err
	}
	return encrypted, nil
}

func isPassing(err error) bool {
	var untrusted *tls.CertificateVerificationError
	isFinal := errors.As(err, &untrusted) || errors.Is(err, errEncryptionRefused) ||
		errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
	return !isFinal
}
