package bots

import (
	"slices"
	"strconv"
	"strings"
)

// Network is an autonomous system (a network on the internet) the bot
// check knows. A Crawler network runs only crawlers and scanners, so
// anything from it is a bot's; any other listed network is a hosting
// provider's, where people rarely browse from (a VPN at most), so a hit
// from one is a bot's when it also shows signs of automation. ID is
// stored with counts and never changes.
type Network struct {
	ID, Name string
	Crawler  bool
}

// NetworkOf returns the network an AS number belongs to: one the list
// below names, else any other hosting provider's (hosting.go, ID "as"
// and its number), ok false for others (where people browse from).
func NetworkOf(asn uint32) (Network, bool) {
	if n, ok := networks[asn]; ok {
		return n, true
	}
	if _, ok := slices.BinarySearch(hosting[:], asn); ok {
		id := strconv.FormatUint(uint64(asn), 10)
		return Network{ID: "as" + id, Name: "AS" + id}, true
	}
	return Network{}, false
}

// NetworkByID returns a network by its ID, named by the ID when the list
// no longer has it.
func NetworkByID(id string) Network {
	for _, n := range networks {
		if n.ID == id {
			return n
		}
	}
	if n, ok := strings.CutPrefix(id, "as"); ok {
		if _, err := strconv.ParseUint(n, 10, 32); err == nil {
			return Network{ID: id, Name: "AS" + n}
		}
	}
	return Network{ID: id, Name: id}
}

var (
	aws          = Network{ID: "aws", Name: "Amazon Web Services"}
	googleCloud  = Network{ID: "google", Name: "Google Cloud"}
	azure        = Network{ID: "azure", Name: "Microsoft Azure"}
	hetzner      = Network{ID: "hetzner", Name: "Hetzner"}
	leaseweb     = Network{ID: "leaseweb", Name: "Leaseweb"}
	alibaba      = Network{ID: "alibaba", Name: "Alibaba Cloud"}
	tencent      = Network{ID: "tencent", Name: "Tencent Cloud"}
	huawei       = Network{ID: "huawei", Name: "Huawei Cloud"}
	censys       = Network{ID: "censys", Name: "Censys", Crawler: true}
	ovh          = Network{ID: "ovh", Name: "OVHcloud"}
	digitalocean = Network{ID: "digitalocean", Name: "DigitalOcean"}
)

// networks are the hosting providers most crawlers and scrapers run
// from, and networks of internet-wide scanners and crawlers.
var networks = map[uint32]Network{
	16509: aws, 14618: aws, 8987: aws,
	15169: googleCloud, 396982: googleCloud, 19527: googleCloud,
	8075:  azure,
	24940: hetzner, 213230: hetzner,
	16276: ovh,
	14061: digitalocean,
	63949: {ID: "linode", Name: "Akamai Linode"},
	20473: {ID: "vultr", Name: "Vultr"},
	31898: {ID: "oracle", Name: "Oracle Cloud"},
	45102: alibaba, 37963: alibaba,
	132203: tencent, 45090: tencent,
	136907: huawei, 55990: huawei,
	51167: {ID: "contabo", Name: "Contabo"},
	12876: {ID: "scaleway", Name: "Scaleway"},
	60781: leaseweb, 16265: leaseweb, 28753: leaseweb,
	197540: {ID: "netcup", Name: "netcup"},
	8560:   {ID: "ionos", Name: "IONOS"},
	47583:  {ID: "hostinger", Name: "Hostinger"},
	13335:  {ID: "cloudflare", Name: "Cloudflare"},
	54113:  {ID: "fastly", Name: "Fastly"},
	36352:  {ID: "colocrossing", Name: "ColoCrossing"},
	36007:  {ID: "kamatera", Name: "Kamatera"},
	54290:  {ID: "hostwinds", Name: "Hostwinds"},
	8100:   {ID: "quadranet", Name: "QuadraNet"},
	19318:  {ID: "interserver", Name: "InterServer"},
	21859:  {ID: "zenlayer", Name: "Zenlayer"},
	60068:  {ID: "datacamp", Name: "DataCamp"},
	9009:   {ID: "m247", Name: "M247"},

	398324: censys, 398705: censys, 398722: censys,
	211298: {ID: "driftnet", Name: "Driftnet", Crawler: true},
	213412: {ID: "onyphe", Name: "ONYPHE", Crawler: true},
	208843: {ID: "alpha-strike", Name: "Alpha Strike Labs", Crawler: true},
	396986: {ID: "bytedance", Name: "ByteDance", Crawler: true},
}
