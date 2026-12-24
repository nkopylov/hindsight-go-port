package filestore

import (
	"fmt"
	"net/url"
	"strings"
)

// vars are the variables of one cloud.
type vars map[string]string

func environment(prefix string, environ []string) vars {
	v := vars{}
	for _, kv := range environ {
		if name, value, _ := strings.Cut(kv, "="); strings.HasPrefix(name, prefix) {
			v[name] = value
		}
	}
	return v
}

func (e vars) get(names ...string) string {
	for _, n := range names {
		if v := e[n]; v != "" {
			return v
		}
	}
	return ""
}

func (e vars) flag(name string) (bool, error) {
	v, set := e[name]
	switch strings.ToLower(v) {
	case "1", "true", "on", "yes", "y":
		return true, nil
	case "0", "false", "off", "no", "n":
		return false, nil
	}
	if !set || v == "" {
		return false, nil
	}
	return false, fmt.Errorf("Generic Config error: failed to parse %q as boolean (%s)", v, name) //nolint:staticcheck // obstore's text
}

// unusedClient are the settings of the HTTP client obstore reads, behind the prefix of the cloud, and this one does not.
var unusedClient = []string{"CONNECT_TIMEOUT", "DEFAULT_CONTENT_TYPE", "DISABLE_SYSTEM_CERTIFICATES", "POOL_IDLE_TIMEOUT",
	"POOL_MAX_IDLE_PER_HOST", "PROXY_CA_CERTIFICATE", "PROXY_EXCLUDES", "PROXY_URL", "READ_TIMEOUT", "TIMEOUT"}

// unused warns of variables that are set for obstore and have no effect here.
func (e vars) unused(prefix, storage string, more ...string) []string {
	var warnings []string
	for _, name := range append(more, unusedClient...) {
		if name = prefix + name; e[name] != "" {
			warnings = append(warnings, name+" set without effect: the "+storage+" file storage does not read it")
		}
	}
	return warnings
}

// checkEndpoint refuses an address that is no URL, and plain HTTP unless it is allowed. how says how to allow it.
func checkEndpoint(storage, endpoint string, allowHTTP bool, how string) error {
	switch u, err := url.Parse(endpoint); {
	case err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https":
		return fmt.Errorf("the %s endpoint %q is not an http or https URL", storage, endpoint)
	case u.Scheme == "http" && !allowHTTP:
		return fmt.Errorf("the %s endpoint %s is not https: set %s", storage, endpoint, how)
	}
	return nil
}

func value(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
