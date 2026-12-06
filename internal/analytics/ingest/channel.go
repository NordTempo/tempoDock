package ingest

import "strings"

// Channels a visit can come from.
const (
	ChannelDirect   = "direct"
	ChannelSearch   = "search"
	ChannelSocial   = "social"
	ChannelEmail    = "email"
	ChannelPaid     = "paid"
	ChannelReferral = "referral"
	// ChannelAI is a visit from an AI assistant's answer.
	ChannelAI = "ai"
)

var (
	searchEngines = []string{"google", "bing", "duckduckgo", "yahoo", "yandex", "baidu", "ecosia", "kagi", "qwant", "startpage", "brave", "naver", "seznam"}
	socialSites   = []string{"facebook", "instagram", "twitter", "x", "t", "linkedin", "lnkd", "reddit", "youtube", "tiktok", "pinterest", "mastodon", "threads", "bsky", "ycombinator", "news.ycombinator", "discord", "telegram", "whatsapp", "snapchat", "vk", "weibo", "quora", "tumblr"}
)

var aiAssistants = map[string]bool{
	"chatgpt.com": true, "chat.openai.com": true, "perplexity.ai": true, "claude.ai": true,
	"gemini.google.com": true, "bard.google.com": true, "copilot.microsoft.com": true, "you.com": true,
	"phind.com": true, "poe.com": true, "chat.deepseek.com": true, "meta.ai": true, "grok.com": true,
	"chat.mistral.ai": true, "chat.qwen.ai": true, "kimi.com": true,
}

// Channel says where a visit came from: its UTM medium first (what the
// site's own links say), then its referrer's hostname.
func Channel(referrer, utmSource, utmMedium string) string {
	switch m := strings.ToLower(utmMedium); {
	case m == "email" || m == "newsletter" || m == "e-mail":
		return ChannelEmail
	case m == "cpc" || m == "ppc" || m == "paid" || m == "paidsearch" || strings.HasPrefix(m, "paid-") || m == "display" || m == "banner":
		return ChannelPaid
	case m == "social" || m == "social-media" || m == "sm":
		return ChannelSocial
	}
	if referrer == "" {
		if utmSource != "" {
			return ChannelReferral
		}
		return ChannelDirect
	}
	h := strings.TrimPrefix(strings.TrimPrefix(referrer, "www."), "m.")
	if strings.HasPrefix(h, "mail.") || strings.Contains(h, "outlook.") {
		return ChannelEmail
	}
	if aiAssistants[h] {
		return ChannelAI
	}
	for _, label := range []string{siteLabel(h), h[:max(0, strings.LastIndexByte(h, '.'))]} {
		for _, s := range searchEngines {
			if label == s {
				return ChannelSearch
			}
		}
		for _, s := range socialSites {
			if label == s {
				return ChannelSocial
			}
		}
	}
	return ChannelReferral
}

func siteLabel(h string) string {

	rest, last := cutLast(h)
	rest, second := cutLast(rest)
	_, third := cutLast(rest)
	switch {
	case third != "" && len(last) == 2 && len(second) <= 3:
		return third
	case second != "":
		return second
	}
	return h
}

func cutLast(h string) (rest, label string) {
	i := strings.LastIndexByte(h, '.')
	if i < 0 {
		return "", h
	}
	return h[:i], h[i+1:]
}
