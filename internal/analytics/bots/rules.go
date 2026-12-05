package bots

import (
	"fmt"
	"maps"
	"slices"
)

// Action is what Dock's proxy does with a bot's requests (ADR 0123).
type Action string

const (
	// Allow serves the bot like anyone else; what a bot without a rule gets.
	Allow Action = "allow"
	// Slow serves it SlowPerMinute requests a minute and answers the rest
	// 429.
	Slow Action = "slow"
	// Block answers it 403, except for /robots.txt.
	Block Action = "block"
)

// SlowPerMinute is how many requests a minute a slowed bot gets on each
// server, per service.
const SlowPerMinute = 60

// Rules map a Kind, or an operator as the catalog names it, to an Action.
// An operator's rule wins over its bots' kind's; a bot with neither is
// allowed. Bots the catalog doesn't name (Other, Empty) have no rules.
type Rules map[string]Action

// Operators are the companies rules can name, sorted.
func Operators() []string {
	return slices.Sorted(maps.Keys(operators))
}

// Kinds are the kinds rules can name, in the order the UI lists them.
var Kinds = []Kind{KindAITraining, KindAISearch, KindAIAgent, KindSearch, KindSEO, KindPreview, KindMonitor, KindScanner, KindAutomation, KindClient}

// operators are the catalog's operators that rules can name: all but
// Dock, whose uptime probes are always served.
var operators = func() map[string]bool {
	m := map[string]bool{}
	for _, e := range catalog {
		if e.bot.Operator != "" && e.bot.Operator != dockOperator {
			m[e.bot.Operator] = true
		}
	}
	return m
}()

// dockOperator is Dock's own bots' operator: rules never touch them.
const dockOperator = "Dock"

// Check refuses a rule for something the catalog doesn't name, or an
// action that isn't allow, slow or block.
func (r Rules) Check() error {
	for k, a := range r {
		if a != Allow && a != Slow && a != Block {
			return fmt.Errorf("%q: the action is allow, slow or block, not %q", k, a)
		}
		if !slices.Contains(Kinds, Kind(k)) && !operators[k] {
			return fmt.Errorf("%q is neither a kind of bot (%v) nor a company Dock knows bots of", k, Kinds)
		}
	}
	return nil
}

// Of is what the rules do with b's requests.
func (r Rules) Of(b Bot) Action {
	if b.Operator == dockOperator || b.ID == Other.ID || b.ID == Empty.ID {
		return Allow
	}
	if a, ok := r[b.Operator]; ok && b.Operator != "" {
		return a
	}
	if a, ok := r[string(b.Kind)]; ok {
		return a
	}
	return Allow
}

// Token is a catalog line as the proxy matches it: the first whose Token
// a lower-cased user agent contains is the bot, and Action what is done.
type Token struct {
	Token, ID, Name string
	Action          Action
}

// Tokens are the catalog's lines, in order, up to the last whose bot the
// rules slow or block: the proxy matches a user agent against them as
// Match does, so a more specific token still comes first. Nil when the
// rules slow and block nothing.
func (r Rules) Tokens() []Token {
	if len(r) == 0 {
		return nil
	}
	last := -1
	for i := range catalog {
		if r.Of(catalog[i].bot) != Allow {
			last = i
		}
	}
	if last < 0 {
		return nil
	}
	out := make([]Token, last+1)
	for i, e := range catalog[:last+1] {
		out[i] = Token{e.token, e.bot.ID, e.bot.Name, r.Of(e.bot)}
	}
	return out
}
