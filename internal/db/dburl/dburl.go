// Package dburl normalizes database URLs for the driver and parses the embedded-Postgres
// (pg0) URL forms.
package dburl

import (
	"net/netip"
	"net/url"
	"regexp"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

var postgresSchemes = []string{"postgresql", "postgres", "postgresql+asyncpg", "postgres+asyncpg"}

// ToLibpqURL turns a SQLAlchemy-style URL (postgresql+asyncpg://…?ssl=require) into a
// libpq URL (postgresql://…?sslmode=require). Anything that is not a Postgres URL, such as
// the pg0 marker, is returned unchanged, and so is an already normalized URL.
func ToLibpqURL(url string) (string, error) {
	if url == "" || !strings.Contains(url, "://") {
		return url, nil
	}
	p, err := split(url)
	if err != nil {
		return "", err
	}
	isPG := false
	for _, s := range postgresSchemes {
		isPG = isPG || p.scheme == s
	}
	if !isPG {
		return url, nil
	}
	pairs := parseQSL(p.query, true)
	for i := range pairs {
		if pairs[i][0] == "ssl" {
			pairs[i][0] = "sslmode"
		}
	}
	query := urlencode(pairs)
	if p.scheme == "postgresql" && query == p.query {
		return url, nil
	}
	p.scheme, p.query = "postgresql", query
	return p.join(), nil
}

// Pg0URL is a parsed pg0 URL. Username and Password are nil when the URL omits them; Config
// holds the postgresql.conf settings of the query string in first-seen order, last value
// winning.
type Pg0URL struct {
	IsPg0    bool
	Instance string
	Port     *int
	Username *string
	Password *string
	Config   [][2]string
}

// ParsePg0URL recognizes "pg0", "pg0?k=v", "pg0://name", "pg0://name:port" and
// "pg0://user:pwd@name:port?k=v"; any other URL gives IsPg0 false.
func ParsePg0URL(dbURL string) (Pg0URL, error) {
	if dbURL == "pg0" {
		return Pg0URL{IsPg0: true, Instance: "hindsight"}, nil
	}
	if q, ok := strings.CutPrefix(dbURL, "pg0?"); ok {
		return Pg0URL{IsPg0: true, Instance: "hindsight", Config: dict(parseQSL(q, false))}, nil
	}
	rest, ok := strings.CutPrefix(dbURL, "pg0://")
	if !ok {
		return Pg0URL{}, nil
	}
	u := Pg0URL{IsPg0: true}
	if at := strings.LastIndex(rest, "@"); at >= 0 {
		creds := rest[:at]
		rest = rest[at+1:]
		user, pwd, hasPwd := strings.Cut(creds, ":")
		if user != "" {
			u.Username = &user
		}
		if hasPwd {
			u.Password = &pwd
		}
	}
	host, query, _ := strings.Cut(rest, "?")
	u.Config = dict(parseQSL(query, false))
	u.Instance = host
	if i := strings.LastIndex(host, ":"); i >= 0 {
		port, err := pyInt(host[i+1:])
		if err != nil {
			return Pg0URL{}, err
		}
		u.Instance, u.Port = host[:i], &port
	}
	if u.Instance == "" {
		u.Instance = "hindsight"
	}
	return u, nil
}

// ApplicationName is the application_name query parameter of a DSN (the last non-empty
// occurrence), or "" when there is none.
func ApplicationName(dsn string) string {
	p, err := split(dsn)
	if err != nil {
		return ""
	}
	name := ""
	for _, kv := range parseQSL(p.query, false) {
		if kv[0] == "application_name" {
			name = kv[1]
		}
	}
	return name
}

func dict(pairs [][2]string) [][2]string {
	var out [][2]string
	idx := map[string]int{}
	for _, kv := range pairs {
		if i, ok := idx[kv[0]]; ok {
			out[i][1] = kv[1]
			continue
		}
		idx[kv[0]] = len(out)
		out = append(out, kv)
	}
	return out
}

func pyInt(s string) (int, error) {
	bad := &ValueError{"invalid literal for int() with base 10: " + reprStr(s)}
	t := strings.TrimFunc(s, func(c rune) bool { return (c < 0x1c || c > 0x1f) && pyfmt.IsSpace(string(c)) })
	neg := false
	if t != "" && (t[0] == '+' || t[0] == '-') {
		neg, t = t[0] == '-', t[1:]
	}
	if t == "" || t[0] == '_' || t[len(t)-1] == '_' || strings.Contains(t, "__") {
		return 0, bad
	}
	n := 0
	for _, c := range t {
		switch {
		case c == '_':
		case c >= '0' && c <= '9':
			n = n*10 + int(c-'0')
			if n > 1<<40 {
				return 0, bad
			}
		default:
			return 0, bad
		}
	}
	if neg {
		n = -n
	}
	return n, nil
}

func reprStr(s string) string {
	r, err := pyfmt.Repr(s)
	if err != nil {
		return "'" + s + "'"
	}
	return r
}

// ValueError is a malformed URL.
type ValueError struct{ Msg string }

func (e *ValueError) Error() string { return e.Msg }

type parts struct{ scheme, netloc, path, query, fragment string }

const c0OrSpace = "\x00\x01\x02\x03\x04\x05\x06\x07\x08\t\n\x0b\x0c\r\x0e\x0f\x10\x11\x12\x13\x14\x15\x16\x17\x18\x19\x1a\x1b\x1c\x1d\x1e\x1f "

var ipvFuture = regexp.MustCompile(`\Av[a-fA-F0-9]+\.(?s:.+)\z`)

func isSchemeChar(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '+' || c == '-' || c == '.'
}

func split(url string) (parts, error) {
	url = strings.TrimLeft(url, c0OrSpace)
	url = strings.NewReplacer("\t", "", "\r", "", "\n", "").Replace(url)
	var p parts
	if i := strings.IndexByte(url, ':'); i > 0 && ('a' <= url[0] && url[0] <= 'z' || 'A' <= url[0] && url[0] <= 'Z') {
		ok := true
		for j := 0; j < i; j++ {
			ok = ok && isSchemeChar(url[j])
		}
		if ok {
			p.scheme, url = strings.ToLower(url[:i]), url[i+1:]
		}
	}
	if strings.HasPrefix(url, "//") {
		end := len(url)
		if i := strings.IndexAny(url[2:], "/?#"); i >= 0 {
			end = i + 2
		}
		p.netloc, url = url[2:end], url[end:]
		open, close := strings.Contains(p.netloc, "["), strings.Contains(p.netloc, "]")
		if open != close {
			return parts{}, &ValueError{"Invalid IPv6 URL"}
		}
		if open {
			if err := checkBracketedNetloc(p.netloc); err != nil {
				return parts{}, err
			}
		}
	}
	url, p.fragment, _ = strings.Cut(url, "#")
	p.path, p.query, _ = strings.Cut(url, "?")
	return p, nil
}

func checkBracketedNetloc(netloc string) error {
	hostPort := netloc[strings.LastIndexByte(netloc, '@')+1:]
	before, bracketed, ok := strings.Cut(hostPort, "[")
	if !ok {
		host, _, _ := strings.Cut(hostPort, ":")
		return checkBracketedHost(host)
	}
	host, port, _ := strings.Cut(bracketed, "]")
	if before != "" || port != "" && port[0] != ':' {
		return &ValueError{"Invalid IPv6 URL"}
	}
	return checkBracketedHost(host)
}

func checkBracketedHost(host string) error {
	if strings.HasPrefix(host, "v") {
		if !ipvFuture.MatchString(host) {
			return &ValueError{"IPvFuture address is invalid"}
		}
		return nil
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return &ValueError{reprStr(host) + " does not appear to be an IPv4 or IPv6 address"}
	}
	if a.Is4() {
		return &ValueError{"An IPv4 address cannot be in brackets"}
	}
	return nil
}

func (p parts) join() string {
	url := p.path
	if p.netloc != "" {
		if url != "" && url[0] != '/' {
			url = "/" + url
		}
		url = "//" + p.netloc + url
	} else if strings.HasPrefix(url, "//") {
		url = "//" + url
	}
	if p.scheme != "" {
		url = p.scheme + ":" + url
	}
	if p.query != "" {
		url += "?" + p.query
	}
	if p.fragment != "" {
		url += "#" + p.fragment
	}
	return url
}

// Mask is raw without its user and password, for messages.
func Mask(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "the configured database"
	}
	credentials := ""
	if u.User != nil {
		credentials = "***:***@"
		u.User = nil
	}
	return strings.Replace(u.String(), "://", "://"+credentials, 1)
}
