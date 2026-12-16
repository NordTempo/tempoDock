package dnsprovider

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// porkbun is Porkbun's API: every call is a POST carrying the keys in its
// JSON body, one record per value. Only domains with API access turned
// on in Porkbun can be changed.
type porkbun struct {
	h           *httpClient
	key, secret string
}

const porkbunTTL = 600

func (p *porkbun) call(ctx context.Context, op, path string, in map[string]any, out any) error {
	if in == nil {
		in = map[string]any{}
	}
	in["apikey"], in["secretapikey"] = p.key, p.secret
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	var decode func([]byte) error
	if out != nil {
		decode = jsonInto(out)
	}
	err = p.h.do(ctx, op, http.MethodPost, path, body, func(*http.Request, []byte) {}, decode)
	// Porkbun answers a refused key, or a domain without API access, with
	// 400 and says so.
	if e, ok := AsError(err); ok && e.Status == http.StatusBadRequest {
		msg := strings.ToLower(e.Message)
		e.denied = strings.Contains(msg, "api key") || strings.Contains(msg, "api access")
	}
	return err
}

func (p *porkbun) Zones(ctx context.Context) ([]Zone, error) {
	var out []Zone
	for start := 0; ; {
		var resp struct {
			Domains []struct {
				Domain string `json:"domain"`
				Status string `json:"status"`
			} `json:"domains"`
		}
		if err := p.call(ctx, "list domains", "/domain/listAll", map[string]any{"start": strconv.Itoa(start)}, &resp); err != nil {
			return nil, err
		}
		for _, d := range resp.Domains {
			n := strings.ToLower(d.Domain)
			out = append(out, Zone{ID: n, Name: n})
		}
		// Pages hold 1000 domains.
		if len(resp.Domains) < 1000 {
			return out, nil
		}
		start += len(resp.Domains)
	}
}

type porkbunRecord struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Type    string `json:"type"`
	Content string `json:"content"`
}

func (p *porkbun) list(ctx context.Context, z Zone, name string) ([]porkbunRecord, error) {
	var resp struct {
		Records []porkbunRecord `json:"records"`
	}
	if err := p.call(ctx, "list records of "+z.Name, "/dns/retrieve/"+url.PathEscape(z.ID), nil, &resp); err != nil {
		return nil, err
	}
	var out []porkbunRecord
	for _, r := range resp.Records {
		if strings.EqualFold(strings.TrimSuffix(r.Name, "."), name) {
			out = append(out, r)
		}
	}
	return out, nil
}

func (p *porkbun) Records(ctx context.Context, z Zone, name string) ([]Record, error) {
	recs, err := p.list(ctx, z, name)
	if err != nil {
		return nil, err
	}
	pairs := make([][2]string, len(recs))
	for i, r := range recs {
		pairs[i] = [2]string{r.Type, r.Content}
	}
	return group(pairs), nil
}

func (p *porkbun) Add(ctx context.Context, z Zone, name, typ string, values []string) error {
	for _, v := range values {
		if err := p.call(ctx, "add a "+typ+" record at "+name, "/dns/create/"+url.PathEscape(z.ID), map[string]any{
			"name": relative(name, z.Name), "type": typ, "content": v, "ttl": strconv.Itoa(porkbunTTL),
		}, nil); err != nil {
			return err
		}
	}
	return nil
}

func (p *porkbun) Remove(ctx context.Context, z Zone, name, typ string, values []string) error {
	recs, err := p.list(ctx, z, name)
	if err != nil {
		return err
	}
	for _, r := range recs {
		if r.Type != typ || len(intersect(typ, values, []string{r.Content})) == 0 {
			continue
		}
		if err := p.call(ctx, "delete a "+typ+" record at "+name, "/dns/delete/"+url.PathEscape(z.ID)+"/"+url.PathEscape(r.ID), nil, nil); err != nil {
			return err
		}
	}
	return nil
}
