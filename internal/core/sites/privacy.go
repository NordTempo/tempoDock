package sites

import (
	"strconv"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// Words shared by every site's privacy status (ADR 0085). The basics'
// line is Saile's wording: honest about Norway, where ekomloven § 3-15
// has no exemption for statistics, and still useful.
const (
	privacyBasics    = "Most sites run this without a banner."
	privacyNorway    = "Norwegian law has no explicit exemption for statistics."
	privacyNoCookies = "No cookies."
)

// Privacy is what a site with set asks of its visitors (ADR 0085):
// which features need consent, and a summary for its settings page.
func Privacy(set apitypes.SiteSettings) apitypes.SitePrivacy {
	mode := *set.Consent
	basics := apitypes.PrivacyNotNeeded
	if mode == apitypes.ConsentAll {
		basics = apitypes.PrivacyAfterConsent
	}
	p := apitypes.SitePrivacy{Features: []apitypes.PrivacyFeature{
		{Name: "Visits, sources, devices, locations", Consent: basics,
			Why: "Nothing is stored on the device; a visitor is a hash that changes daily."},
		{Name: "Custom events", Consent: basics, Why: "As long as dock.track sends no names, emails or IDs."},
	}}
	if *set.RememberVisitors {
		p.Features = append(p.Features, apitypes.PrivacyFeature{Name: "Remembered visitors", Consent: basics,
			Why: "A visitor keeps one hash of their address and browser until the year ends, to see who comes back. Nothing is stored on the device."})
	}
	if *set.ErrorsAndVitals {
		why := "Finding problems and measuring speed. Error messages can hold personal data."
		if *set.Public && *set.PublicErrors {
			why += " The public dashboard shows them."
		}
		p.Features = append(p.Features, apitypes.PrivacyFeature{Name: "Errors and Web Vitals", Consent: basics, Why: why})
	}
	if len(*set.Downloads) > 0 {
		p.Features = append(p.Features, apitypes.PrivacyFeature{Name: "Downloads", Consent: apitypes.PrivacyNotNeeded,
			Why: "Counted from the request the server answers anyway: nothing runs on the device, so nothing waits for consent."})
	}
	replay := *set.Replay
	if replay {
		f := apitypes.PrivacyFeature{Name: "Session replay, " + strconv.Itoa(*set.ReplaySampleRate) + "%",
			Consent: apitypes.PrivacyAfterConsent, Why: "Recording a visit needs consent everywhere. Field values are masked."}
		if *set.MaskAllText {
			f.Why = "Recording a visit needs consent everywhere. All text is masked."
		}
		if mode == apitypes.ConsentNone {
			f.Consent = apitypes.PrivacyNeedsConsent
		}
		p.Features = append(p.Features, f)
	}
	switch {
	case replay && mode == apitypes.ConsentNone:
		p.NeedsConsent = true
		p.Summary = "Needs consent for: session replay."
		p.Detail = "Load the script only after your banner's consent, or let replay wait for dock.consent(true)."
	case mode == apitypes.ConsentAll:
		p.Summary = privacyNoCookies + " Nothing runs before consent."
		p.Detail = "Your banner calls dock.consent(true) when the visitor accepts."
	case replay:
		p.Summary = privacyNoCookies + " Replay waits for consent."
		p.Detail = "Most sites run the rest without a banner. " + privacyNorway
	default:
		p.Summary = privacyNoCookies + " " + privacyBasics
		p.Detail = privacyNorway
	}
	return p
}
