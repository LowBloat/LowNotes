package backend

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Each service that is on receives what the user asks, so only DuckDuckGo starts
// on. They take turns, and the next one tries when one fails. Port of web_search.rs.

func (s *WebSearchSettings) source(id string) *WebSearchSourceConfig {
	if i := slices.IndexFunc(s.Sources, func(source WebSearchSourceConfig) bool { return source.ID == id }); i >= 0 {
		return &s.Sources[i]
	}
	return nil
}

func (s *WebSearchSettings) normalize() {
	sources := defaultWebSearch().Sources
	for i := range sources {
		if saved := s.source(sources[i].ID); saved != nil {
			sources[i] = *saved
		}
	}
	s.Sources = sources
}

func (s *WebSearchSettings) keepKeys(saved WebSearchSettings) {
	for i := range s.Sources {
		source, key := &s.Sources[i], ""
		if old := saved.source(source.ID); old != nil {
			key = old.APIKey
		}
		source.APIKey, source.HasAPIKey = keptKey(source.APIKey, source.HasAPIKey, key), false
	}
}

func needsKey(id string) bool { return id == "brave" || id == "parallel" }

func (s *WebSearchSettings) check() error {
	for _, source := range s.Sources {
		if source.Enabled && needsKey(source.ID) && strings.TrimSpace(source.APIKey) == "" {
			return cmdError("ai.webKeyRequired")
		}
	}
	if s.source("searxng").Enabled {
		address, err := s.searxng()
		if err != nil {
			return err
		}
		if _, err := netip.ParseAddr(address.Hostname()); err == nil || address.Hostname() == "localhost" {
			return cmdError("ai.webInvalidSearxngUrl")
		}
	}
	return nil
}

func (s *WebSearchSettings) searxng() (*url.URL, error) {
	address, err := url.Parse(strings.TrimSpace(s.SearxngURL))
	if err != nil || address.Scheme != "https" || address.Hostname() == "" || address.User != nil {
		return nil, cmdError("ai.webInvalidSearxngUrl")
	}
	return address, nil
}

func (a *App) searchWeb(ctx context.Context, query string, settings WebSearchSettings, language string) ([]WebSource, error) {
	words := strings.Fields(query)
	query = firstRunes(strings.Join(words[:min(75, len(words))], " "), 400)
	if query == "" {
		return nil, cmdError("ai.emptyPrompt")
	}
	settings.normalize()
	var enabled []WebSearchSourceConfig
	for _, source := range settings.Sources {
		if source.Enabled && (!needsKey(source.ID) || strings.TrimSpace(source.APIKey) != "") {
			enabled = append(enabled, source)
		}
	}
	if len(enabled) == 0 {
		return nil, cmdError("ai.webNoProviders")
	}
	first := int(a.searches.Add(1)-1) % len(enabled)
	for i := range enabled {
		source := enabled[(first+i)%len(enabled)]
		results, err := a.searchSource(ctx, query, language, source, &settings)
		if results = cleanResults(results); err == nil && len(results) > 0 {
			return results, nil
		}
		slog.Warn("web search: no results", "source", source.ID, "error", err)
	}
	return nil, cmdError("ai.webSearchFailed")
}

func cleanResults(results []WebSource) (clean []WebSource) {
	for _, r := range results {
		address, err := url.Parse(r.URL)
		if err != nil || address.Scheme != "http" && address.Scheme != "https" || address.Hostname() == "" || strings.TrimSpace(r.Title) == "" {
			continue
		}
		clean = append(clean, WebSource{firstRunes(r.Title, 300), r.URL, firstRunes(r.Description, 1800)})
	}
	return clean[:min(5, len(clean))]
}

func (a *App) searchSource(ctx context.Context, query, language string, source WebSearchSourceConfig, settings *WebSearchSettings) ([]WebSource, error) {
	key := strings.TrimSpace(source.APIKey)
	header := map[string]string{"Accept": "application/json"}
	withKey := func(name, value string) {
		if key != "" {
			header[name] = value
		}
	}
	var address string
	var body any
	parse := func(data []byte) ([]WebSource, error) { return parseResults(source.ID, data) }
	switch source.ID {
	case "firecrawl":
		address, body = "https://api.firecrawl.dev/v2/search", map[string]any{"query": query, "limit": 5}
		withKey("Authorization", "Bearer "+key)
	case "keenable":
		address, body = "https://api.keenable.ai/v1/search", map[string]any{"query": query, "mode": "pro", "snippet_max_length": 1200}
		if key == "" {
			address += "/public"
		}
		header["X-Keenable-Title"] = "LowNotes"
		withKey("X-API-Key", key)
	case "exa":
		address = "https://mcp.exa.ai/mcp"
		body = map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{
			"name": "web_search_exa", "arguments": map[string]any{"query": query, "numResults": 5},
		}}
		header["Accept"] = "application/json, text/event-stream"
		withKey("x-api-key", key)
		parse = parseExa
	case "duckduckgo":
		address = "https://html.duckduckgo.com/html/?" + url.Values{"q": {query}}.Encode()
		header["Accept"] = "text/html"
		parse = func(data []byte) ([]WebSource, error) { return parseDuckDuckGo(string(data)), nil }
	case "searxng":
		base, err := settings.searxng()
		if err != nil {
			return nil, err
		}
		base.Path, base.RawPath, base.Fragment = "/search", "", ""
		base.RawQuery = url.Values{"q": {query}, "format": {"json"}, "language": {language}}.Encode()
		address = base.String()
	case "brave":
		country, lang := "US", "en"
		switch language {
		case "pt-BR":
			country, lang = "BR", "pt-br"
		case "es-ES":
			country, lang = "ES", "es"
		}
		address = "https://api.search.brave.com/res/v1/web/search?" + url.Values{
			"q": {query}, "count": {"5"}, "country": {country}, "search_lang": {lang}, "text_decorations": {"false"},
		}.Encode()
		withKey("X-Subscription-Token", key)
	case "parallel":
		address, body = "https://api.parallel.ai/v1/search", map[string]any{"objective": query, "search_queries": []string{query}, "mode": "fast"}
		withKey("x-api-key", key)
	default:
		return nil, errors.New("unknown search source")
	}

	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	method, sent := http.MethodGet, []byte(nil)
	if body != nil {
		method, header["Content-Type"] = http.MethodPost, "application/json"
		var err error
		if sent, err = toJSON(body, false); err != nil {
			return nil, err
		}
	}
	request, err := http.NewRequestWithContext(ctx, method, address, bytes.NewReader(sent))
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", "LowNotes/6")
	for name, value := range header {
		request.Header.Set(name, value)
	}
	response, err := a.http().Do(request)
	if err != nil {
		var failed *url.Error
		if errors.As(err, &failed) {
			err = failed.Err // the address has what the user asked, which stays out of the log
		}
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return nil, fmt.Errorf("status %d", response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxReplyBytes))
	if err != nil {
		return nil, err
	}
	return parse(data)
}

type webResult struct {
	Title, URL, Description, Content, Snippet string
	Excerpts                                  []string
}

func parseResults(source string, data []byte) (results []WebSource, err error) {
	var reply struct {
		Results []webResult
		Web     struct{ Results []webResult }
		Data    struct{ Web []webResult }
	}
	if err := json.Unmarshal(data, &reply); err != nil {
		return nil, errors.New("invalid search reply")
	}
	for _, r := range slices.Concat(reply.Results, reply.Web.Results, reply.Data.Web) {
		description := r.Description
		switch {
		case source == "keenable":
			description = r.Snippet
		case source == "parallel" && len(r.Excerpts) > 0:
			description = r.Excerpts[0]
		case description == "":
			description = r.Content
		}
		results = append(results, WebSource{r.Title, r.URL, description})
	}
	return results, nil
}

// parseExa reads the text a tool of the Exa server answers with.
func parseExa(data []byte) (results []WebSource, err error) {
	for line := range strings.Lines(string(data)) {
		if event, ok := strings.CutPrefix(line, "data: "); ok {
			data = []byte(event)
			break
		}
	}
	var reply struct {
		Result struct{ Content []struct{ Text string } }
	}
	if err := json.Unmarshal(data, &reply); err != nil || len(reply.Result.Content) == 0 {
		return nil, errors.New("invalid search reply")
	}
	for block := range strings.SplitSeq(reply.Result.Content[0].Text, "\n---\n") {
		var r WebSource
		for line := range strings.SplitSeq(block, "\n") {
			if title, ok := strings.CutPrefix(line, "Title: "); ok && r.Title == "" {
				r.Title = title
			} else if address, ok := strings.CutPrefix(line, "URL: "); ok && r.URL == "" {
				r.URL = address
			}
		}
		_, highlights, _ := strings.Cut(block, "Highlights:\n")
		r.Description = strings.TrimSpace(highlights)
		results = append(results, r)
	}
	return results, nil
}

func parseDuckDuckGo(page string) (results []WebSource) {
	for i, section := range strings.Split(page, `class="result__a"`) {
		if i == 0 {
			continue
		}
		tag, rest, _ := strings.Cut(section, ">")
		title, rest, ok := strings.Cut(rest, "</a>")
		if !ok {
			break
		}
		_, href, _ := strings.Cut(tag, `href="`)
		href, _, _ = strings.Cut(href, `"`)
		href = html.UnescapeString(href)
		if address, err := url.Parse(href); err == nil && address.Query().Get("uddg") != "" {
			href = address.Query().Get("uddg")
		}
		_, snippet, _ := strings.Cut(rest, `class="result__snippet"`)
		_, snippet, _ = strings.Cut(snippet, ">")
		snippet, _, _ = strings.Cut(snippet, "</a>")
		results = append(results, WebSource{plainText(title), href, plainText(snippet)})
	}
	return results
}

func plainText(markup string) string {
	var text strings.Builder
	inTag := false
	for _, r := range markup {
		switch {
		case r == '<':
			inTag = true
		case r == '>':
			inTag = false
		case !inTag:
			text.WriteRune(r)
		}
	}
	return html.UnescapeString(strings.Join(strings.Fields(text.String()), " "))
}
