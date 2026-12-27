// Package config reads the router's YAML file, with every problem in it named at once.
package config

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/anbturki/pgvhost/internal/router"
)

const (
	defaultHandshakeTimeout = 10 * time.Second
	defaultDrainTimeout     = 30 * time.Second
	defaultPostgresPort     = 5432
	defaultMaxSessions      = 1000

	leastTimeout        = time.Second
	maxHandshakeTimeout = 5 * time.Minute
	maxDrainTimeout     = 24 * time.Hour
	mostSessions        = 1_000_000

	// maxHostnameLength is RFC 1035 section 2.3.4 in text form; maxDatabaseLength is Postgres'
	// NAMEDATALEN - 1.
	maxHostnameLength = 253
	maxDatabaseLength = 63
)

// How the router reaches a database.
const (
	TLSVerifyFull = "verify-full"
	TLSDisable    = "disable"
)

var tlsModes = []string{TLSVerifyFull, TLSDisable}

var (
	routeNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	hostnamePattern  = regexp.MustCompile(`^[a-z0-9_]([a-z0-9_-]*[a-z0-9_])?(\.[a-z0-9_]([a-z0-9_-]*[a-z0-9_])?)*$`)
)

// Config is one reading of the file and of the certificates it names.
type Config struct {
	DrainTimeout time.Duration
	State        router.State
	// Warnings are for things that work but are likely mistakes.
	Warnings []string
	// Fingerprint changes when the file or a certificate does.
	Fingerprint [sha256.Size]byte
}

// File is the shape of the configuration file.
type File struct {
	HandshakeTimeout time.Duration `yaml:"handshake_timeout,omitempty"`
	DrainTimeout     time.Duration `yaml:"drain_timeout,omitempty"`
	MaxSessions      int           `yaml:"max_sessions,omitempty"`
	Certificates     []Certificate `yaml:"certificates,omitempty"`
	Routes           []Route       `yaml:"routes,omitempty"`
}

type Certificate struct {
	CertFile string `yaml:"cert_file,omitempty"`
	KeyFile  string `yaml:"key_file,omitempty"`
}

type Route struct {
	Name        string   `yaml:"name,omitempty"`
	Hostnames   []string `yaml:"hostnames,omitempty"`
	MaxSessions int      `yaml:"max_sessions,omitempty"`
	Upstream    Upstream `yaml:"upstream,omitempty"`
}

type Upstream struct {
	Host       string `yaml:"host,omitempty"`
	Port       uint16 `yaml:"port,omitempty"`
	Database   string `yaml:"database,omitempty"`
	TLS        string `yaml:"tls,omitempty"`
	CAFile     string `yaml:"ca_file,omitempty"`
	ServerName string `yaml:"server_name,omitempty"`
}

// Load reads and checks everything. The fingerprint is set even when the error is not nil, so
// a watcher reports each broken version once.
func Load(path string) (Config, error) {
	r := &reader{}
	config := r.load(path)
	config.Fingerprint = sha256.Sum256(r.seen.Bytes())
	return config, errors.Join(r.problems...)
}

// CheckRoutes reads the routes, and the authorities they name, as Load does.
func CheckRoutes(routes []Route) ([]router.Route, error) {
	r := &reader{}
	checked := r.routes(routes)
	return checked, errors.Join(r.problems...)
}

type reader struct {
	seen     bytes.Buffer
	problems []error
}

func (r *reader) refuse(where, reason string) {
	r.problems = append(r.problems, fmt.Errorf("%s: %s", where, reason))
}

// read also records what it read, or why it could not, for the fingerprint.
func (r *reader) read(where, path string) []byte {
	if path == "" {
		r.refuse(where, "is required")
		return nil
	}
	content, err := os.ReadFile(path)
	fmt.Fprintf(&r.seen, "%s\x00%d\x00%v\x00", path, len(content), err)
	r.seen.Write(content)
	if err != nil {
		r.refuse(where, err.Error())
	}
	return content
}

func (r *reader) load(path string) Config {
	content := r.read("configuration", path)
	if len(r.problems) > 0 {
		return Config{}
	}
	shape := File{HandshakeTimeout: defaultHandshakeTimeout, DrainTimeout: defaultDrainTimeout, MaxSessions: defaultMaxSessions}
	decoder := yaml.NewDecoder(bytes.NewReader(content))
	decoder.KnownFields(true)
	if err := decoder.Decode(&shape); err != nil && !errors.Is(err, io.EOF) {
		r.refuse(path, err.Error())
		return Config{}
	}
	r.bounds("handshake_timeout", shape.HandshakeTimeout, maxHandshakeTimeout)
	r.bounds("drain_timeout", shape.DrainTimeout, maxDrainTimeout)
	if shape.MaxSessions < 1 || shape.MaxSessions > mostSessions {
		r.refuse("max_sessions", fmt.Sprintf("must be from 1 to %d", mostSessions))
	}
	certificates := r.certificates(shape.Certificates)
	routes := r.routes(shape.Routes)
	if len(r.problems) > 0 {
		return Config{}
	}
	return Config{
		DrainTimeout: shape.DrainTimeout,
		Warnings:     warningsOf(certificates, routes),
		State: router.State{
			TLS:              router.TLSConfig(certificates),
			Routes:           router.NewTable(routes),
			HandshakeTimeout: shape.HandshakeTimeout,
			MaxSessions:      shape.MaxSessions,
		},
	}
}

func (r *reader) bounds(where string, value, most time.Duration) {
	if value < leastTimeout || value > most {
		r.refuse(where, fmt.Sprintf("must be from %s to %s", leastTimeout, most))
	}
}

func (r *reader) certificates(shapes []Certificate) []tls.Certificate {
	if len(shapes) == 0 {
		r.refuse("certificates", "at least one is required")
	}
	var certificates []tls.Certificate
	for i, shape := range shapes {
		where := fmt.Sprintf("certificates[%d]", i)
		cert := r.read(where+".cert_file", shape.CertFile)
		key := r.read(where+".key_file", shape.KeyFile)
		if cert == nil || key == nil {
			continue
		}
		pair, err := tls.X509KeyPair(cert, key)
		if err != nil {
			r.refuse(where, err.Error())
			continue
		}
		certificates = append(certificates, pair)
	}
	return certificates
}

func (r *reader) routes(shapes []Route) []router.Route {
	var routes []router.Route
	names := map[string]bool{}
	hostnames := map[string]bool{}
	for i, shape := range shapes {
		where := fmt.Sprintf("routes[%d]", i)
		if !routeNamePattern.MatchString(shape.Name) {
			r.refuse(where+".name", "must be 1 to 63 lower-case letters, digits, - or _")
		} else {
			where = fmt.Sprintf("route %q", shape.Name)
		}
		if names[shape.Name] {
			r.refuse(where, "the name is used twice")
		}
		names[shape.Name] = true
		for _, hostname := range shape.Hostnames {
			if len(hostname) > maxHostnameLength || !hostnamePattern.MatchString(hostname) {
				r.refuse(where, fmt.Sprintf("hostname %q must be a full host name in lower case, without a wildcard", hostname))
			}
			if hostnames[hostname] {
				r.refuse(where, fmt.Sprintf("hostname %q is used twice", hostname))
			}
			hostnames[hostname] = true
		}
		if shape.MaxSessions < 0 {
			r.refuse(where+".max_sessions", "must not be negative")
		}
		routes = append(routes, router.Route{
			Name: shape.Name, Hostnames: shape.Hostnames, MaxSessions: shape.MaxSessions,
			Upstream: r.upstream(where+" upstream", shape.Upstream),
		})
	}
	return routes
}

func (r *reader) upstream(where string, shape Upstream) router.Upstream {
	if shape.Host == "" {
		r.refuse(where+".host", "is required")
	}
	if len(shape.Database) > maxDatabaseLength {
		r.refuse(where+".database", fmt.Sprintf("is longer than %d bytes", maxDatabaseLength))
	}
	if shape.Port == 0 {
		shape.Port = defaultPostgresPort
	}
	if shape.TLS == "" {
		shape.TLS = TLSVerifyFull
	}
	if !slices.Contains(tlsModes, shape.TLS) {
		r.refuse(where+".tls", fmt.Sprintf("must be one of %v", tlsModes))
	}
	if shape.ServerName == "" {
		shape.ServerName = shape.Host
	}
	upstream := router.Upstream{Host: shape.Host, Port: shape.Port, Database: shape.Database, ServerName: shape.ServerName, TLS: shape.TLS == TLSVerifyFull}
	if shape.CAFile == "" {
		return upstream
	}
	if !upstream.TLS {
		r.refuse(where+".ca_file", "has no use with tls: "+TLSDisable)
		return upstream
	}
	pool := x509.NewCertPool()
	if authorities := r.read(where+".ca_file", shape.CAFile); authorities != nil && !pool.AppendCertsFromPEM(authorities) {
		r.refuse(where+".ca_file", "holds no certificate")
	}
	upstream.RootCAs = pool
	return upstream
}

func warningsOf(certificates []tls.Certificate, routes []router.Route) []string {
	var warnings []string
	if len(routes) == 0 {
		warnings = append(warnings, "there are no routes, so every client is refused")
	}
	for _, route := range routes {
		for _, hostname := range route.Hostnames {
			isCovered := slices.ContainsFunc(certificates, func(certificate tls.Certificate) bool {
				return certificate.Leaf.VerifyHostname(hostname) == nil
			})
			if !isCovered {
				warnings = append(warnings, fmt.Sprintf("route %q: no certificate covers %s, so a client with sslmode=verify-full refuses it", route.Name, hostname))
			}
		}
	}
	return warnings
}
