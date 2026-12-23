package router

import (
	"encoding/binary"
	"net"
)

const errorResponse = 'E'

// Refusal is the FATAL ErrorResponse a refused client reads. Its message names no host and
// no other database.
type Refusal struct {
	SQLState string
	Message  string
}

// 57P03 is the code Postgres itself sends while it starts or stops, so clients retry it.
var (
	RefusalNoSuchDatabase      = &Refusal{SQLState: "3D000", Message: "No database answers to this name."}
	RefusalDatabaseUnreachable = &Refusal{SQLState: "57P03", Message: "The database cannot accept connections right now. Try again shortly."}
	RefusalStopping            = &Refusal{SQLState: "57P03", Message: "The router is shutting down. Try again shortly."}
	RefusalRouterFull          = &Refusal{SQLState: "53300", Message: "Too many sessions are open in the router. Try again shortly."}
	RefusalRouteFull           = &Refusal{SQLState: "53300", Message: "Too many sessions are open to this database. Try again shortly."}
	RefusalNoDatabaseNamed     = &Refusal{SQLState: "08004", Message: "Connect with the database's host name, or set options=route=<name>."}
	RefusalNamesDisagree       = &Refusal{SQLState: "08004", Message: "The host name and the route option name different databases."}
	RefusalRouteTwice          = &Refusal{SQLState: "08004", Message: "Set the route option once."}
	RefusalTLSRequired         = &Refusal{SQLState: "28000", Message: "The connection must be encrypted. Set sslmode=require or stricter."}
	RefusalProtocol            = &Refusal{SQLState: "08P01", Message: "The connection broke the Postgres protocol."}
)

func (r *Refusal) encode() []byte {
	fields := []byte{}
	for _, field := range []struct {
		code  byte
		value string
	}{{'S', "FATAL"}, {'V', "FATAL"}, {'C', r.SQLState}, {'M', r.Message}} {
		fields = append(fields, field.code)
		fields = append(fields, field.value...)
		fields = append(fields, 0)
	}
	fields = append(fields, 0)
	message := binary.BigEndian.AppendUint32([]byte{errorResponse}, uint32(messageLengthBytes+len(fields)))
	return append(message, fields...)
}

// maxLoggedName is the longest host name there is (RFC 1035 section 2.3.4). TLS lets a client
// send a far longer server name.
const maxLoggedName = 253

func loggedName(serverName string) string {
	if len(serverName) > maxLoggedName {
		return "(longer than a host name)"
	}
	return serverName
}

func (s *Server) refuse(conn net.Conn, serverName string, refusal *Refusal) {
	s.observer.Refused(refusal.SQLState)
	s.log.Info("client refused", "sqlstate", refusal.SQLState, "reason", refusal.Message, "server_name", loggedName(serverName), "client", conn.RemoteAddr().String())
	if _, err := conn.Write(refusal.encode()); err != nil {
		s.log.Debug("refusal not delivered", "err", err)
	}
}
