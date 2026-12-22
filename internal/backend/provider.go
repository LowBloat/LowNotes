package backend

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"
)

// Any service that speaks the OpenAI protocol, on this computer or not.

const maxReplyBytes = 16 << 20

func (s *AiSettings) provider(id string) *AiProviderConfig {
	if i := slices.IndexFunc(s.Providers, func(p AiProviderConfig) bool { return p.ID == id }); i >= 0 {
		return &s.Providers[i]
	}
	return nil
}

// keptKey is the key to save. The page never has the saved ones: it sends an
// empty one and says whether that means the saved key or none.
func keptKey(sent string, keep bool, saved string) string {
	if strings.TrimSpace(sent) != "" {
		return sent
	}
	if keep {
		return saved
	}
	return ""
}

func (s *AiSettings) keepKeys(saved AiSettings) {
	orEmpty(&s.Providers)
	for i := range s.Providers {
		p, key := &s.Providers[i], ""
		if old := saved.provider(p.ID); old != nil {
			key = old.APIKey
		}
		p.APIKey, p.HasAPIKey = keptKey(p.APIKey, p.HasAPIKey, key), false
	}
}

// normalize brings in the providers a new version adds.
func (s *AiSettings) normalize() {
	providers := defaultAi().Providers
	for i := range providers {
		if saved := s.provider(providers[i].ID); saved != nil {
			providers[i] = *saved
		}
	}
	for _, p := range s.Providers {
		if p.IsCustom && !slices.ContainsFunc(providers, func(known AiProviderConfig) bool { return known.ID == p.ID }) {
			providers = append(providers, p)
		}
	}
	s.Providers = providers
	if s.provider(s.ActiveProviderID) == nil {
		s.ActiveProviderID = providers[0].ID
	}
}

func (a *App) http() *http.Client {
	if a.web != nil {
		return a.web
	}
	return http.DefaultClient
}

func isTimeout(err error) bool {
	var timeout net.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &timeout) && timeout.Timeout()
}

// providerError says what went wrong without the address, which may have a key.
func providerError(err error) error {
	var connecting *net.OpError
	switch {
	case isTimeout(err):
		return cmdError("ai.providerTimeout")
	case errors.As(err, &connecting) && connecting.Op == "dial":
		return cmdError("ai.providerConnectionFailed")
	}
	return cmdError("ai.providerRequestFailed")
}

func endpoint(base, path string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if strings.HasSuffix(base, path) {
		return base
	}
	return base + path
}

func (p AiProviderConfig) request(ctx context.Context, method, path string, body []byte) (*http.Request, error) {
	request, err := http.NewRequestWithContext(ctx, method, endpoint(p.BaseURL, path), bytes.NewReader(body))
	if err != nil {
		return nil, cmdError("ai.providerRequestFailed")
	}
	request.Header.Set("Content-Type", "application/json")
	if key := strings.TrimSpace(p.APIKey); key != "" {
		request.Header.Set("Authorization", "Bearer "+key)
	}
	return request, nil
}

// complete asks for the answer to a conversation.
func (a *App) complete(ctx context.Context, p AiProviderConfig, messages []ChatMessage, temperature float64) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	model := strings.TrimSpace(p.SelectedModel)
	if model == "" {
		model = "gpt-4o-mini"
	}
	body, err := toJSON(map[string]any{"model": model, "messages": messages, "temperature": temperature}, false)
	if err != nil {
		return "", err
	}
	request, err := p.request(ctx, http.MethodPost, "/chat/completions", body)
	if err != nil {
		return "", err
	}
	response, err := a.http().Do(request)
	if err != nil {
		return "", providerError(err)
	}
	defer response.Body.Close()
	if status := response.StatusCode; status < 200 || status > 299 {
		slog.Warn("assistant: the provider refused", "status", status)
		switch {
		case status == 401 || status == 403:
			return "", cmdError("ai.providerAuthFailed")
		case status == 404:
			return "", cmdError("ai.providerEndpointNotFound")
		case status == 429:
			return "", cmdError("ai.providerRateLimited")
		case status >= 500:
			return "", cmdError("ai.providerUnavailable")
		}
		return "", cmdError("ai.providerRejected")
	}
	var result struct {
		Choices []struct{ Message struct{ Content *string } }
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, maxReplyBytes)).Decode(&result); isTimeout(err) {
		return "", cmdError("ai.providerTimeout")
	} else if err != nil {
		return "", cmdError("errors.invalidAiResponse")
	}
	if len(result.Choices) == 0 {
		return "", cmdError("errors.aiEmptyResponse")
	}
	if content := result.Choices[0].Message.Content; content != nil {
		return *content, nil
	}
	return "", cmdError("errors.aiEmptyContent")
}

func (a *App) models(ctx context.Context, p AiProviderConfig) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	request, err := p.request(ctx, http.MethodGet, "/models", nil)
	if err != nil {
		return nil, err
	}
	response, err := a.http().Do(request)
	if err != nil {
		if isTimeout(err) {
			return nil, cmdError("ai.providerTimeout")
		}
		return nil, cmdError("ai.providerConnectionFailed")
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode > 299 {
		slog.Warn("assistant: listing the models was refused", "status", response.StatusCode)
		return nil, cmdError("ai.providerRejected")
	}
	var result struct{ Data []struct{ ID string } }
	if err := json.NewDecoder(io.LimitReader(response.Body, maxReplyBytes)).Decode(&result); err != nil || result.Data == nil {
		return nil, cmdError("errors.invalidModelsResponse")
	}
	models := make([]string, 0, len(result.Data))
	for _, model := range result.Data {
		models = append(models, model.ID)
	}
	slices.Sort(models)
	return models, nil
}
