package dnsprovider

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// hetzner is Hetzner's DNS in its Cloud API: zones hold record sets
// (rrsets) addressed by name and type, with actions to add and remove
// single records.
type hetzner struct {
	h     *httpClient
	token string
}

const recordTTL = 300

func (p *hetzner) auth(r *http.Request, _ []byte) { r.Header.Set("Authorization", "Bearer "+p.token) }

func (p *hetzner) call(ctx context.Context, op, method, path string, in, out any) error {
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return err
		}
	}
	var decode func([]byte) error
	if out != nil {
		decode = jsonInto(out)
	}
	return p.h.do(ctx, op, method, path, body, p.auth, decode)
}

type hetznerPage struct {
	Meta struct {
		Pagination struct {
			NextPage *int `json:"next_page"`
		} `json:"pagination"`
	} `json:"meta"`
}

func (p *hetzner) Zones(ctx context.Context) ([]Zone, error) {
	var out []Zone
	for page := 1; page > 0; {
		var resp struct {
			hetznerPage
			Zones []struct {
				ID   int64  `json:"id"`
				Name string `json:"name"`
				Mode string `json:"mode"`
			} `json:"zones"`
		}
		if err := p.call(ctx, "list zones", http.MethodGet, "/zones?per_page=100&page="+strconv.Itoa(page), nil, &resp); err != nil {
			return nil, err
		}
		for _, z := range resp.Zones {
			if z.Mode == "" || z.Mode == "primary" {
				out = append(out, Zone{ID: strconv.FormatInt(z.ID, 10), Name: strings.ToLower(z.Name)})
			}
		}
		page = 0
		if n := resp.Meta.Pagination.NextPage; n != nil {
			page = *n
		}
	}
	return out, nil
}

func hetznerName(name, zone string) string {
	if rel := relative(name, zone); rel != "" {
		return rel
	}
	return "@"
}

func (p *hetzner) Records(ctx context.Context, z Zone, name string) ([]Record, error) {
	var resp struct {
		RRSets []struct {
			Name    string `json:"name"`
			Type    string `json:"type"`
			Records []struct {
				Value string `json:"value"`
			} `json:"records"`
		} `json:"rrsets"`
	}
	rel := hetznerName(name, z.Name)
	if err := p.call(ctx, "list records at "+name, http.MethodGet, "/zones/"+z.ID+"/rrsets?per_page=100&name="+url.QueryEscape(rel), nil, &resp); err != nil {
		return nil, err
	}
	var pairs [][2]string
	for _, s := range resp.RRSets {
		if s.Name != rel {
			continue
		}
		for _, r := range s.Records {
			pairs = append(pairs, [2]string{s.Type, r.Value})
		}
	}
	return group(pairs), nil
}

type hetznerRecord struct {
	Value string `json:"value"`
}

func hetznerRecords(typ string, values []string) []hetznerRecord {
	out := make([]hetznerRecord, len(values))
	for i, v := range values {
		if typ == "TXT" {
			v = quote(v)
		}
		out[i] = hetznerRecord{Value: v}
	}
	return out
}

func (p *hetzner) rrsetPath(z Zone, name, typ string) string {
	return "/zones/" + z.ID + "/rrsets/" + url.PathEscape(hetznerName(name, z.Name)) + "/" + typ + "/actions/"
}

func (p *hetzner) Add(ctx context.Context, z Zone, name, typ string, values []string) error {
	if len(values) == 0 {
		return nil
	}
	// add_records makes the set when it doesn't exist.
	return p.call(ctx, "add "+typ+" records at "+name, http.MethodPost, p.rrsetPath(z, name, typ)+"add_records",
		map[string]any{"records": hetznerRecords(typ, values), "ttl": recordTTL}, nil)
}

func (p *hetzner) Remove(ctx context.Context, z Zone, name, typ string, values []string) error {
	have, err := p.Records(ctx, z, name)
	if err != nil {
		return err
	}
	var present []string
	for _, r := range have {
		if r.Type == typ {
			present = r.Values
		}
	}
	values = intersect(typ, values, present)
	if len(values) == 0 {
		return nil
	}
	// remove_records deletes the set once it is empty.
	return p.call(ctx, "remove "+typ+" records at "+name, http.MethodPost, p.rrsetPath(z, name, typ)+"remove_records",
		map[string]any{"records": hetznerRecords(typ, values)}, nil)
}

// intersect is the values of present that are among values, as the
// provider spells them.
func intersect(typ string, values, present []string) []string {
	var out []string
	for _, h := range present {
		for _, v := range values {
			if Same(typ, v, h) {
				out = append(out, h)
				break
			}
		}
	}
	return out
}
