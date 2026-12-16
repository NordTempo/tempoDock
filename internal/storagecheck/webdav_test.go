package storagecheck

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCheckWebDAV(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pw, _ := r.BasicAuth()
		switch {
		case r.Method != "PROPFIND" || r.Header.Get("Depth") != "0":
			w.WriteHeader(http.StatusMethodNotAllowed)
		case user != "dock" || pw != "secret":
			w.WriteHeader(http.StatusUnauthorized)
		case r.URL.Path == "/moved/":
			http.Redirect(w, r, "/login", http.StatusFound)
		case r.URL.Path != "/dav/":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusMultiStatus)
		}
	}))
	defer srv.Close()
	for _, tc := range []struct {
		path, pw, want string
	}{
		{"/dav", "secret", ""},
		{"/dav/", "wrong", "refused user dock"},
		{"/nope/", "secret", "no folder"},
		{"/moved", "secret", "redirects to /login"},
	} {
		err := CheckWebDAV(t.Context(), srv.Client(), WebDAV{URL: srv.URL + tc.path, User: "dock", Password: tc.pw})
		if (err == nil) != (tc.want == "") || (err != nil && !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s with %s: %v, want %q", tc.path, tc.pw, err, tc.want)
		}
	}
	for _, u := range []string{"ftp://x/y", "https://", "https://u:p@x/y", "x/y"} {
		if ValidWebDAVURL(u) == nil {
			t.Errorf("%q passed as a WebDAV URL", u)
		}
	}
}
