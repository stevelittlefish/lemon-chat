package server

import (
	"log"
	"net/http"
)

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	type modelResponse struct {
		Name          string   `json:"name"`
		DisplayName   string   `json:"display_name"`
		Default       bool     `json:"default"`
		PromptUSD     *float64 `json:"prompt_usd,omitempty"`     // USD per prompt token
		CompletionUSD *float64 `json:"completion_usd,omitempty"` // USD per completion token
		OAuth         bool     `json:"oauth,omitempty"`          // authenticated via shared OAuth login
		Vision        bool     `json:"vision,omitempty"`         // accepts image input
		// Reasoning lists the model's reasoning levels, lowest first, and
		// ReasoningDefault the one used when nothing is chosen. Both are
		// omitted for models without a reasoning control.
		Reasoning        []string `json:"reasoning,omitempty"`
		ReasoningDefault string   `json:"reasoning_default,omitempty"`
	}
	user := currentUser(r)
	mode := r.URL.Query().Get("mode")
	defaultName := s.cfg.Server.DefaultModel
	// Prices are best-effort chrome; a lookup failure just omits them.
	prices, err := s.store.ModelPrices()
	if err != nil {
		log.Printf("Loading model prices: %v", err)
		prices = nil
	}
	var models []modelResponse
	for _, m := range s.cfg.Models {
		if mode != "" && !m.AvailableIn(mode) {
			continue
		}
		// Restricted models are invisible to users without access; the
		// handlers that run models enforce the same rule.
		if !s.userCanUseModel(user, m.Name) {
			continue
		}
		resp := modelResponse{
			Name:        m.Name,
			DisplayName: m.DisplayName,
			Default:     m.Name == defaultName,
			Vision:      m.Vision,
			Reasoning:   m.Reasoning,
		}
		if len(m.Reasoning) > 0 {
			resp.ReasoningDefault = m.DefaultReasoning()
		}
		if p, ok := prices[m.ProviderID()]; ok {
			prompt, completion := p.PromptUSD, p.CompletionUSD
			resp.PromptUSD, resp.CompletionUSD = &prompt, &completion
		}
		if srv, err := s.cfg.ServerForModel(m.Name); err == nil && srv.UsesOAuth() {
			resp.OAuth = true
		}
		models = append(models, resp)
	}
	if models == nil {
		models = []modelResponse{}
	}
	writeJSON(w, http.StatusOK, models)
}
