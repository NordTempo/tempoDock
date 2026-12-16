package dnsprovider

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// route53 is Amazon Route 53's REST API (XML, signed with SigV4). A
// type's values at a name are one record set with one TTL, so adding or
// removing a value rewrites the set from what is there.
type route53 struct {
	h             *httpClient
	keyID, secret string
}

const route53Region = "us-east-1"

func (p *route53) sign(r *http.Request, body []byte) {
	t := time.Now().UTC()
	amzDate := t.Format("20060102T150405Z")
	day := amzDate[:8]
	payload := sha256.Sum256(body)
	r.Header.Set("X-Amz-Date", amzDate)
	r.Header.Del("Content-Type")
	if body != nil {
		r.Header.Set("Content-Type", "application/xml")
	}
	names := []string{"host", "x-amz-date"}
	values := map[string]string{"host": r.URL.Host, "x-amz-date": amzDate}
	if ct := r.Header.Get("Content-Type"); ct != "" {
		names = append(names, "content-type")
		values["content-type"] = ct
	}
	sort.Strings(names)
	var canon strings.Builder
	for _, n := range names {
		canon.WriteString(n + ":" + values[n] + "\n")
	}
	request := strings.Join([]string{
		r.Method, r.URL.EscapedPath(), canonicalQuery(r.URL.Query()), canon.String(), strings.Join(names, ";"), hex.EncodeToString(payload[:]),
	}, "\n")
	scope := day + "/" + route53Region + "/route53/aws4_request"
	reqHash := sha256.Sum256([]byte(request))
	toSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hex.EncodeToString(reqHash[:])
	key := []byte("AWS4" + p.secret)
	for _, part := range []string{day, route53Region, "route53", "aws4_request"} {
		key = hmacSHA256(key, part)
	}
	r.Header.Set("Authorization", fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		p.keyID, scope, strings.Join(names, ";"), hex.EncodeToString(hmacSHA256(key, toSign))))
}

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}

func canonicalQuery(q url.Values) string {
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		for _, v := range q[k] {
			parts = append(parts, awsEscape(k)+"="+awsEscape(v))
		}
	}
	return strings.Join(parts, "&")
}

func awsEscape(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}

func (p *route53) call(ctx context.Context, op, method, path string, in, out any) error {
	var body []byte
	if in != nil {
		var err error
		if body, err = xml.Marshal(in); err != nil {
			return err
		}
		body = append([]byte(xml.Header), body...)
	}
	var decode func([]byte) error
	if out != nil {
		decode = func(b []byte) error { return xml.Unmarshal(b, out) }
	}
	err := p.h.do(ctx, op, method, path, body, p.sign, decode)
	// Route 53 throttles with 400 Throttling, and refuses a change while
	// the zone's last one is still going out.
	if e, ok := AsError(err); ok && e.Status == http.StatusBadRequest &&
		(strings.Contains(e.Message, "Rate exceeded") || strings.Contains(e.Message, "PriorRequestNotComplete") || strings.Contains(e.Message, "Throttl")) {
		e.Status = http.StatusTooManyRequests
	}
	return err
}

// xmlMessage is the message of Route 53's ErrorResponse.
func xmlMessage(body []byte) string {
	var e struct {
		Error struct {
			Code    string `xml:"Code"`
			Message string `xml:"Message"`
		} `xml:"Error"`
	}
	if !bytes.Contains(body, []byte("<")) || xml.Unmarshal(body, &e) != nil || e.Error.Code == "" {
		return ""
	}
	return strings.TrimSpace(e.Error.Code + ": " + e.Error.Message)
}

func (p *route53) Zones(ctx context.Context) ([]Zone, error) {
	var out []Zone
	marker := ""
	for {
		var resp struct {
			HostedZones []struct {
				ID     string `xml:"Id"`
				Name   string `xml:"Name"`
				Config struct {
					PrivateZone bool `xml:"PrivateZone"`
				} `xml:"Config"`
			} `xml:"HostedZones>HostedZone"`
			IsTruncated bool   `xml:"IsTruncated"`
			NextMarker  string `xml:"NextMarker"`
		}
		path := "/hostedzone?maxitems=100"
		if marker != "" {
			path += "&marker=" + url.QueryEscape(marker)
		}
		if err := p.call(ctx, "list hosted zones", http.MethodGet, path, nil, &resp); err != nil {
			return nil, err
		}
		for _, z := range resp.HostedZones {
			if z.Config.PrivateZone {
				continue
			}
			out = append(out, Zone{ID: strings.TrimPrefix(z.ID, "/hostedzone/"), Name: strings.ToLower(strings.TrimSuffix(z.Name, "."))})
		}
		if !resp.IsTruncated || resp.NextMarker == "" {
			return out, nil
		}
		marker = resp.NextMarker
	}
}

type r53Set struct {
	Name    string    `xml:"Name"`
	Type    string    `xml:"Type"`
	TTL     int       `xml:"TTL,omitempty"`
	Records []string  `xml:"ResourceRecords>ResourceRecord>Value"`
	Alias   *r53Alias `xml:"AliasTarget,omitempty"`
}

// r53Alias marks a set that points at an AWS resource instead of holding
// values; Dock never changes one, only sees it in the way.
type r53Alias struct {
	DNSName string `xml:"DNSName"`
}

// r53Name is name as Route 53 lists it: with the trailing dot, and a
// leading * written \052.
func r53Name(name string) string {
	if strings.HasPrefix(name, "*.") {
		name = `\052` + name[1:]
	}
	return name + "."
}

func (p *route53) sets(ctx context.Context, z Zone, name string) ([]r53Set, error) {
	var resp struct {
		Sets []r53Set `xml:"ResourceRecordSets>ResourceRecordSet"`
	}
	// Sets come in name order from the one asked for; the first few are
	// all there can be at name.
	if err := p.call(ctx, "list records at "+name, http.MethodGet,
		"/hostedzone/"+z.ID+"/rrset?maxitems=20&name="+url.QueryEscape(r53Name(name)), nil, &resp); err != nil {
		return nil, err
	}
	var out []r53Set
	for _, s := range resp.Sets {
		if strings.EqualFold(s.Name, r53Name(name)) {
			out = append(out, s)
		}
	}
	return out, nil
}

func (p *route53) Records(ctx context.Context, z Zone, name string) ([]Record, error) {
	sets, err := p.sets(ctx, z, name)
	if err != nil {
		return nil, err
	}
	var pairs [][2]string
	for _, s := range sets {
		if s.Alias != nil {
			pairs = append(pairs, [2]string{s.Type, "alias " + s.Alias.DNSName})
		}
		for _, v := range s.Records {
			pairs = append(pairs, [2]string{s.Type, v})
		}
	}
	return group(pairs), nil
}

func (p *route53) set(ctx context.Context, z Zone, name, typ string) (r53Set, error) {
	sets, err := p.sets(ctx, z, name)
	if err != nil {
		return r53Set{}, err
	}
	for _, s := range sets {
		if s.Type == typ && s.Alias == nil {
			return s, nil
		}
		if s.Type == typ {
			return r53Set{}, &Error{Kind: Route53, Op: "change " + typ + " records at " + name, Status: http.StatusConflict, Message: "an alias record is there"}
		}
	}
	return r53Set{Name: r53Name(name), Type: typ, TTL: recordTTL}, nil
}

func (p *route53) change(ctx context.Context, z Zone, op, action string, s r53Set) error {
	type change struct {
		Action string `xml:"Action"`
		Set    r53Set `xml:"ResourceRecordSet"`
	}
	req := struct {
		XMLName xml.Name `xml:"https://route53.amazonaws.com/doc/2013-04-01/ ChangeResourceRecordSetsRequest"`
		Changes []change `xml:"ChangeBatch>Changes>Change"`
	}{Changes: []change{{Action: action, Set: s}}}
	return p.call(ctx, op, http.MethodPost, "/hostedzone/"+z.ID+"/rrset", req, nil)
}

func r53Value(typ, v string) string {
	if typ == "TXT" {
		return quote(v)
	}
	return v
}

func (p *route53) Add(ctx context.Context, z Zone, name, typ string, values []string) error {
	s, err := p.set(ctx, z, name, typ)
	if err != nil {
		return err
	}
	add := missing(typ, values, s.Records)
	if len(add) == 0 {
		return nil
	}
	for _, v := range add {
		s.Records = append(s.Records, r53Value(typ, v))
	}
	return p.change(ctx, z, "add "+typ+" records at "+name, "UPSERT", s)
}

func (p *route53) Remove(ctx context.Context, z Zone, name, typ string, values []string) error {
	s, err := p.set(ctx, z, name, typ)
	if err != nil || len(s.Records) == 0 {
		return err
	}
	var keep []string
	for _, v := range s.Records {
		if len(intersect(typ, values, []string{v})) == 0 {
			keep = append(keep, v)
		}
	}
	switch {
	case len(keep) == len(s.Records):
		return nil
	case len(keep) == 0:
		// A deletion names the set exactly as it is.
		return p.change(ctx, z, "delete "+typ+" records at "+name, "DELETE", s)
	}
	s.Records = keep
	return p.change(ctx, z, "remove "+typ+" records at "+name, "UPSERT", s)
}
