package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/anbturki/pgvhost/internal/config"
	"github.com/anbturki/pgvhost/internal/router"
)

const setupUsage = `usage: pgvhost setup [flags]

Writes the configuration file that PGVHOST_CONFIG names. Without flags it asks for what it needs.

  -domain <domain>        databases are reached as <name>.<domain>
  -database <name>=<url>  a database, without a user or password, such as
                          'shop=postgres://10.0.0.11:5432/shop?sslmode=disable'
                          Can be given more than once. The port, the database name and the
                          options are optional:
                            sslmode      verify-full (default), or disable on a private network
                            sslrootcert  file of the authorities that signed its certificate
  -cert <file>            certificate for the names above, with its chain
  -key <file>             its private key
  -dev-cert               make a certificate for local use in the folder certs
  -port <port>            port for Postgres clients (5432)
  -skip-database-check    write the file although a database does not answer

Files are looked up from the folder of the configuration file.
`

const (
	setupCheckTimeout = 5 * time.Second
	defaultClientPort = 5432
	mostPort          = 65535
	devCertFolder     = "certs"
	publishedImage    = "ghcr.io/anbturki/pgvhost:next"
)

// Docker and Podman each put one of these files in every container.
var containerMarks = []string{"/.dockerenv", "/run/.containerenv"}

type setupPlan struct {
	domain            string
	routes            []config.Route
	certificate       config.Certificate
	makesCertificate  bool
	port              int
	skipDatabaseCheck bool
}

// setup asks for a configuration or reads it from flags, checks it, and writes it to a new file.
func setup(path string, args []string) error {
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if len(args) == 0 && !isTerminal(os.Stdin) {
		return errors.New("there is no terminal to ask in: give flags, as pgvhost setup -help lists them")
	}
	plan := setupPlan{port: defaultClientPort}
	if len(args) > 0 {
		if err := plan.readFlags(args, filepath.Dir(path)); err != nil {
			return err
		}
	}
	if err := checkTarget(path); err != nil {
		return err
	}
	if len(args) == 0 {
		err = plan.askAll(newPrompt(), filepath.Dir(path))
	} else {
		err = plan.checkAll()
	}
	if err != nil {
		return err
	}
	if err := plan.write(path); err != nil {
		return err
	}
	plan.printNext(path)
	return nil
}

// checkTarget fails before anything is asked when the file could not be written at the end.
func checkTarget(path string) error {
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s is there already, and setup never writes over a file: move it, or name another one in PGVHOST_CONFIG", path)
	}
	probe, err := os.CreateTemp(filepath.Dir(path), ".pgvhost-setup-*")
	if err != nil {
		return fmt.Errorf("cannot write to the folder of the configuration (PGVHOST_CONFIG names the file): %w", err)
	}
	return errors.Join(probe.Close(), os.Remove(probe.Name()))
}

func (p *setupPlan) readFlags(args []string, folder string) error {
	var databases []string
	var makesCertificate bool
	flags := flag.NewFlagSet("setup", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	domain := flags.String("domain", "", "")
	flags.Func("database", "", func(text string) error {
		databases = append(databases, text)
		return nil
	})
	certificate := flags.String("cert", "", "")
	key := flags.String("key", "", "")
	flags.BoolVar(&makesCertificate, "dev-cert", false, "")
	port := flags.String("port", strconv.Itoa(defaultClientPort), "")
	flags.BoolVar(&p.skipDatabaseCheck, "skip-database-check", false, "")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return errors.New("setup takes flags only: see pgvhost setup -help")
	}
	if len(databases) == 0 {
		return errors.New("give at least one -database <name>=<url>")
	}
	hasFiles := *certificate != "" && *key != ""
	hasOneFile := *certificate != "" || *key != ""
	if makesCertificate == hasOneFile || hasFiles != hasOneFile {
		return errors.New("give -cert and -key, or -dev-cert")
	}
	if err := p.setDomain(*domain); err != nil {
		return err
	}
	for _, text := range databases {
		route, err := p.routeFromFlag(text, folder)
		if err != nil {
			return err
		}
		p.routes = append(p.routes, route)
	}
	if err := p.setPort(*port); err != nil {
		return err
	}
	p.useCertificate(folder, *certificate, *key, makesCertificate)
	return nil
}

func (p *setupPlan) setDomain(text string) error {
	domain := strings.ToLower(strings.TrimPrefix(text, "*."))
	if domain == "" {
		return errors.New("a domain is needed, such as db.example.com")
	}
	probe := config.Route{Name: "probe", Hostnames: []string{domain}, Upstream: config.Upstream{Host: "probe", TLS: config.TLSDisable}}
	if _, err := config.CheckRoutes([]config.Route{probe}); err != nil {
		return fmt.Errorf("%q is not a domain, such as db.example.com", text)
	}
	p.domain = domain
	return nil
}

func (p *setupPlan) setPort(text string) error {
	port, err := strconv.Atoi(text)
	if err != nil || port < 1 || port > mostPort {
		return fmt.Errorf("the port must be from 1 to %d", mostPort)
	}
	if !inContainer() {
		if err := checkPortIsFree(text); err != nil {
			return err
		}
	}
	p.port = port
	return nil
}

// checkPortIsFree tries the loopback address too: macOS lets a program listen on every address
// beside another one that has the loopback only.
func checkPortIsFree(port string) error {
	for _, host := range []string{"127.0.0.1", ""} {
		listener, err := net.Listen("tcp", net.JoinHostPort(host, port))
		if err != nil {
			return fmt.Errorf("the router could not listen there: %w", err)
		}
		_ = listener.Close()
	}
	return nil
}

func (p *setupPlan) useCertificate(folder, certificate, key string, makes bool) {
	p.makesCertificate = makes
	if makes {
		certificate = filepath.Join(devCertFolder, certFile)
		key = filepath.Join(devCertFolder, keyFile)
	}
	p.certificate = config.Certificate{CertFile: within(folder, certificate), KeyFile: within(folder, key)}
}

func within(folder, path string) string {
	if path == "" || filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(folder, path)
}

func (p *setupPlan) route(name string, upstream config.Upstream) config.Route {
	return config.Route{Name: name, Hostnames: []string{name + "." + p.domain}, Upstream: upstream}
}

// routeFromFlag never repeats the text in an error, as it may hold a password after all.
func (p *setupPlan) routeFromFlag(text, folder string) (config.Route, error) {
	name, address, found := strings.Cut(text, "=")
	if !found || strings.Contains(name, ":") {
		return config.Route{}, errors.New("-database must be <name>=<url>, such as shop=postgres://10.0.0.11:5432/shop")
	}
	if !strings.Contains(address, "://") {
		address = "postgres://" + address
	}
	parsed, err := url.Parse(address)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") {
		return config.Route{}, fmt.Errorf("-database %s: the address must be like postgres://10.0.0.11:5432/shop", name)
	}
	if parsed.User != nil {
		return config.Route{}, fmt.Errorf("-database %s: leave out the user and password, as clients sign in themselves", name)
	}
	upstream := config.Upstream{Host: parsed.Hostname(), Database: strings.TrimPrefix(parsed.Path, "/")}
	if parsed.Port() != "" {
		if upstream.Port, err = parsePort(parsed.Port()); err != nil {
			return config.Route{}, fmt.Errorf("-database %s: %w", name, err)
		}
	}
	for option, values := range parsed.Query() {
		switch option {
		case "sslmode":
			upstream.TLS = values[0]
		case "sslrootcert":
			upstream.CAFile = within(folder, values[0])
		default:
			return config.Route{}, fmt.Errorf("-database %s: %q is not an option here, only sslmode and sslrootcert are", name, option)
		}
	}
	return p.route(name, upstream), nil
}

func parsePort(text string) (uint16, error) {
	port, err := strconv.ParseUint(text, 10, 16)
	if err != nil || port == 0 {
		return 0, fmt.Errorf("the port must be from 1 to %d", mostPort)
	}
	return uint16(port), nil
}

func (p *setupPlan) hostnames() []string {
	var names []string
	for _, route := range p.routes {
		names = append(names, route.Hostnames...)
	}
	return names
}

func (p *setupPlan) checkAll() error {
	routes, err := config.CheckRoutes(p.routes)
	if err != nil {
		return err
	}
	if !p.makesCertificate {
		if err := checkCertificate(p.certificate, p.hostnames()); err != nil {
			return err
		}
	}
	if p.skipDatabaseCheck {
		return nil
	}
	var problems []error
	for _, route := range routes {
		if err := checkDatabase(route); err != nil {
			problems = append(problems, err)
		}
	}
	if len(problems) > 0 {
		problems = append(problems, errors.New("nothing was written. To go on all the same, add -skip-database-check"))
	}
	return errors.Join(problems...)
}

func checkDatabase(route router.Route) error {
	ctx, cancel := context.WithTimeout(context.Background(), setupCheckTimeout)
	defer cancel()
	address := net.JoinHostPort(route.Upstream.Host, strconv.Itoa(int(route.Upstream.Port)))
	if err := router.CheckUpstream(ctx, route.Upstream); err != nil {
		return fmt.Errorf("database %s at %s does not answer as it should: %w", route.Name, address, err)
	}
	fmt.Printf("database %s answers at %s\n", route.Name, address)
	return nil
}

func checkCertificate(files config.Certificate, hostnames []string) error {
	pair, err := tls.LoadX509KeyPair(files.CertFile, files.KeyFile)
	if err != nil {
		return fmt.Errorf("the certificate cannot be used: %w", err)
	}
	if time.Now().After(pair.Leaf.NotAfter) {
		return fmt.Errorf("the certificate ended on %s", pair.Leaf.NotAfter.Format(time.DateOnly))
	}
	var problems []error
	for _, hostname := range hostnames {
		if err := pair.Leaf.VerifyHostname(hostname); err != nil {
			problems = append(problems, fmt.Errorf("the certificate does not cover %s, only %s", hostname, strings.Join(pair.Leaf.DNSNames, ", ")))
		}
	}
	return errors.Join(problems...)
}

func (p *setupPlan) write(path string) error {
	if p.makesCertificate {
		if err := writeDevCertificate(filepath.Dir(p.certificate.CertFile), []string{"*." + p.domain}); err != nil {
			return err
		}
		if err := checkCertificate(p.certificate, p.hostnames()); err != nil {
			return err
		}
	}
	var content bytes.Buffer
	encoder := yaml.NewEncoder(&content)
	encoder.SetIndent(2)
	if err := encoder.Encode(config.File{Certificates: []config.Certificate{p.certificate}, Routes: p.routes}); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, publicFileMode)
	if err != nil {
		return err
	}
	_, err = file.Write(content.Bytes())
	if err := errors.Join(err, file.Close(), check(path)); err != nil {
		return errors.Join(err, os.Remove(path))
	}
	return nil
}

func (p *setupPlan) printNext(path string) {
	route := p.routes[0]
	database := route.Upstream.Database
	if database == "" {
		database = "postgres"
	}
	authority := "system"
	if p.makesCertificate {
		authority = filepath.Join(filepath.Dir(p.certificate.CertFile), caFile)
	}
	fmt.Printf("\nWrote %s\n\nStart the router:\n\n", path)
	if inContainer() {
		if p.makesCertificate {
			authority = filepath.Join(devCertFolder, caFile)
		}
		configOption := ""
		if path != defaultConfigPath {
			configOption = " -e PGVHOST_CONFIG=" + shellQuoted(path)
		}
		fmt.Printf("  docker run -d --name pgvhost --restart unless-stopped --user \"$(id -u):$(id -g)\" \\\n"+
			"    -v \"$PWD:%s:ro\"%s -p %d:%d %s\n", filepath.Dir(path), configOption, p.port, defaultClientPort, publishedImage)
		fmt.Println("\nIf you gave this command a --network, give the router the same one.")
	} else {
		fmt.Printf("  PGVHOST_CONFIG=%s PGVHOST_LISTEN=:%d PGVHOST_METRICS_LISTEN=127.0.0.1:9090 %s serve\n", shellQuoted(path), p.port, shellQuoted(os.Args[0]))
	}
	fmt.Printf("\nTry it on this machine, with your own user:\n\n"+
		"  psql \"host=%s hostaddr=127.0.0.1 port=%d dbname=%s user=postgres sslmode=verify-full sslrootcert=%s\"\n", route.Hostnames[0], p.port, database, authority)
	fmt.Printf("\nFor other machines, point *.%s at this one in DNS.\n", p.domain)
}

func shellQuoted(text string) string {
	return "'" + strings.ReplaceAll(text, "'", `'\''`) + "'"
}

func inContainer() bool {
	return slices.ContainsFunc(containerMarks, func(mark string) bool {
		_, err := os.Stat(mark)
		return err == nil
	})
}
