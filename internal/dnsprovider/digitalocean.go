package dnsprovider

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// digitalOcean is DigitalOcean's domains API: one record per value, each
// with its own ID.
type digitalOcean struct {
	h     *httpClient
	token string
}

func (p *digitalOcean) auth(r *http.Request, _ []byte) {
	r.Header.Set("Authorization", "Bearer "+p.token)
}

func (p *digitalOcean) call(ctx context.Context, op, method, path string, in, out any) error {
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

func (p *digitalOcean) Zones(ctx context.Context) ([]Zone, error) {
	var out []Zone
	for page := 1; ; page++ {
		var resp struct {
			Domains []struct {
				Name string `json:"name"`
			} `json:"domains"`
			Links struct {
				Pages struct {
					Next string `json:"next"`
				} `json:"pages"`
			} `json:"links"`
		}
		if err := p.call(ctx, "list domains", http.MethodGet, "/domains?per_page=200&page="+strconv.Itoa(page), nil, &resp); err != nil {
			return nil, err
		}
		for _, d := range resp.Domains {
			n := strings.ToLower(d.Name)
			out = append(out, Zone{ID: n, Name: n})
		}
		if resp.Links.Pages.Next == "" || len(resp.Domains) == 0 {
			return out, nil
		}
	}
}

type doRecord struct {
	ID   int64  `json:"id"`
	Type string `json:"type"`
	Name string `json:"name"`
	Data string `json:"data"`
}

func (p *digitalOcean) list(ctx context.Context, z Zone, name string) ([]doRecord, error) {
	var resp struct {
		Records []doRecord `json:"domain_records"`
	}
	// The name filter takes the fully qualified name.
	err := p.call(ctx, "list records at "+name, http.MethodGet,
		"/domains/"+url.PathEscape(z.ID)+"/records?per_page=200&name="+url.QueryEscape(name), nil, &resp)
	return resp.Records, err
}

func (p *digitalOcean) Records(ctx context.Context, z Zone, name string) ([]Record, error) {
	recs, err := p.list(ctx, z, name)
	if err != nil {
		return nil, err
	}
	pairs := make([][2]string, len(recs))
	for i, r := range recs {
		pairs[i] = [2]string{r.Type, r.Data}
	}
	return group(pairs), nil
}

func (p *digitalOcean) Add(ctx context.Context, z Zone, name, typ string, values []string) error {
	rel := relative(name, z.Name)
	if rel == "" {
		rel = "@"
	}
	for _, v := range values {
		if err := p.call(ctx, "add a "+typ+" record at "+name, http.MethodPost, "/domains/"+url.PathEscape(z.ID)+"/records",
			map[string]any{"type": typ, "name": rel, "data": v, "ttl": recordTTL}, nil); err != nil {
			return err
		}
	}
	return nil
}

func (p *digitalOcean) Remove(ctx context.Context, z Zone, name, typ string, values []string) error {
	recs, err := p.list(ctx, z, name)
	if err != nil {
		return err
	}
	for _, r := range recs {
		if r.Type != typ || len(intersect(typ, values, []string{r.Data})) == 0 {
			continue
		}
		if err := p.call(ctx, "delete a "+typ+" record at "+name, http.MethodDelete,
			"/domains/"+url.PathEscape(z.ID)+"/records/"+strconv.FormatInt(r.ID, 10), nil, nil); err != nil {
			return err
		}
	}
	return nil
}
