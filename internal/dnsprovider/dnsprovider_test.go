package dnsprovider

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// zoneData is a fake provider's records: fully qualified name to
// (type, value) pairs, values as the provider stores them.
type zoneData struct {
	mu   sync.Mutex
	next int
	recs map[int][3]string // id: name, type, value
}

func newZoneData() *zoneData { return &zoneData{recs: map[int][3]string{}} }

func (z *zoneData) add(name, typ, value string) int {
	z.mu.Lock()
	defer z.mu.Unlock()
	z.next++
	z.recs[z.next] = [3]string{name, typ, value}
	return z.next
}

func (z *zoneData) at(name string) map[int][3]string {
	z.mu.Lock()
	defer z.mu.Unlock()
	out := map[int][3]string{}
	for id, r := range z.recs {
		if r[0] == name {
			out[id] = r
		}
	}
	return out
}

func (z *zoneData) del(id int) {
	z.mu.Lock()
	defer z.mu.Unlock()
	delete(z.recs, id)
}

func readJSON(t *testing.T, r *http.Request) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.NewDecoder(r.Body).Decode(&m); err != nil && err != io.EOF {
		t.Errorf("%s %s: body: %v", r.Method, r.URL, err)
	}
	return m
}

func fqdn(rel string) string {
	if rel == "" || rel == "@" {
		return "example.com"
	}
	return rel + ".example.com"
}

func hetznerFake(t *testing.T, d *zoneData) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"code":"unauthorized","message":"unable to authenticate"}}`)
			return
		}
		p := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		switch {
		case r.URL.Path == "/zones":
			_, _ = io.WriteString(w, `{"zones":[{"id":7,"name":"Example.com","mode":"primary"},{"id":8,"name":"sec.net","mode":"secondary"}],"meta":{"pagination":{"next_page":null}}}`)
		case len(p) == 3 && p[2] == "rrsets":
			name := fqdn(r.URL.Query().Get("name"))
			sets := map[string][]map[string]string{}
			for _, rec := range d.at(name) {
				sets[rec[1]] = append(sets[rec[1]], map[string]string{"value": rec[2]})
			}
			var out []map[string]any
			for typ, recs := range sets {
				out = append(out, map[string]any{"name": r.URL.Query().Get("name"), "type": typ, "records": recs})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"rrsets": out})
		case len(p) == 7 && p[5] == "actions":
			name, typ := fqdn(p[3]), p[4]
			for _, rec := range readJSON(t, r)["records"].([]any) {
				v := rec.(map[string]any)["value"].(string)
				if typ == "TXT" && !strings.HasPrefix(v, `"`) {
					t.Errorf("TXT value %s isn't quoted", v)
				}
				switch p[6] {
				case "add_records":
					d.add(name, typ, v)
				case "remove_records":
					for id, have := range d.at(name) {
						if have[1] == typ && have[2] == v {
							d.del(id)
						}
					}
				}
			}
			_, _ = io.WriteString(w, `{"action":{"id":1,"status":"running"}}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func digitalOceanFake(t *testing.T, d *zoneData) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"id":"unauthorized","message":"Unable to authenticate you"}`)
			return
		}
		p := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		switch {
		case r.URL.Path == "/domains":
			_, _ = io.WriteString(w, `{"domains":[{"name":"example.com"}],"links":{}}`)
		case len(p) == 3 && r.Method == http.MethodGet:
			var out []map[string]any
			for id, rec := range d.at(r.URL.Query().Get("name")) {
				out = append(out, map[string]any{"id": id, "type": rec[1], "data": rec[2]})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"domain_records": out})
		case len(p) == 3 && r.Method == http.MethodPost:
			m := readJSON(t, r)
			d.add(fqdn(m["name"].(string)), m["type"].(string), m["data"].(string))
			w.WriteHeader(http.StatusCreated)
		case len(p) == 4 && r.Method == http.MethodDelete:
			id, _ := strconv.Atoi(p[3])
			d.del(id)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
	}
}

func porkbunFake(t *testing.T, d *zoneData) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		m := readJSON(t, r)
		if m["apikey"] != "pk" || m["secretapikey"] != "sk" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"status":"ERROR","message":"Invalid API key. (002)"}`)
			return
		}
		p := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		switch {
		case r.URL.Path == "/domain/listAll":
			_, _ = io.WriteString(w, `{"status":"SUCCESS","domains":[{"domain":"example.com","status":"ACTIVE"}]}`)
		case p[1] == "retrieve":
			var out []map[string]any
			for id, rec := range d.recs {
				out = append(out, map[string]any{"id": strconv.Itoa(id), "name": rec[0], "type": rec[1], "content": rec[2]})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "SUCCESS", "records": out})
		case p[1] == "create":
			d.add(fqdn(m["name"].(string)), m["type"].(string), m["content"].(string))
			_, _ = io.WriteString(w, `{"status":"SUCCESS","id":1}`)
		case p[1] == "delete":
			id, _ := strconv.Atoi(p[3])
			d.del(id)
			_, _ = io.WriteString(w, `{"status":"SUCCESS"}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
	}
}

func ovhFake(t *testing.T, d *zoneData) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/auth/time" {
			_, _ = io.WriteString(w, "1700000000")
			return
		}
		if r.Header.Get("X-Ovh-Application") != "ak" || !strings.HasPrefix(r.Header.Get("X-Ovh-Signature"), "$1$") || r.Header.Get("X-Ovh-Timestamp") == "" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"message":"Invalid signature"}`)
			return
		}
		p := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		switch {
		case r.URL.Path == "/domain/zone":
			_, _ = io.WriteString(w, `["example.com"]`)
		case len(p) == 4 && p[3] == "refresh":
		case len(p) == 4 && r.Method == http.MethodGet:
			ids := []int{}
			for id := range d.at(fqdn(r.URL.Query().Get("subDomain"))) {
				ids = append(ids, id)
			}
			_ = json.NewEncoder(w).Encode(ids)
		case len(p) == 4 && r.Method == http.MethodPost:
			m := readJSON(t, r)
			v := m["target"].(string)
			if m["fieldType"] == "TXT" {
				v = quote(v) // OVH hands TXT targets back quoted.
			}
			id := d.add(fqdn(m["subDomain"].(string)), m["fieldType"].(string), v)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id})
		case len(p) == 5 && r.Method == http.MethodGet:
			id, _ := strconv.Atoi(p[4])
			rec := d.recs[id]
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "fieldType": rec[1], "subDomain": relative(rec[0], "example.com"), "target": rec[2]})
		case len(p) == 5 && r.Method == http.MethodDelete:
			id, _ := strconv.Atoi(p[4])
			d.del(id)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
	}
}

func route53Fake(t *testing.T, d *zoneData) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=AK/") {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `<ErrorResponse><Error><Code>InvalidClientTokenId</Code><Message>bad key</Message></Error></ErrorResponse>`)
			return
		}
		switch {
		case r.URL.Path == "/hostedzone":
			_, _ = io.WriteString(w, `<ListHostedZonesResponse><HostedZones>
<HostedZone><Id>/hostedzone/Z1</Id><Name>example.com.</Name><Config><PrivateZone>false</PrivateZone></Config></HostedZone>
<HostedZone><Id>/hostedzone/Z2</Id><Name>internal.</Name><Config><PrivateZone>true</PrivateZone></Config></HostedZone>
</HostedZones><IsTruncated>false</IsTruncated></ListHostedZonesResponse>`)
		case r.URL.Path == "/hostedzone/Z1/rrset" && r.Method == http.MethodGet:
			name := strings.TrimSuffix(r.URL.Query().Get("name"), ".")
			sets := map[string][]string{}
			for _, rec := range d.at(name) {
				sets[rec[1]] = append(sets[rec[1]], rec[2])
			}
			var b strings.Builder
			b.WriteString("<ListResourceRecordSetsResponse><ResourceRecordSets>")
			for typ, vals := range sets {
				b.WriteString("<ResourceRecordSet><Name>" + name + ".</Name><Type>" + typ + "</Type><TTL>300</TTL><ResourceRecords>")
				for _, v := range vals {
					var esc strings.Builder
					_ = xml.EscapeText(&esc, []byte(v))
					b.WriteString("<ResourceRecord><Value>" + esc.String() + "</Value></ResourceRecord>")
				}
				b.WriteString("</ResourceRecords></ResourceRecordSet>")
			}
			b.WriteString("</ResourceRecordSets></ListResourceRecordSetsResponse>")
			_, _ = io.WriteString(w, b.String())
		case r.URL.Path == "/hostedzone/Z1/rrset" && r.Method == http.MethodPost:
			var req struct {
				Changes []struct {
					Action string `xml:"Action"`
					Set    r53Set `xml:"ResourceRecordSet"`
				} `xml:"ChangeBatch>Changes>Change"`
			}
			body, _ := io.ReadAll(r.Body)
			if err := xml.Unmarshal(body, &req); err != nil {
				t.Errorf("change body: %v", err)
			}
			for _, c := range req.Changes {
				name := strings.TrimSuffix(c.Set.Name, ".")
				for id, rec := range d.at(name) {
					if rec[1] == c.Set.Type {
						d.del(id)
					}
				}
				if c.Action == "UPSERT" {
					for _, v := range c.Set.Records {
						d.add(name, c.Set.Type, v)
					}
				}
			}
			_, _ = io.WriteString(w, `<ChangeResourceRecordSetsResponse/>`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
	}
}

func values(t *testing.T, p Provider, z Zone, name, typ string) []string {
	t.Helper()
	recs, err := p.Records(context.Background(), z, name)
	if err != nil {
		t.Fatalf("records at %s: %v", name, err)
	}
	for _, r := range recs {
		if r.Type == typ {
			slices.Sort(r.Values)
			return r.Values
		}
	}
	return nil
}

// TestProviders runs every provider through the calls Dock makes, each
// against a fake of its API: zones, then adding and removing single
// values next to a value someone else made.
func TestProviders(t *testing.T) {
	cases := []struct {
		kind  Kind
		creds Credentials
		fake  func(*testing.T, *zoneData) http.HandlerFunc
	}{
		{Hetzner, Credentials{Token: "tok"}, hetznerFake},
		{DigitalOcean, Credentials{Token: "tok"}, digitalOceanFake},
		{Porkbun, Credentials{KeyID: "pk", Secret: "sk"}, porkbunFake},
		{OVH, Credentials{KeyID: "ak", Secret: "as", ConsumerKey: "ck"}, ovhFake},
		{Route53, Credentials{KeyID: "AK", Secret: "SK"}, route53Fake},
	}
	for _, tc := range cases {
		t.Run(string(tc.kind), func(t *testing.T) {
			ctx := context.Background()
			d := newZoneData()
			srv := httptest.NewServer(tc.fake(t, d))
			defer srv.Close()
			p, err := New(tc.kind, tc.creds, Options{API: srv.URL})
			if err != nil {
				t.Fatal(err)
			}
			zones, err := p.Zones(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if len(zones) != 1 || zones[0].Name != "example.com" {
				t.Fatalf("zones = %+v, want only example.com", zones)
			}
			z := zones[0]
			d.add("shop.example.com", "A", "192.0.2.9")

			if err := p.Add(ctx, z, "shop.example.com", "A", []string{"192.0.2.1"}); err != nil {
				t.Fatal(err)
			}
			if got := values(t, p, z, "shop.example.com", "A"); !slices.Equal(got, []string{"192.0.2.1", "192.0.2.9"}) {
				t.Fatalf("A at shop = %v, want both", got)
			}
			if err := p.Remove(ctx, z, "shop.example.com", "A", []string{"192.0.2.1", "192.0.2.77"}); err != nil {
				t.Fatal(err)
			}
			if got := values(t, p, z, "shop.example.com", "A"); !slices.Equal(got, []string{"192.0.2.9"}) {
				t.Fatalf("A at shop = %v, want only the one Dock didn't add", got)
			}

			const name, token = "_acme-challenge.apps.example.com", `tok-"x"`
			if err := p.Add(ctx, z, name, "TXT", []string{token}); err != nil {
				t.Fatal(err)
			}
			if got := values(t, p, z, name, "TXT"); !slices.Equal(got, []string{token}) {
				t.Fatalf("TXT = %q, want %q", got, token)
			}
			if err := p.Remove(ctx, z, name, "TXT", []string{token}); err != nil {
				t.Fatal(err)
			}
			if got := values(t, p, z, name, "TXT"); len(got) != 0 {
				t.Fatalf("TXT after removal = %q", got)
			}

			bad, err := New(tc.kind, Credentials{Token: "nope", KeyID: "nope", Secret: "nope", ConsumerKey: "nope"}, Options{API: srv.URL})
			if err != nil {
				t.Fatal(err)
			}
			_, err = bad.Zones(ctx)
			if e, ok := AsError(err); !ok || !e.Denied() || e.Message == "" {
				t.Fatalf("zones with bad credentials: %v, want a denial with a message", err)
			}
			if strings.Contains(err.Error(), "nope") {
				t.Fatalf("error carries the credentials: %v", err)
			}
		})
	}
}

// TestOVHUnpublished: when OVH won't publish the zone after an add, the
// records just made are taken back, so a later attempt adds them again
// instead of finding them listed but never served.
func TestOVHUnpublished(t *testing.T) {
	d := newZoneData()
	fake := ovhFake(t, d)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/refresh") {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"message":"try later"}`)
			return
		}
		fake(w, r)
	}))
	defer srv.Close()
	p, err := New(OVH, Credentials{KeyID: "ak", Secret: "as", ConsumerKey: "ck"}, Options{API: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	z := Zone{ID: "example.com", Name: "example.com"}
	if err := p.Add(context.Background(), z, "shop.example.com", "A", []string{"192.0.2.1"}); err == nil {
		t.Fatal("add succeeded without a published zone")
	}
	if left := d.at("shop.example.com"); len(left) != 0 {
		t.Fatalf("records left unpublished: %v", left)
	}
}

func TestNormal(t *testing.T) {
	for _, tc := range []struct{ typ, in, want string }{
		{"AAAA", "2a01:04f8:0000::1", "2a01:4f8::1"},
		{"TXT", `"abc" "def"`, "abcdef"},
		{"TXT", `"a\"b"`, `a"b`},
		{"TXT", "plain", "plain"},
		{"CNAME", "Tunnel.Example.com.", "tunnel.example.com"},
	} {
		if got := Normal(tc.typ, tc.in); got != tc.want {
			t.Errorf("Normal(%s, %q) = %q, want %q", tc.typ, tc.in, got, tc.want)
		}
	}
}

func TestCheck(t *testing.T) {
	if err := (Credentials{KeyID: "a"}).Check(Route53); err == nil || !strings.Contains(err.Error(), "secret access key") {
		t.Errorf("Route 53 without a secret: %v", err)
	}
	if err := (Credentials{KeyID: "a", Secret: "b", ConsumerKey: "c", Endpoint: "ovh-mars"}).Check(OVH); err == nil {
		t.Error("OVH accepted an unknown endpoint")
	}
	if err := (Credentials{Token: "t"}).Check("gandi"); err == nil {
		t.Error("an unknown provider passed")
	}
}
