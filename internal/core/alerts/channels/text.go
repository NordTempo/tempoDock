package channels

import (
	"context"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// JoinFitting joins texts with sep, keeping to limit runes: what doesn't
// fit is left out, counted as "and N more", and a single text is cut.
func JoinFitting(texts []string, sep string, limit int) string {
	if all := strings.Join(texts, sep); utf8.RuneCountInString(all) <= limit {
		return all
	}
	more := func(kept int) string { return sep + "and " + strconv.Itoa(len(texts)-kept) + " more" }
	for kept := len(texts) - 1; kept > 0; kept-- {
		out := strings.Join(texts[:kept], sep) + more(kept)
		if utf8.RuneCountInString(out) <= limit {
			return out
		}
	}
	if len(texts) == 1 {
		return clip(texts[0], limit-1)
	}
	tail := more(1)
	return clip(texts[0], limit-1-utf8.RuneCountInString(tail)) + tail
}

// headline is a notification's one-line summary. An alert whose
// condition occurred more than once says so (ADR 0097).
func headline(n apitypes.AlertNotification) string {
	a := n.Alert
	times := ""
	if a.Count > 1 {
		times = " (" + strconv.FormatInt(a.Count, 10) + " times)"
	}
	switch n.Event {
	case "resolved":
		if a.Count > 1 {
			times = " (happened " + strconv.FormatInt(a.Count, 10) + " times)"
		}
		return "[resolved] " + a.Title + times
	case "reminder":
		return "[" + string(a.Severity) + ", still open] " + a.Title + times
	case "repeated":
		return "[" + string(a.Severity) + ", again] " + a.Title + times
	case "test":
		return "[test] " + a.Title
	}
	return "[" + string(a.Severity) + "] " + a.Title + times
}

func slackText(n apitypes.AlertNotification, link string) string {
	text := headline(n)
	if n.Alert.Message != "" && n.Event != "resolved" {
		text += "\n" + n.Alert.Message
	}
	if n.Alert.Command != "" && n.Event != "resolved" {
		text += "\n`" + n.Alert.Command + "`"
	}
	text = slackEscaper.Replace(text)
	if link != "" {
		text += "\n<" + slackEscaper.Replace(link) + "|Open in Dock>"
	}
	return text
}

// links returns where a notification of an org's (nil for the platform's)
// alert links to in the web UI, "" when Dock doesn't know where that is.
func (s *Service) links(ctx context.Context, org *int64) func(apitypes.Alert) string {
	ui := s.d.Host.UIURL()
	switch {
	case ui == "":
		return func(apitypes.Alert) string { return "" }
	case org == nil:
		return func(a apitypes.Alert) string {
			if a.Server != "" {
				return ui + "/console/servers/" + url.PathEscape(a.Server)
			}
			return ui + "/console/alerts"
		}
	}
	o, err := s.d.Store.GetOrg(ctx, *org)
	if err != nil {
		return func(apitypes.Alert) string { return "" }
	}
	return func(a apitypes.Alert) string { return orgAlertLink(ui+"/"+url.PathEscape(o.Slug), a) }
}

func orgAlertLink(base string, a apitypes.Alert) string {
	if a.Target != nil && a.Target.ErrorIssue != 0 {
		return base + "/errors/" + strconv.FormatInt(a.Target.ErrorIssue, 10)
	}
	if a.Project == "" || a.Environment == "" || a.Service == "" {
		return base + "/alerts"
	}
	base += "/" + url.PathEscape(a.Project) + "/" + url.PathEscape(a.Environment) + "/" + url.PathEscape(a.Service)
	if a.Target != nil && a.Target.Release != 0 {
		return base + "/releases/" + strconv.FormatInt(a.Target.Release, 10)
	}
	if a.Kind == apitypes.AlertOutgoingRefused || a.Kind == apitypes.AlertOutgoingJump {
		base += "/monitor/outgoing"
		if a.Target != nil && a.Target.Host != "" {
			base += "?host=" + url.QueryEscape(a.Target.Host)
		}
	}
	return base
}

var slackEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// EmailText is an email notification's subject and text.
func EmailText(n apitypes.AlertNotification) (subject, text string) {
	a := n.Alert
	var b strings.Builder
	b.WriteString(a.Title + "\n\n")
	if a.Message != "" {
		b.WriteString(a.Message + "\n\n")
	}
	if a.Command != "" && a.ResolvedAt == nil {
		b.WriteString("More: " + a.Command + "\n\n")
	}
	for _, kv := range [][2]string{{"Project", a.Project}, {"Environment", a.Environment}, {"Service", a.Service}, {"Server", a.Server}} {
		if kv[1] != "" {
			b.WriteString(kv[0] + ": " + kv[1] + "\n")
		}
	}
	if a.Count > 1 {
		b.WriteString("Happened: " + strconv.FormatInt(a.Count, 10) + " times\n")
	}
	b.WriteString("Opened: " + a.OpenedAt.UTC().Format(time.RFC1123) + "\n")
	if a.ResolvedAt != nil {
		b.WriteString("Resolved: " + a.ResolvedAt.UTC().Format(time.RFC1123) + "\n")
	}
	b.WriteString("\nSee every open alert with `dock alerts`.\n")
	return "dock " + headline(n), b.String()
}

func discordText(n apitypes.AlertNotification, link string) string {
	text := headline(n)
	if n.Alert.Message != "" && n.Event != "resolved" {
		text += "\n" + n.Alert.Message
	}
	text = discordEscaper.Replace(text)
	if n.Alert.Command != "" && n.Event != "resolved" {
		text += "\n`" + strings.ReplaceAll(n.Alert.Command, "`", "'") + "`"
	}
	if link != "" {
		text += "\n[Open in Dock](<" + link + ">)"
	}
	return text
}

var discordEscaper = strings.NewReplacer(
	`\`, `\\`, "*", `\*`, "_", `\_`, "~", `\~`, "`", "\\`", "|", `\|`,
	">", `\>`, "<", `\<`, "[", `\[`, "]", `\]`, "#", `\#`, "@", "@\u200b",
)
