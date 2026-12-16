package dnsprovider

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ovhEndpoints are OVH's API regions.
var ovhEndpoints = map[string]string{
	"ovh-eu": "https://eu.api.ovh.com/1.0",
	"ovh-ca": "https://ca.api.ovh.com/1.0",
	"ovh-us": "https://api.us.ovhcloud.com/1.0",
}

// ovh is OVH's API: calls are signed with the application secret and
// consumer key over the server's clock, one record per value, and a
// zone's changes go live on a refresh.
type ovh struct {
	h                           *httpClient
	appKey, appSecret, consumer string

	mu     sync.Mutex
	skew   time.Duration
	synced bool
}

// clock is OVH's time as this host sees it, asked for once: a signature
// with a timestamp off by more than a few seconds is refused.
func (p *ovh) clock(ctx context.Context) (int64, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.synced {
		var server int64
		err := p.h.do(ctx, "read OVH's clock", http.MethodGet, "/auth/time", nil, func(*http.Request, []byte) {}, jsonInto(&server))
		if err != nil {
			return 0, err
		}
		p.skew, p.synced = time.Until(time.Unix(server, 0)), true
	}
	return time.Now().Add(p.skew).Unix(), nil
}

func (p *ovh) call(ctx context.Context, op, method, path string, in, out any) error {
	ts, err := p.clock(ctx)
	if err != nil {
		return err
	}
	var body []byte
	if in != nil {
		if body, err = json.Marshal(in); err != nil {
			return err
		}
	}
	var decode func([]byte) error
	if out != nil {
		decode = jsonInto(out)
	}
	stamp := strconv.FormatInt(ts, 10)
	return p.h.do(ctx, op, method, path, body, func(r *http.Request, b []byte) {
		sum := sha1.Sum([]byte(strings.Join([]string{p.appSecret, p.consumer, r.Method, r.URL.String(), string(b), stamp}, "+")))
		r.Header.Set("X-Ovh-Application", p.appKey)
		r.Header.Set("X-Ovh-Consumer", p.consumer)
		r.Header.Set("X-Ovh-Timestamp", stamp)
		r.Header.Set("X-Ovh-Signature", "$1$"+hex.EncodeToString(sum[:]))
	}, decode)
}

func (p *ovh) Zones(ctx context.Context) ([]Zone, error) {
	var names []string
	if err := p.call(ctx, "list zones", http.MethodGet, "/domain/zone", nil, &names); err != nil {
		return nil, err
	}
	out := make([]Zone, len(names))
	for i, n := range names {
		n = strings.ToLower(n)
		out[i] = Zone{ID: n, Name: n}
	}
	return out, nil
}

type ovhRecord struct {
	ID        int64  `json:"id"`
	FieldType string `json:"fieldType"`
	SubDomain string `json:"subDomain"`
	Target    string `json:"target"`
}

func (p *ovh) list(ctx context.Context, z Zone, name string) ([]ovhRecord, error) {
	rel := relative(name, z.Name)
	var ids []int64
	base := "/domain/zone/" + url.PathEscape(z.ID) + "/record"
	if err := p.call(ctx, "list records at "+name, http.MethodGet, base+"?subDomain="+url.QueryEscape(rel), nil, &ids); err != nil {
		return nil, err
	}
	var out []ovhRecord
	for _, id := range ids {
		var r ovhRecord
		if err := p.call(ctx, "read a record at "+name, http.MethodGet, base+"/"+strconv.FormatInt(id, 10), nil, &r); err != nil {
			return nil, err
		}
		if strings.EqualFold(r.SubDomain, rel) {
			out = append(out, r)
		}
	}
	return out, nil
}

func (p *ovh) Records(ctx context.Context, z Zone, name string) ([]Record, error) {
	recs, err := p.list(ctx, z, name)
	if err != nil {
		return nil, err
	}
	pairs := make([][2]string, len(recs))
	for i, r := range recs {
		pairs[i] = [2]string{r.FieldType, r.Target}
	}
	return group(pairs), nil
}

func (p *ovh) refresh(ctx context.Context, z Zone) error {
	return p.call(ctx, "refresh zone "+z.Name, http.MethodPost, "/domain/zone/"+url.PathEscape(z.ID)+"/refresh", nil, nil)
}

func (p *ovh) Add(ctx context.Context, z Zone, name, typ string, values []string) error {
	if len(values) == 0 {
		return nil
	}
	var created []int64
	for _, v := range values {
		var rec struct {
			ID int64 `json:"id"`
		}
		if err := p.call(ctx, "add a "+typ+" record at "+name, http.MethodPost, "/domain/zone/"+url.PathEscape(z.ID)+"/record",
			map[string]any{"fieldType": typ, "subDomain": relative(name, z.Name), "target": v, "ttl": recordTTL}, &rec); err != nil {
			return err
		}
		created = append(created, rec.ID)
	}
	err := p.refresh(ctx, z)
	if err != nil {
		for _, id := range created {
			_ = p.call(context.WithoutCancel(ctx), "delete a "+typ+" record at "+name, http.MethodDelete,
				"/domain/zone/"+url.PathEscape(z.ID)+"/record/"+strconv.FormatInt(id, 10), nil, nil)
		}
	}
	return err
}

func (p *ovh) Remove(ctx context.Context, z Zone, name, typ string, values []string) error {
	recs, err := p.list(ctx, z, name)
	if err != nil {
		return err
	}
	changed := false
	for _, r := range recs {
		if r.FieldType != typ || len(intersect(typ, values, []string{r.Target})) == 0 {
			continue
		}
		if err := p.call(ctx, "delete a "+typ+" record at "+name, http.MethodDelete,
			"/domain/zone/"+url.PathEscape(z.ID)+"/record/"+strconv.FormatInt(r.ID, 10), nil, nil); err != nil {
			return err
		}
		changed = true
	}
	if !changed {
		return nil
	}
	return p.refresh(ctx, z)
}
