package analytics

// Places are where a site's visitors were, city by city, with each city's
// coordinates, for the Globe's map (ADR 0117). The store keeps a city's
// coordinates when it first locates a visitor there; the events keep
// only its names.

// Place is a city with its visitors in a range. Lat and Lon are where
// the location database puts the city, in degrees.
type Place struct {
	Country  string  `json:"country"`
	Region   string  `json:"region,omitempty"`
	City     string  `json:"city"`
	Lat      float64 `json:"lat"`
	Lon      float64 `json:"lon"`
	Visitors int64   `json:"visitors"`
}

// MaxPlaces caps a PlacesQuery's answer: the cities with most visitors.
const MaxPlaces = 1000

// PlacesQuery asks for a site's places in a range, with the dashboard's
// filters.
type PlacesQuery struct {
	Query
}

// PlacesPath takes POST with a PlacesQuery and answers []Place, by most
// visitors.
const PlacesPath = "/v1/places"
