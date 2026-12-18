package hostnames

import "testing"

func TestNormalize(t *testing.T) {
	for host, ok := range map[string]bool{
		"app.example.com": true, "Shop.Example.COM.": true, "x.co": true, "1password.com": true,
		"203.0.113.10": false, "[::1]": false, "::1": false, "10.0.0.1": false, "1.2.3.4.5": false,
		"localhost": false, "app.localhost": false, "intranet": false, "foo.123": false,
	} {
		if _, err := Normalize(host); (err == nil) != ok {
			t.Errorf("Normalize(%q) err = %v, want ok %v", host, err, ok)
		}
	}
}
