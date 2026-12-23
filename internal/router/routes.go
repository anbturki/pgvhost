package router

import (
	"crypto/x509"
	"strings"
)

// Upstream is a database server a route forwards to.
type Upstream struct {
	Host string
	Port uint16
	// Database replaces the database name the client asked for; "" keeps the client's.
	Database string
	// TLS encrypts the connection and verifies the server's certificate for ServerName.
	TLS        bool
	ServerName string
	// RootCAs is the system's roots when nil.
	RootCAs *x509.CertPool
}

// Route is one database behind the router: Hostnames are the TLS server names that reach it,
// Name is what a client that sends none puts in the route option.
type Route struct {
	Name      string
	Hostnames []string
	Upstream  Upstream
	// MaxSessions is how many sessions may be open at once; 0 is no limit.
	MaxSessions int
}

// Table finds the route a connection names. It never changes once built.
type Table struct {
	byHostname map[string]Route
	byName     map[string]Route
}

func NewTable(routes []Route) *Table {
	table := &Table{byHostname: map[string]Route{}, byName: map[string]Route{}}
	for _, route := range routes {
		table.byName[route.Name] = route
		for _, hostname := range route.Hostnames {
			table.byHostname[normalHostname(hostname)] = route
		}
	}
	return table
}

func normalHostname(hostname string) string {
	return strings.ToLower(strings.TrimSuffix(hostname, "."))
}

// resolve picks a route by server name, by the route option, or by both when they agree. Two
// names that disagree get one answer whether or not either exists, so a client learns nothing
// about a route it cannot name.
func (t *Table) resolve(serverName string, startup StartupMessage) (Route, *Refusal) {
	name, hasName, err := RouteOptionOf(startup)
	if err != nil {
		return Route{}, RefusalRouteTwice
	}
	if serverName == "" && !hasName {
		return Route{}, RefusalNoDatabaseNamed
	}
	byHostname, hostnameFound := t.byHostname[normalHostname(serverName)]
	byName, nameFound := t.byName[name]
	if serverName != "" && hasName {
		if !hostnameFound || !nameFound || byHostname.Name != byName.Name {
			return Route{}, RefusalNamesDisagree
		}
		return byHostname, nil
	}
	if hostnameFound {
		return byHostname, nil
	}
	if nameFound {
		return byName, nil
	}
	return Route{}, RefusalNoSuchDatabase
}
