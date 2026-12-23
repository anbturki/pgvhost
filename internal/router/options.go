package router

import (
	"errors"
	"strings"
)

// RouteOption is the startup option a client without a TLS server name sets to name its
// route: options=route=<name>.
const RouteOption = "route"

const routePrefix = RouteOption + "="

var errAmbiguousRoute = errors.New("route option given twice")

// optionToken is one white-space separated option: as the client sent it, and as Postgres
// reads it once its escapes are removed.
type optionToken struct {
	raw   string
	value string
}

// RouteOptionOf reads the route option from the startup message. Options split the way
// Postgres splits them: on unescaped white space, a backslash escaping the next character
// (REL_18_0 src/backend/utils/init/postinit.c:497-537).
func RouteOptionOf(m StartupMessage) (name string, found bool, err error) {
	options, _ := m.Value(ParameterOptions)
	for _, token := range splitOptions(options) {
		value, isRoute := strings.CutPrefix(token.value, routePrefix)
		if !isRoute {
			continue
		}
		if found {
			return "", false, errAmbiguousRoute
		}
		name, found = value, true
	}
	return name, found, nil
}

// rewriteForUpstream drops the route option, which Postgres would refuse, and sets the
// database name when the route has one. Everything else stays byte for byte.
func rewriteForUpstream(m StartupMessage, database string) StartupMessage {
	rewritten := StartupMessage{ProtocolVersion: m.ProtocolVersion}
	databaseSet := database == ""
	for _, parameter := range m.Parameters {
		if parameter.Name == ParameterDatabase && database != "" {
			parameter.Value = database
			databaseSet = true
		}
		if parameter.Name == ParameterOptions {
			kept, changed := withoutRouteOption(parameter.Value)
			if kept == "" && changed {
				continue
			}
			parameter.Value = kept
		}
		rewritten.Parameters = append(rewritten.Parameters, parameter)
	}
	if !databaseSet {
		rewritten.Parameters = append(rewritten.Parameters, Parameter{Name: ParameterDatabase, Value: database})
	}
	return rewritten
}

func withoutRouteOption(options string) (kept string, changed bool) {
	var others []string
	for _, token := range splitOptions(options) {
		if strings.HasPrefix(token.value, routePrefix) {
			changed = true
			continue
		}
		others = append(others, token.raw)
	}
	if !changed {
		return options, false
	}
	return strings.Join(others, " "), true
}

func splitOptions(options string) []optionToken {
	var tokens []optionToken
	rest := options
	for {
		rest = strings.TrimLeft(rest, postgresSpaces)
		if rest == "" {
			return tokens
		}
		token, length := nextOptionToken(rest)
		tokens = append(tokens, token)
		rest = rest[length:]
	}
}

// postgresSpaces is what isspace() matches in the C locale Postgres reads options in.
const postgresSpaces = " \t\n\v\f\r"

func nextOptionToken(options string) (optionToken, int) {
	var value strings.Builder
	escaped := false
	i := 0
	for ; i < len(options); i++ {
		c := options[i]
		if !escaped && strings.IndexByte(postgresSpaces, c) >= 0 {
			break
		}
		if !escaped && c == '\\' {
			escaped = true
			continue
		}
		escaped = false
		value.WriteByte(c)
	}
	return optionToken{raw: options[:i], value: value.String()}, i
}
