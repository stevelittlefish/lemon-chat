package config

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
)

// TokenSource resolves a bearer token at call time. It lets call sites obtain a
// (possibly refreshed) OAuth token or a static api_key through one seam without
// depending on the auth implementation. It returns "" (no error) when the
// request should be sent without an Authorization header.
type TokenSource func(context.Context) (string, error)

// StaticToken returns a TokenSource that always yields key (which may be empty).
func StaticToken(key string) TokenSource {
	return func(context.Context) (string, error) { return key, nil }
}

type Config struct {
	Server       Server        `toml:"server"`
	Bootstrap    Bootstrap     `toml:"bootstrap"`
	ModelServers []ModelServer `toml:"model_server"`
	Models       []Model       `toml:"model"`
	SearXNG      SearXNG       `toml:"searxng"`
	ComfyUI      ComfyUI       `toml:"comfyui"`
	Research     Research      `toml:"research"`
}

type Research struct {
	Model                 string `toml:"model"`                  // default model for research jobs (falls back to server.default_model)
	HTMLReportModel       string `toml:"html_report_model"`      // default model for the HTML report step (falls back to the job's model)
	WorkerModel           string `toml:"worker_model"`           // default model for the worker tier — extraction + slug/classify/query-gen/decide (falls back to the job's model)
	MaxRounds             int    `toml:"max_rounds"`             // hard upper bound on research rounds
	MaxTimeSeconds        int    `toml:"max_time_seconds"`       // wall-clock budget, checked at the start of each round
	MaxURLsPerRound       int    `toml:"max_urls_per_round"`     // URLs fetched per query per round
	MaxContentChars       int    `toml:"max_content_chars"`      // page content truncation limit before extraction
	MaxReportTokens       int    `toml:"max_report_tokens"`      // backward-compat alias — seeds synthesis_tokens when that key is unset
	SynthesisTokens       int    `toml:"synthesis_tokens"`       // max_tokens for the per-round synthesis call
	FinalReportTokens     int    `toml:"final_report_tokens"`    // max_tokens for the final report (and deep-report section) writes
	HTMLReportTokens      int    `toml:"html_report_tokens"`     // max_tokens per call for the designed HTML report step (truncated calls are auto-continued)
	ExtractionConcurrency int    `toml:"extraction_concurrency"` // concurrent URL fetch+extract tasks
	MinRounds             int    `toml:"min_rounds"`             // stop-check is skipped until this many rounds complete
	MaxEmptyRounds        int    `toml:"max_empty_rounds"`       // consecutive zero-finding rounds before aborting
	SynthesisWindow       int    `toml:"synthesis_window"`       // only the last N findings are passed to each synthesis call
}

type SearXNG struct {
	URL string `toml:"url"`
}

type ComfyUI struct {
	URL            string                  `toml:"url"`
	Workflows      string                  `toml:"workflows"`       // workflow registry file
	DefaultProfile string                  `toml:"default_profile"` // profile used when the model names neither profile nor workflow
	Profiles       map[string]ComfyProfile `toml:"profile"`
}

// ComfyProfile maps a task-oriented profile name (e.g. "fast") to a workflow ID
// in the registry. Changing which workflow backs a profile is config-only.
type ComfyProfile struct {
	Workflow    string `toml:"workflow"`
	Description string `toml:"description"` // shown to the model
}

type Server struct {
	Port int `toml:"port"`
	// DataDir holds lemon.db, avatars and attachments. It is set only by
	// LEMON_DATA_DIR (default ./data), not the config file: it describes where
	// this process runs, so one committed config serves every host.
	DataDir                string `toml:"-"`
	DBPath                 string `toml:"db_path"`
	StaticDir              string `toml:"static_dir"`
	Debug                  bool   `toml:"debug"`
	TokenLog               bool   `toml:"token_log"`
	DefaultModel           string `toml:"default_model"`
	DialTimeoutSeconds     int    `toml:"dial_timeout_seconds"`
	ResponseTimeoutSeconds int    `toml:"response_timeout_seconds"`
	MaxToolLoops           int    `toml:"max_tool_loops"`
	// AllowPrivateFetch lets fetch_url and research page fetches reach
	// loopback/LAN addresses. Off by default: those URLs are chosen by the
	// model, which a malicious web page can steer.
	AllowPrivateFetch bool   `toml:"allow_private_fetch"`
	Timezone          string `toml:"timezone"`
}

type Bootstrap struct {
	AdminUsername string `toml:"admin_username"`
	AdminPassword string `toml:"admin_password"`
}

// API surface constants for ModelServer.API.
const (
	APIChatCompletions = "chat_completions" // OpenAI-compatible /chat/completions (default)
	APIResponses       = "responses"        // OpenAI Responses API (/responses)
)

// Auth mode constants for ModelServer.Auth.
const (
	AuthAPIKey = "api_key" // static api_key from config (default)
	AuthOAuth  = "oauth"   // shared OAuth token from the token store (OpenAI login)
)

type ModelServer struct {
	Name    string `toml:"name"`
	APIBase string `toml:"api_base"`
	APIKey  string `toml:"api_key"`
	// API selects the request/response surface. Empty defaults to
	// chat_completions; set to "responses" for OpenAI's Responses API.
	API string `toml:"api"`
	// Auth selects how requests are authenticated. Empty defaults to api_key;
	// set to "oauth" to use the shared OpenAI login token instead of api_key.
	Auth string `toml:"auth"`
	// Restricted limits this server's models to admins and users granted
	// access on the admin users page — typically servers that cost money.
	// A model can override it with its own restricted key.
	Restricted bool `toml:"restricted"`
}

// UsesResponses reports whether this server speaks the OpenAI Responses API
// rather than the chat-completions surface.
func (s *ModelServer) UsesResponses() bool {
	return s.API == APIResponses
}

// UsesOAuth reports whether requests to this server should authenticate with
// the shared OAuth token rather than a static api_key.
func (s *ModelServer) UsesOAuth() bool {
	return s.Auth == AuthOAuth
}

// Endpoint returns the full URL for a chat/generation request against this
// server, selecting the path from the configured API surface.
func (s *ModelServer) Endpoint() string {
	if s.UsesResponses() {
		return s.APIBase + "/responses"
	}
	return s.APIBase + "/chat/completions"
}

// IsOpenRouter reports whether this server is OpenRouter, which publishes a
// public model catalogue with per-token pricing. Detected from the API base
// host so no extra config is required.
func (s *ModelServer) IsOpenRouter() bool {
	return strings.Contains(s.APIBase, "openrouter.ai")
}

type Model struct {
	// Name is the stable name lemon-chat stores (characters, conversations,
	// research, default_model). ID is what the provider is sent; it defaults
	// to Name. Upgrading a model means editing ID; Name never changes.
	Name        string    `toml:"name"`
	ID          string    `toml:"id"`
	DisplayName string    `toml:"display_name"`
	ModelServer string    `toml:"model_server"`
	Modes       *[]string `toml:"modes"`
	// Vision indicates the model accepts image input. Only vision models may
	// receive user-uploaded image attachments in the prompt; the frontend hides
	// the attach control for non-vision models.
	Vision bool `toml:"vision"`
	// Restricted overrides the model server's restricted flag when set, e.g.
	// restricted = false to open one cheap model on an otherwise paid server.
	Restricted *bool `toml:"restricted"`
	// PreserveReasoning sends the model its own earlier reasoning: the text as
	// reasoning_content on chat-completions servers (modern reasoning models'
	// chat templates expect it; others ignore it), the encrypted reasoning
	// items on Responses servers. Omitted means on; set false to keep
	// reasoning display-only. Resolve it with ModelPreservesReasoning.
	PreserveReasoning *bool `toml:"preserve_reasoning"`
	// Reasoning lists the reasoning effort levels the model takes, lowest
	// first, sent exactly as written (reasoning_effort on chat-completions,
	// reasoning.effort on Responses). "none" means thinking off. Omitted
	// means no reasoning control and nothing sent. A server accepting a value
	// doesn't mean it is a distinct level: Gufo maps none/minimal to low, for
	// example, so list only the levels the model really has.
	Reasoning []string `toml:"reasoning"`
}

// ReasoningOff is the reasoning level that turns thinking off.
const ReasoningOff = "none"

// reasoningLevels are the values a model's reasoning list may contain, in
// increasing order of effort.
var reasoningLevels = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

// DefaultReasoning returns the level used when neither the conversation nor
// the character picked one: the lowest listed level that isn't "none". A
// model without levels, or whose only level is "none", gets "none" or "".
func (m *Model) DefaultReasoning() string {
	for _, l := range m.Reasoning {
		if l != ReasoningOff {
			return l
		}
	}
	if len(m.Reasoning) > 0 {
		return m.Reasoning[0]
	}
	return ""
}

// HasReasoning reports whether level is one of the model's listed levels.
func (m *Model) HasReasoning(level string) bool {
	for _, l := range m.Reasoning {
		if l == level {
			return true
		}
	}
	return false
}

// ResolveReasoning picks the reasoning effort to send to the named model:
// the first of the given choices (most specific first, e.g. conversation then
// character) that the model lists, otherwise its default. Unknown models and
// models without levels get "", meaning nothing is sent.
func (c *Config) ResolveReasoning(modelName string, choices ...string) string {
	m := c.ModelByName(modelName)
	if m == nil {
		return ""
	}
	for _, ch := range choices {
		if ch != "" && m.HasReasoning(ch) {
			return ch
		}
	}
	return m.DefaultReasoning()
}

// ProviderID returns the model ID sent to the provider: ID, or Name if unset.
func (m *Model) ProviderID() string {
	if m.ID != "" {
		return m.ID
	}
	return m.Name
}

// AvailableIn reports whether the model is available in the given mode.
// An omitted Modes key (nil) means available in all modes. An explicitly
// empty list (modes = []) means available in none of the picker-filtered
// modes — useful for a model reserved for research, which lists all models
// regardless of mode.
func (m *Model) AvailableIn(mode string) bool {
	if m.Modes == nil {
		return true
	}
	for _, v := range *m.Modes {
		if v == mode {
			return true
		}
	}
	return false
}

func Load(path string) (*Config, error) {
	cfg := &Config{
		Server: Server{
			Port:                   8080,
			DataDir:                "./data",
			StaticDir:              "static",
			DialTimeoutSeconds:     10,
			ResponseTimeoutSeconds: 600,
			MaxToolLoops:           5,
		},
		Bootstrap: Bootstrap{
			AdminUsername: "admin",
		},
		ComfyUI: ComfyUI{
			Workflows: "comfyui/workflows.toml",
		},
		Research: Research{
			MaxRounds:             8,
			MaxTimeSeconds:        600,
			MaxURLsPerRound:       3,
			MaxContentChars:       15000,
			MaxReportTokens:       8192,
			FinalReportTokens:     32768,
			HTMLReportTokens:      16384,
			ExtractionConcurrency: 3,
			MinRounds:             2,
			MaxEmptyRounds:        2,
			SynthesisWindow:       10,
		},
	}

	meta, err := toml.DecodeFile(path, cfg)
	if err != nil {
		return nil, err
	}
	if keys := meta.Undecoded(); len(keys) > 0 {
		for _, k := range keys {
			if k.String() == "server.data_dir" {
				return nil, fmt.Errorf("config: [server] data_dir was removed — set the LEMON_DATA_DIR environment variable instead (default ./data)")
			}
			if k.String() == "comfyui.sdxl_workflow" || k.String() == "comfyui.flux_workflow" {
				return nil, fmt.Errorf("config: [comfyui] sdxl_workflow and flux_workflow were replaced by the workflow registry and profiles — see [comfyui] in lemon.toml.example")
			}
		}
		return nil, fmt.Errorf("config: unknown or misplaced keys: %v", keys)
	}

	if err := expandEnv(cfg); err != nil {
		return nil, err
	}
	applyEnv(cfg)

	// max_report_tokens historically capped both synthesis and the final report.
	// It now only seeds synthesis_tokens, and only when the new key is unset, so
	// existing configs keep their synthesis budget while the final report gets
	// the roomier default.
	if cfg.Research.SynthesisTokens == 0 {
		cfg.Research.SynthesisTokens = cfg.Research.MaxReportTokens
	}

	if cfg.Server.DBPath == "" {
		cfg.Server.DBPath = filepath.Join(cfg.Server.DataDir, "lemon.db")
	}
	if err := resolveStaticDir(&cfg.Server); err != nil {
		return nil, err
	}

	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	return cfg, nil
}

// resolveStaticDir normalises static_dir to an absolute path and checks that it
// actually exists, so a typo fails at startup rather than turning every page
// into a silent 404. Relative paths resolve against the working directory at
// startup, matching how LEMON_DATA_DIR behaves.
//
// This lives here rather than in Validate because it touches the filesystem;
// Validate stays a pure check over the parsed struct.
func resolveStaticDir(srv *Server) error {
	srv.StaticDir = strings.TrimSpace(srv.StaticDir)
	if srv.StaticDir == "" {
		return fmt.Errorf("config: static_dir must not be empty")
	}
	if !filepath.IsAbs(srv.StaticDir) {
		abs, err := filepath.Abs(srv.StaticDir)
		if err != nil {
			return fmt.Errorf("config: resolve static_dir: %w", err)
		}
		srv.StaticDir = abs
	}
	info, err := os.Stat(srv.StaticDir)
	if err != nil {
		return fmt.Errorf("config: static_dir %q: %w", srv.StaticDir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("config: static_dir %q is not a directory", srv.StaticDir)
	}
	return nil
}

func (c *Config) Validate() error {
	serverNames := make(map[string]struct{}, len(c.ModelServers))
	for _, s := range c.ModelServers {
		if s.Name == "" {
			return fmt.Errorf("config: model_server missing name field")
		}
		switch s.API {
		case "", APIChatCompletions, APIResponses:
		default:
			return fmt.Errorf("config: model_server %q has invalid api %q (want %q or %q)", s.Name, s.API, APIChatCompletions, APIResponses)
		}
		switch s.Auth {
		case "", AuthAPIKey, AuthOAuth:
		default:
			return fmt.Errorf("config: model_server %q has invalid auth %q (want %q or %q)", s.Name, s.Auth, AuthAPIKey, AuthOAuth)
		}
		serverNames[s.Name] = struct{}{}
	}
	modelNames := make(map[string]struct{}, len(c.Models))
	for _, m := range c.Models {
		if m.Name == "" {
			return fmt.Errorf("config: model missing name field")
		}
		if _, dup := modelNames[m.Name]; dup {
			return fmt.Errorf("config: model name %q is used twice — names must be unique (several may share an id)", m.Name)
		}
		modelNames[m.Name] = struct{}{}
		if m.ModelServer == "" {
			return fmt.Errorf("config: model %q missing model_server field", m.Name)
		}
		if _, ok := serverNames[m.ModelServer]; !ok {
			return fmt.Errorf("config: model %q references unknown model_server %q", m.Name, m.ModelServer)
		}
		if err := validateReasoning(m); err != nil {
			return err
		}
	}
	for name, p := range c.ComfyUI.Profiles {
		if p.Workflow == "" {
			return fmt.Errorf("config: [comfyui.profile.%s] missing workflow field", name)
		}
	}
	if len(c.ComfyUI.Profiles) > 0 {
		if c.ComfyUI.DefaultProfile == "" {
			return fmt.Errorf("config: [comfyui] default_profile is required when profiles are configured")
		}
		if _, ok := c.ComfyUI.Profiles[c.ComfyUI.DefaultProfile]; !ok {
			return fmt.Errorf("config: [comfyui] default_profile %q is not a configured profile", c.ComfyUI.DefaultProfile)
		}
	}
	return nil
}

// validateReasoning checks a model's reasoning list: known levels, each once,
// lowest first.
func validateReasoning(m Model) error {
	last := -1
	for _, l := range m.Reasoning {
		idx := -1
		for i, v := range reasoningLevels {
			if v == l {
				idx = i
			}
		}
		if idx < 0 {
			return fmt.Errorf("config: model %q has unknown reasoning level %q (want one of %s)", m.Name, l, strings.Join(reasoningLevels, ", "))
		}
		if idx <= last {
			return fmt.Errorf("config: model %q reasoning levels must be listed once each, lowest first (%s)", m.Name, strings.Join(reasoningLevels, ", "))
		}
		last = idx
	}
	return nil
}

// ModelPreservesReasoning reports whether the named model gets its earlier
// reasoning sent back: preserve_reasoning when set, otherwise true. An
// unknown model gets false.
func (c *Config) ModelPreservesReasoning(name string) bool {
	m := c.ModelByName(name)
	if m == nil {
		return false
	}
	if m.PreserveReasoning != nil {
		return *m.PreserveReasoning
	}
	return true
}

// ModelByName returns the configured model with the given name, or nil.
func (c *Config) ModelByName(name string) *Model {
	for i, m := range c.Models {
		if m.Name == name {
			return &c.Models[i]
		}
	}
	return nil
}

// ProviderModelID maps a configured model name to the ID its provider expects.
// An unknown name is returned unchanged (resolving it fails separately).
func (c *Config) ProviderModelID(name string) string {
	if m := c.ModelByName(name); m != nil {
		return m.ProviderID()
	}
	return name
}

// ModelRestricted reports whether modelName is limited to users with access to
// restricted models: the model's own restricted key if set, otherwise its
// server's. Unknown models are reported unrestricted; resolving them fails
// separately.
func (c *Config) ModelRestricted(modelName string) bool {
	m := c.ModelByName(modelName)
	if m == nil {
		return false
	}
	if m.Restricted != nil {
		return *m.Restricted
	}
	for _, s := range c.ModelServers {
		if s.Name == m.ModelServer {
			return s.Restricted
		}
	}
	return false
}

// ServerForModel returns the ModelServer that hosts modelName.
func (c *Config) ServerForModel(modelName string) (*ModelServer, error) {
	for _, m := range c.Models {
		if m.Name == modelName {
			for i, s := range c.ModelServers {
				if s.Name == m.ModelServer {
					srv := c.ModelServers[i]
					srv.APIBase = strings.TrimRight(s.APIBase, "/")
					return &srv, nil
				}
			}
			return nil, fmt.Errorf("config: model server %q not found", m.ModelServer)
		}
	}
	return nil, fmt.Errorf("config: model %q not found", modelName)
}

func applyEnv(cfg *Config) {
	if v := os.Getenv("LEMON_PORT"); v != "" {
		if port, err := strconv.Atoi(v); err == nil {
			cfg.Server.Port = port
		}
	}
	if v := os.Getenv("LEMON_DATA_DIR"); v != "" {
		cfg.Server.DataDir = v
	}
	if v := os.Getenv("LEMON_DB_PATH"); v != "" {
		cfg.Server.DBPath = v
	}
	if v := os.Getenv("LEMON_ADMIN_USERNAME"); v != "" {
		cfg.Bootstrap.AdminUsername = v
	}
	if v := os.Getenv("LEMON_ADMIN_PASSWORD"); v != "" {
		cfg.Bootstrap.AdminPassword = v
	}
}
