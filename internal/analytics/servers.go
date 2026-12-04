package analytics

// Servers are which Dock servers answered a site's visitors and how fast,
// city by city, for the map's Servers layer (ADR 0118). A page load's
// first page view carries how long it waited for the page's first byte
// (Event.FirstByte); the store knows the server from the spool the
// event came through (Event.Server).

// Route is a city's visitors that one server answered, with the median
// wait for the first byte of their pages (0 when none was measured).
type Route struct {
	Place
	Server    int64  `json:"server"`
	FirstByte uint32 `json:"first_byte"`
}

// ServerLoad is one server's visitors in the range and their median wait
// for a page's first byte (0 when none was measured).
type ServerLoad struct {
	Server    int64  `json:"server"`
	Visitors  int64  `json:"visitors"`
	FirstByte uint32 `json:"first_byte"`
}

// ServersResult is a ServersQuery's answer: routes by most visitors, at
// most MaxRoutes, leaving out cities without coordinates, and every
// server with its totals.
type ServersResult struct {
	Routes  []Route      `json:"routes"`
	Servers []ServerLoad `json:"servers"`
}

// MaxRoutes caps a ServersQuery's routes.
const MaxRoutes = 1000

// ServersQuery asks for a site's routes and servers in a range, with the
// dashboard's filters.
type ServersQuery struct {
	Query
}

// ServersPath takes POST with a ServersQuery and answers ServersResult.
const ServersPath = "/v1/servers"

// Located is where the location database puts an address: the map's
// point for a Dock server.
type Located struct {
	IP      string  `json:"ip"`
	Country string  `json:"country,omitempty"`
	City    string  `json:"city,omitempty"`
	Lat     float64 `json:"lat"`
	Lon     float64 `json:"lon"`
}

// MaxLocate caps a LocateQuery's addresses.
const MaxLocate = 64

// LocateQuery asks where addresses are: Dock's servers' public ones.
type LocateQuery struct {
	IPs []string `json:"ips"`
}

// LocatePath takes POST with a LocateQuery and answers []Located, one per
// address the database places, in the query's order.
const LocatePath = "/v1/locate"
