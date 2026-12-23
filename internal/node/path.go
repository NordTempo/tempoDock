package node

import (
	"fmt"
	"path"
	"strings"
)

// maxPath is the longest path a route takes: more than any address needs,
// and little enough for a config with many.
const maxPath = 200

// NormalizePath is a path of a hostname as Dock keeps it (Route.Path):
// lower case, with a leading slash and no trailing one. "/API/", "api" and
// "/api/*" are all "/api", as Caddy matches paths without regard to case
// and a path takes everything under it. "/" is refused, since the hostname's
// own service gets everything no path takes, as are /_dock and any .dock,
// where Dock takes analytics events and sign-ins. The error says what to write instead.
func NormalizePath(p string) (string, error) {
	in := p
	p = strings.ToLower(strings.TrimSpace(p))
	p = strings.TrimSuffix(strings.TrimSuffix(p, "/*"), "/")
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if p == "/" {
		return "", fmt.Errorf("a path needs a name, like /api; the domain's own service gets everything no path takes")
	}
	if len(p) > maxPath {
		return "", fmt.Errorf("the path is %d characters long; at most %d fit", len(p), maxPath)
	}
	for i, seg := range strings.Split(p[1:], "/") {
		switch {
		case seg == "" || seg == "." || seg == "..":
			return "", fmt.Errorf("%q is not a path Dock can route; write it like /api or /api/v1", in)
		case seg == ".dock", i == 0 && seg == "_dock":
			return "", fmt.Errorf("%s is Dock's own on every domain; use another path", seg)
		}
		for _, c := range seg {
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && !strings.ContainsRune("-._~", c) {
				return "", fmt.Errorf("%q has %q in it; a path is letters, digits and - . _ ~ between slashes, like /api/v1", in, c)
			}
		}
	}
	return p, nil
}

// PathTakes reports whether a route's path (a NormalizePath one) takes a
// request for urlPath, as Caddy matches it: that path and everything
// under it, without regard to case, once "." and ".." and double slashes
// are resolved.
func PathTakes(route, urlPath string) bool {
	rest, ok := strings.CutPrefix(strings.ToLower(path.Clean("/"+urlPath)), route)
	return ok && (rest == "" || rest[0] == '/')
}
