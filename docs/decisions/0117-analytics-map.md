# 0117: The analytics map

Status: accepted (Saile, 2026-11-29: the whole-page mock, side menu A)

## Context

A site's Globe view drew the land as a field of dots on a canvas, with
one dot per country sized by its visitors. It could turn but not zoom,
had no borders, and placed every visitor of a country at its middle, so
a site with most of its visitors in one country showed one dot. Saile
asked for a map that zooms into parts of countries, as the whole-page
mock showed it.

Events keep a visitor's country, region and city by name only; the
store looks them up from the address's /24 and drops it. Nothing kept
where a city is.

## Decision

**The store keeps each city's coordinates, once.** The location lookup
already returns the city's latitude and longitude (DB-IP's IP to City
Lite). The store writes them to `places` (country, region, city, lat,
lon) the first time it sees a city with them, remembering up to 20,000
cities it has written so a batch only writes new ones. Events stay as
they were. `Places` breaks a range down by city through a store-only
dimension, `place` (`country|region|city`), rolled up daily like the
others, and adds the coordinates: at most 1,000 cities, most visitors
first, with the dashboard's filters. Cities located before this get
theirs by name (2026-12-05, after Saile saw a map of country dots): the
rollup builder lists the rolled-up cities `places` lacks and asks the
location database for them in one walk of its records (`geo.Cities`,
each record read once, about a second and 16 MB), at start and after a
new database; those it can't place show at their country's middle and
are asked for again next time. Days rolled up before this got no
`place` rows: the store's first rollup pass after the upgrade fills them,
a day at a time, from the events retention still keeps. A day whose
events were already pruned keeps its other rollups but has no cities,
and the map counts none for it.

**A map from Natural Earth, drawn with d3-geo.** `scripts/globe/build.mjs`
writes the countries at 1:110m (100 KB, drawn whole) and 1:50m (735 KB,
fetched once the map is zoomed in), and each country's first-level
regions from the 1:10m admin-1 data, simplified with mapshaper to a
two fifths of their points (a tenth left Norway's fjords as blocks),
quantized to 30,000 steps across each file (a country across the
antimeridian spans the globe, and at 10,000 its small islands folded
over themselves; the build refuses an arc that crosses itself):
240 files, 4.2 MB in all (1.4 MB gzipped), each fetched when the map
zooms in on its country. A country drawn by its regions is drawn by them
alone, coast and borders included: the 1:50m outline doesn't line up
with theirs, and shading by region over it spilled into the sea and
missed land. Regions Natural Earth
still draws apart that have since merged are merged (Norway's 2020
counties), and Crimea and Sevastopol are filed under Ukraine, as their
ISO codes and the location database have them. The files are hashed assets the daemon serves with the UI;
none is in the JavaScript. `d3-geo` and `topojson-client` (ISC) draw
them on a canvas: an orthographic globe or a Natural Earth flat map,
turned or panned by dragging, zoomed by scrolling, double-clicking, the
+ and - buttons or keys, up to 64 times. The land (fills and borders)
is drawn into a layer of its own, again only when the view, data or map
files change; a new highlight copies it and draws the highlighted area,
dots, lines and labels on top (hovering zoomed in to regions went from
about 150 ms a move to within a frame). Dragging changes the view, so it
draws the land every frame: only the areas whose bounding circle can
reach the screen, each projected once for its fill and border, and the
1:110m world and a copy of the regions with one point in four until the
drag ends (a frame zoomed in went from about 70 ms to 8). A country's dot without cities
sits at its mainland's centre, or where that is near its edge (Norway's
is on the Swedish border), at the point farthest inside it.

**Two ways to show visitors.** Visitors puts a dot per city, sized by its
visitors (countries without cities yet get one at their middle). Areas
shades countries by their visitors and, zoomed in, the regions of up to
eight countries in view by the visitors of the cities in them (a country
none of whose cities could be placed keeps its own shade): a city
belongs to the region the location database names (among regions
sharing that name, a city's and the one around it, the one whose outline
holds it), else the one whose outline holds it, else the nearest (a
coastal city can fall just outside a simplified outline). The list beside the map has the top cities, or
the top countries and regions, and lights the same thing on the map.
Clicking a city filters by it.

**Servers comes next.** The mock's default layer, a line from each city
to the server that answered it coloured by response time, needs events
to carry the answering server and the page's response time, which they
don't yet. It is the next change.

## Consequences

- The map loads with the Globe view only; zooming in costs one fetch per
  country, cached for the page's life.
- The binary carries the map files, about 0.9 MB gzipped.
- `places` grows with the cities ever seen, a few thousand rows, and is
  never pruned.
- Region names on the map are Natural Earth's; the list beside it uses
  the location database's. They mostly agree, and the shading follows
  the cities, not the names. Natural Earth 5.1.2 predates some recent
  regions (Ghana's 2019 split, North Kalimantan, Kazakhstan's 2022
  regions): their cities shade the older region that holds them.
- Regions are shaded against the busiest region of their own country,
  which the legend says.
