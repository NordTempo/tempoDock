package ingest

import (
	"encoding/json/v2"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/analytics"
	"github.com/NordTempo/tempoDock/internal/analytics/bots"
)

// DownloadEvent is the name of the event a request for one of a site's
// download paths records.
const DownloadEvent = "download"

// Download is a request for one of a site's download paths, as Caddy's
// access log line tells the traffic counter (traffic.Download has the
// same fields): Group is the site and service ("3.40"), IP the client's
// address as the server determined it.
type Download struct {
	Group, Host, Method, Path string
	Status                    int
	IP, UA                    string
	End                       time.Time
}

// Download records d as a download event: from any client, curl and wget
// too, since no script runs for a file, but never a crawler's or a
// scanner's, and only once it was served. It applies the site's rules
// and limits like any event. It is safe for concurrent use.
func (in *Ingest) Download(d Download) {
	if d.Method != http.MethodGet || (d.Status < 200 || d.Status >= 300) && d.Status != http.StatusNotModified {
		return
	}
	site, service, ok := parseGroup(d.Group)
	if !ok {
		in.stats.Invalid.Add(1)
		return
	}
	client := "browser"
	agent := ParseAgent(d.UA)
	if bot, isBot := in.bots.Match(d.UA); isBot {
		if bot.Kind != bots.KindClient {
			in.stats.Bots.Add(1)
			return
		}
		client = bot.Name
		agent.Browser, agent.BrowserVersion = bot.Name, ""
	}
	salt, ok := in.Salts.get(Day(d.End))
	if !ok {
		in.stats.NoSalt.Add(1)
		return
	}
	path := cut(cmpStr(d.Path, "/"), maxPath)
	if in.Rules.skip(site, path, d.IP) {
		in.stats.Excluded.Add(1)
		return
	}
	if !in.limits.allow(in.now(), false, site, d.IP, int64(len(path))) {
		in.stats.Limited.Add(1)
		return
	}
	props, err := json.Marshal(map[string]string{"file": path, "client": client}, json.Deterministic(true))
	if err != nil {
		return
	}
	e := analytics.Event{
		Time: d.End.UnixMilli(), Site: site, Service: service, Hostname: d.Host, Kind: analytics.KindEvent,
		Name: DownloadEvent, Props: string(props), Path: path,
		Visitor: visitorID(salt, site, d.IP, d.UA), IPPrefix: ipPrefix(d.IP),
		Browser: agent.Browser, BrowserVersion: agent.BrowserVersion, OS: agent.OS, OSVersion: agent.OSVersion, Device: agent.Device,
	}
	if in.Rules.remembers(site) {
		if ys, ok := in.Salts.year(d.End.UTC().Year()); ok {
			e.Person = visitorID(ys, site, d.IP, d.UA)
		}
	}
	line, err := json.Marshal(&e)
	if err != nil {
		return
	}
	if err := in.Spool.Append(line); err != nil {
		if in.Log != nil {
			in.Log.Error("analytics spool", "err", err)
		}
		return
	}
	in.stats.Accepted.Add(1)
}

func parseGroup(g string) (site, service int64, ok bool) {
	a, b, ok := strings.Cut(g, ".")
	if !ok {
		return 0, 0, false
	}
	site, err1 := strconv.ParseInt(a, 10, 64)
	service, err2 := strconv.ParseInt(b, 10, 64)
	return site, service, err1 == nil && err2 == nil && site > 0
}
