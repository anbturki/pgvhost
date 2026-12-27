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

var (
	errEncryptionRefused = errors.New("the database refused to encrypt")
	errNotPostgres       = errors.New("something answers there, but not as Postgres does")
	errNoAnswer          = errors.New("it did not answer in time as Postgres does")
)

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

// CheckUpstream reaches the database once, as a session would, without signing in.
func CheckUpstream(ctx context.Context, upstream Upstream) error {
	err := reachOnce(ctx, upstream)
	if err != nil && ctx.Err() != nil {
		return errNoAnswer
	}
	return err
}

func reachOnce(ctx context.Context, upstream Upstream) error {
	conn, err := (&upstreamDialer{}).dialOnce(ctx, upstream)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if upstream.TLS {
		return nil
	}
	stopClosing := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopClosing()
	_, err = offersEncryption(conn)
	return err
}

func offersEncryption(conn net.Conn) (bool, error) {
	if _, err := conn.Write(sslRequestPacket); err != nil {
		return false, err
	}
	var answer [1]byte
	if _, err := io.ReadFull(conn, answer[:]); err != nil {
		return false, err
	}
	switch answer[0] {
	case encryptionAccepted:
		return true, nil
	case encryptionDeclined:
		return false, nil
	}
	return false, errNotPostgres
}

func encryptUpstream(ctx context.Context, conn net.Conn, upstream Upstream) (net.Conn, error) {
	stopClosing := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopClosing()
	isOffered, err := offersEncryption(conn)
	if err != nil {
		return nil, err
	}
	if !isOffered {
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
	isFinal := errors.As(err, &untrusted) || errors.Is(err, errEncryptionRefused) || errors.Is(err, errNotPostgres) ||
		errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
	return !isFinal
}
