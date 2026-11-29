package analytics

// Bots left out of a site's visits (ADR 0116): the ingest and the store
// count a bot's page loads per site, day, bot, network and reason, and
// keep nothing else of them.

// BotsQuery asks for a site's left-out page loads in a range; filters
// don't apply (bots have no pages or sources kept).
type BotsQuery struct {
	Query
}

// BotRow is the page loads left out for one bot, network and reason in
// the range.
type BotRow struct {
	// Bot is the bot's ID when its user agent named it
	// (internal/analytics/bots), "other" for one isbot's patterns caught,
	// "" when another reason left it out.
	Bot string `json:"bot,omitempty"`
	// Network is the network's ID (bots.NetworkOf) for BotNetwork and
	// BotHosting.
	Network string    `json:"network,omitempty"`
	Reason  BotReason `json:"reason"`
	Hits    int64     `json:"hits"`
}

// BotDay is a day's left-out page loads; Day is its start, Unix ms, UTC.
type BotDay struct {
	Day  int64 `json:"day"`
	Hits int64 `json:"hits"`
}

// BotsResult is a range's left-out page loads: rows by most hits, at
// most MaxBotRows, and the total per day with hits.
type BotsResult struct {
	Rows []BotRow `json:"rows"`
	Days []BotDay `json:"days"`
}

// MaxBotRows caps BotsResult.Rows.
const MaxBotRows = 200

// BotsPath takes POST with a BotsQuery and answers BotsResult.
const BotsPath = "/v1/bots"
