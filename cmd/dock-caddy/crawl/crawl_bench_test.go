package crawl

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
)

// BenchmarkCrawlBrowser is a browser's request through a handler that
// blocks AI training crawlers, the first 40 lines of Dock's catalog: the
// cost every request to a site with crawler rules pays (ADR 0123).
func BenchmarkCrawlBrowser(b *testing.B) {
	h := &Handler{PerMinute: 60}
	for _, tok := range []string{"chatgpt-user", "oai-searchbot", "gptbot", "claude-user", "claude-searchbot", "claudebot",
		"claude-web", "anthropic-ai", "perplexity-user", "perplexitybot", "mistralai-user", "duckassistbot", "youbot", "phindbot",
		"meta-externalagent", "meta-externalfetcher", "facebookbot", "bytespider", "tiktokspider", "ccbot", "amazonbot",
		"cohere-training-data-crawler", "cohere-ai", "ai2bot", "diffbot", "omgili", "webzio", "timpibot", "img2dataset",
		"velenpublicwebcrawler", "petalbot", "deepseekbot", "kangaroo bot", "laion-huggingface-processor", "imagesiftbot",
		"iaskspider", "applebot-extended", "google-extended", "googleother", "bingbot"} {
		h.Bots = append(h.Bots, Bot{Token: tok, ID: tok, Name: tok, Action: block})
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
	next := caddyhttp.HandlerFunc(func(http.ResponseWriter, *http.Request) error { return nil })
	b.ReportAllocs()
	for b.Loop() {
		if err := h.ServeHTTP(nil, r, next); err != nil {
			b.Fatal(err)
		}
	}
}
