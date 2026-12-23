package router

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
)

// MaxStartupPacketLength is Postgres' MAX_STARTUP_PACKET_LENGTH: the most a startup
// packet may hold after its 4-byte length (REL_18_0 src/include/libpq/pqcomm.h:118,
// checked in src/backend/tcop/backend_startup.c:532-541).
const MaxStartupPacketLength = 10_000

// An initial packet starts with its length, then its code; both are 4 bytes.
const (
	lengthBytes = 4
	codeBytes   = 4
)

// RequestCode is the 4 bytes after an initial packet's length: a protocol version or a
// special request (REL_18_0 src/include/libpq/pqcomm.h:90-97, 137, 172-173).
type RequestCode uint32

const (
	ProtocolVersion30 RequestCode = 3 << 16
	ProtocolVersion32 RequestCode = 3<<16 | 2
	CancelRequest     RequestCode = 1234<<16 | 5678
	SSLRequest        RequestCode = 1234<<16 | 5679
	GSSENCRequest     RequestCode = 1234<<16 | 5680
)

// Startup parameter names the router reads or writes.
const (
	ParameterDatabase = "database"
	ParameterUser     = "user"
	ParameterOptions  = "options"
)

// InitialPacket is the first packet a client sends, or the first after a refused
// encryption request: its code and the bytes after the code.
type InitialPacket struct {
	Code RequestCode
	Body []byte
}

// Parameter is one startup parameter, kept in the order the client sent it.
type Parameter struct {
	Name  string
	Value string
}

// StartupMessage is a protocol 3.x StartupMessage.
type StartupMessage struct {
	ProtocolVersion RequestCode
	Parameters      []Parameter
}

var (
	// ErrStartupLength is a length below the code's 4 bytes or above MaxStartupPacketLength.
	ErrStartupLength = errors.New("invalid length of startup packet")
	// ErrMalformedStartup is a packet whose bytes do not form a StartupMessage.
	ErrMalformedStartup = errors.New("malformed startup packet")
	// ErrUnsupportedProtocol is a major version other than 3.
	ErrUnsupportedProtocol = errors.New("unsupported protocol version")
	// ErrDuplicateParameter is a parameter named twice. Postgres keeps the last
	// (backend_startup.c:746-751); refusing it leaves the database no other reading.
	ErrDuplicateParameter = errors.New("startup parameter named twice")
)

// ReadInitialPacket reads one length-prefixed initial packet, refusing a length outside
// the protocol's bounds before reading its body. It reads exactly the packet's bytes, so
// nothing a client pipelines behind an SSLRequest is ever buffered here.
func ReadInitialPacket(r io.Reader) (InitialPacket, error) {
	var header [lengthBytes]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return InitialPacket{}, err
	}
	bodyLength, err := bodyLengthOf(binary.BigEndian.Uint32(header[:]))
	if err != nil {
		return InitialPacket{}, err
	}
	body := make([]byte, bodyLength)
	if _, err := io.ReadFull(r, body); err != nil {
		return InitialPacket{}, err
	}
	return InitialPacket{Code: RequestCode(binary.BigEndian.Uint32(body)), Body: body[codeBytes:]}, nil
}

// ParseStartupMessage parses a whole StartupMessage packet, its length included.
func ParseStartupMessage(packet []byte) (StartupMessage, error) {
	if len(packet) < lengthBytes {
		return StartupMessage{}, ErrMalformedStartup
	}
	bodyLength, err := bodyLengthOf(binary.BigEndian.Uint32(packet))
	if err != nil {
		return StartupMessage{}, err
	}
	if len(packet)-lengthBytes != bodyLength {
		return StartupMessage{}, ErrMalformedStartup
	}
	body := packet[lengthBytes:]
	return parseStartupBody(InitialPacket{Code: RequestCode(binary.BigEndian.Uint32(body)), Body: body[codeBytes:]})
}

// bodyLengthOf is the bytes after the length field, its code included.
func bodyLengthOf(declared uint32) (int, error) {
	inBounds := declared >= lengthBytes+codeBytes && declared <= MaxStartupPacketLength+lengthBytes
	if !inBounds {
		return 0, ErrStartupLength
	}
	return int(declared) - lengthBytes, nil
}

// parseStartupBody reads the parameters after a protocol version: name and value pairs,
// each NUL-terminated, then one closing NUL and nothing after it.
func parseStartupBody(packet InitialPacket) (StartupMessage, error) {
	if !isProtocolVersion(packet.Code) {
		return StartupMessage{}, ErrUnsupportedProtocol
	}
	message := StartupMessage{ProtocolVersion: packet.Code}
	seen := map[string]bool{}
	rest := packet.Body
	for {
		name, afterName, found := bytes.Cut(rest, []byte{0})
		if !found {
			return StartupMessage{}, ErrMalformedStartup
		}
		if len(name) == 0 {
			if len(afterName) != 0 {
				return StartupMessage{}, ErrMalformedStartup
			}
			return message, nil
		}
		value, afterValue, found := bytes.Cut(afterName, []byte{0})
		if !found {
			return StartupMessage{}, ErrMalformedStartup
		}
		if seen[string(name)] {
			return StartupMessage{}, ErrDuplicateParameter
		}
		seen[string(name)] = true
		message.Parameters = append(message.Parameters, Parameter{Name: string(name), Value: string(value)})
		rest = afterValue
	}
}

// Encode writes the whole packet, its length included.
func (m StartupMessage) Encode() []byte {
	packet := make([]byte, lengthBytes, lengthBytes+codeBytes+m.parametersLength()+1)
	packet = binary.BigEndian.AppendUint32(packet, uint32(m.ProtocolVersion))
	for _, parameter := range m.Parameters {
		packet = append(packet, parameter.Name...)
		packet = append(packet, 0)
		packet = append(packet, parameter.Value...)
		packet = append(packet, 0)
	}
	packet = append(packet, 0)
	binary.BigEndian.PutUint32(packet, uint32(len(packet)))
	return packet
}

func (m StartupMessage) parametersLength() int {
	total := 0
	for _, parameter := range m.Parameters {
		total += len(parameter.Name) + len(parameter.Value) + 2
	}
	return total
}

// Value is the named parameter's value.
func (m StartupMessage) Value(name string) (string, bool) {
	for _, parameter := range m.Parameters {
		if parameter.Name == name {
			return parameter.Value, true
		}
	}
	return "", false
}

// isProtocolVersion takes every 3.x: the message has one shape, and the database answers a
// minor version it does not know with NegotiateProtocolVersion.
func isProtocolVersion(code RequestCode) bool {
	return code>>16 == ProtocolVersion30>>16
}
